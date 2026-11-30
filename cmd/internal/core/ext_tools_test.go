package core

import (
	"reflect"
	"strings"
	"testing"

	"go.uber.org/fx"

	"github.com/felinics/memoh/internal/agent/runtime/native"
	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/connectors"
	"github.com/felinics/memoh/internal/mcp"
	federation "github.com/felinics/memoh/internal/mcp/sources/federation"
)

// Check the actual consumer slots. Their registries have no public accessor for object identity.
func assertToolAssembly(t *testing.T) fx.Option {
	t.Helper()
	return fx.Invoke(func(providers []tools.ToolProvider, agent *native.Agent, source *tools.NativeToolSource, gateway *mcp.ToolGatewayService, computer *computertask.Source, connector *connectors.Source, fed *federation.Source) {
		names := strings.Fields("BotDelegationProvider CapabilityProvider AskUserProvider MessageProvider ContactsProvider scheduleContactProvider NotifyProvider WorkdirProvider ACPAgentsProvider MemoryProvider WebProvider ContainerProvider BackgroundProvider BrowserProvider WebFetchProvider SpawnProvider SkillProvider TTSProvider TranscriptionProvider Provider VideoGenProvider FederationProvider FederationProvider FederationProvider HistoryProvider AlbumWritebackProvider")
		if len(providers) != len(names) {
			t.Fatalf("provider count %d", len(providers))
		}
		nativeSlots := reflect.ValueOf(agent).Elem().FieldByName("toolProviders")
		acpSlots := reflect.ValueOf(source).Elem().FieldByName("providers")
		if nativeSlots.Len() != len(names) || acpSlots.Len() != len(names)-3 {
			t.Fatalf("native/ACP counts %d/%d", nativeSlots.Len(), acpSlots.Len())
		}
		check := func(slot reflect.Value, provider tools.ToolProvider) {
			t.Helper()
			scope := slot.Elem()
			if scope.Type() != reflect.TypeOf(delegationToolScope{}) || scope.Field(0).Elem().Pointer() != reflect.ValueOf(provider).Pointer() {
				t.Fatalf("scope or object changed for %T", provider)
			}
		}
		acp := 0
		for i, p := range providers {
			v := reflect.ValueOf(p)
			if v.Elem().Type().Name() != names[i] {
				t.Fatalf("slot %d has %T, want %s", i, p, names[i])
			}
			check(nativeSlots.Index(i), p)
			if _, ok := p.(*tools.FederationProvider); !ok {
				check(acpSlots.Index(acp), p)
				acp++
			}
			if _, ok := p.(*tools.SpawnProvider); ok {
				s := v.Elem()
				adapter := s.FieldByName("agent").Elem().Field(0).Elem().Elem()
				if adapter.FieldByName("agent").Pointer() != reflect.ValueOf(agent).Pointer() || adapter.FieldByName("bindRun").IsNil() {
					t.Fatal("spawner lost native agent or run binder")
				}
				if s.FieldByName("taskQueue").Elem().Pointer() != s.FieldByName("admitter").Elem().FieldByName("queue").Pointer() {
					t.Fatal("spawner and admitter use different queues")
				}
			}
		}
		slots := reflect.ValueOf(gateway).Elem().FieldByName("sources")
		if slots.Len() != 4 {
			t.Fatal("gateway source count", slots.Len())
		}
		for i, p := range []any{source, computer, connector, fed} {
			v := slots.Index(i).Elem()
			if i == 2 {
				if v.Type() != reflect.TypeOf(computerScopedConnectorSource{}) {
					t.Fatal("connector not scoped")
				}
				v = v.Field(0).Elem()
			}
			if v.Pointer() != reflect.ValueOf(p).Pointer() {
				t.Fatal("wrong gateway source", i)
			}
		}
	})
}
