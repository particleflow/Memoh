package native

import (
	"context"
	"errors"
	"fmt"

	sdk "github.com/felinics/twilight/sdk"

	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/toolexec"
	"github.com/felinics/memoh/internal/models"
)

// maxCapabilityRefreshes bounds how often one turn may re-assemble its tools:
// a tool that reports a change on every call must not keep the loop alive.
const maxCapabilityRefreshes = 32

// wrapExecutableTools builds the execution chain over assembled tools: the
// UI-only payload stripper innermost (so the payload is recorded whole and
// never counts against the model's output budget), output limits, the
// bot-defined hooks, limits again for hook output, and the loop guard. The
// approval set is the pre-hook view: the approval handler must see the tool
// the hooks will run, not the hook wrapper. On-demand tools go through the
// same chain; bridge then keeps them for tool_call, so a bridged call runs
// the tool's hooks and limits under its own name, and drops them from the
// returned set the request carries.
func (a *Agent) wrapExecutableTools(
	hookCtx context.Context,
	cfg RunConfig,
	sdkTools []toolexec.Tool,
	bridge *tools.ToolBridge,
	meta *toolExecutionMetadataRegistry,
	guard *ToolLoopGuard,
	abortCallIDs *toolAbortRegistry,
) (exec, approval []toolexec.Tool) {
	limit := a.Limits().ToolOutputLimit()
	sdkTools = meta.wrapToolUIOutput(sdkTools)
	sdkTools = tools.WrapToolOutputLimits(sdkTools, limit)
	approval = append([]toolexec.Tool(nil), sdkTools...)
	sdkTools = a.wrapToolsWithHooks(hookCtx, cfg, sdkTools)
	sdkTools = tools.WrapToolOutputLimits(sdkTools, limit)
	if guard != nil {
		sdkTools = wrapToolsWithLoopGuard(sdkTools, guard, abortCallIDs)
	}
	return bridge.Bind(sdkTools), approval
}

// refreshedTools is a re-assembled tool set ready for the loop's next model
// call: the executable chain, the provider-facing definitions, the approval
// handler over the new approval set, and the boundary notice carrying the new
// tool usage.
type refreshedTools struct {
	exec    []toolexec.Tool
	defs    []sdk.ToolDefinition
	approve func(context.Context, sdk.ToolCall) (toolexec.ToolApprovalResult, error)
	usage   string
	// wrapped and approval are the inputs buildGenerateDispatch takes; the
	// stream engine keeps them so a mid-stream retry after the refresh
	// rebuilds its dispatch from the refreshed set, not the segment's first.
	wrapped  []toolexec.Tool
	approval []toolexec.Tool
}

// refreshCapabilities re-assembles the tool set after a tool reported that
// the bot's capabilities changed (an MCP connection or an App was installed).
// The loop snapshots executable tools when a dispatch is built, so without
// this the model would learn about a new tool only on the next turn, and a
// definition-only refresh would leave the old handlers behind.
//
// The refresh is in place: the thread, the durable step cursor and the
// provider-attempt state continue unchanged; only the tools, their definitions, and the appended usage notice change.
func (a *Agent) refreshCapabilities(
	ctx, hookCtx context.Context,
	cfg *RunConfig,
	emitter tools.StreamEmitter,
	liveToolStream bool,
	readMedia *readMediaDecorationState,
	meta *toolExecutionMetadataRegistry,
	guard *ToolLoopGuard,
	abortCallIDs *toolAbortRegistry,
) (refreshedTools, error) {
	if !cfg.SupportsToolCall {
		return refreshedTools{approve: cfg.ToolApprovalHandler}, nil
	}
	if cfg.capabilityRefreshCount >= maxCapabilityRefreshes {
		return refreshedTools{}, errors.New("too many capability refreshes in one turn")
	}
	cfg.capabilityRefreshCount++
	assembled, err := a.assembleTools(ctx, *cfg, emitter, liveToolStream)
	if err != nil {
		return refreshedTools{}, fmt.Errorf("assemble tools: %w", err)
	}
	cfg.ContextToolDefs = assembled.defs
	sdkTools := decorateReadMediaToolsWithState(cfg.Model, assembled.tools, readMedia)
	exec, approval := a.wrapExecutableTools(hookCtx, *cfg, sdkTools, assembled.bridge, meta, guard, abortCallIDs)
	wrapped := exec
	exec = canonicalizeProviderToolSchemas(exec)
	// The definitions carry the same prompt-cache marking the dispatch put on
	// the original set, so the refreshed request stays cacheable.
	_, _, planTools, _, _ := models.ApplyPromptCacheWithPlan(cfg.Model, cfg.PromptCacheTTL, cfg.ContextCachePlan, cfg.System, cfg.Messages, exec)
	executable := planTools
	toolDefs, err := toolexec.ToolDefinitionsFromTools(executable)
	if err != nil {
		return refreshedTools{}, err
	}
	approve := cfg.ToolApprovalHandler
	if a != nil && a.hookService != nil {
		approve = a.wrapApprovalHandlerWithHooks(*cfg, approval, approve)
	}
	return refreshedTools{exec: executable, defs: toolDefs, approve: approve, usage: assembled.usage, wrapped: wrapped, approval: approval}, nil
}

// apply installs the new executable set. Keep the original system even for a
// retry that promotes it again, and deliver updated instructions at the tail.
func (r refreshedTools) apply(dispatch *generateDispatch, params *sdk.Request, messages []sdk.Message) []sdk.Message {
	dispatch.execTools = r.exec
	dispatch.approve = r.approve
	params.Tools = r.defs
	notice := "Capabilities changed. Use the current tool definitions and instructions in place of earlier tool guidance."
	if r.usage != "" {
		notice += "\n" + r.usage
	}
	return append(messages, sdk.UserMessage(notice))
}
