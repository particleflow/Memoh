package computertarget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/google/uuid"

	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/toolcontext"
)

const CapabilityForegroundExec = "exec_foreground"

var ErrForbidden = errors.New("computer target access denied")

var ErrComputerTaskRequired = errors.New("computer commands require computer_task_submit so unresolved operations cannot be bypassed with exec")

type PermissionChecker interface {
	HasBotPermission(context.Context, string, string, string) (bool, error)
}

type Service struct {
	store           dbstore.ComputerTargetStore
	permissions     PermissionChecker
	callNative      NativeCaller
	taskRoot        func(string) (string, error)
	signUploadToken func([]byte) string
}

func (s *Service) SetUploadTokens(tokens deliverymeta.UploadTokens) { s.signUploadToken = tokens.Sign }

func (s *Service) SetNativeCaller(call NativeCaller) { s.callNative = call }

func (s *Service) SetTaskRoot(resolve func(string) (string, error)) { s.taskRoot = resolve }

// NewService resolves native execution targets through the existing Bot mounts.
func NewService(store dbstore.ComputerTargetStore, permissions PermissionChecker, call NativeCaller) *Service {
	return &Service{store: store, permissions: permissions, callNative: call}
}

func DecodeTarget(raw []byte) (Target, error) {
	var target Target
	if json.Unmarshal(raw, &target) != nil {
		return Target{}, ErrInvalidTarget
	}
	// Only the provider-specific decoder may select a native Runtime. An MCP
	// registration cannot inject a Runtime ID to switch authentication paths.
	if target.NativeRuntimeID != "" || target.HerdrCLI != "" || target.HerdrConfigRoot != "" || target.Producer != (ProducerLocator{}) {
		return Target{}, ErrInvalidTarget
	}
	return target, validateTarget(target)
}

var (
	sessionName     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	windowsAbsolute = regexp.MustCompile(`^(?:[A-Za-z]:[\\/]|\\\\[^\\]+\\[^\\]+)`)
	windowsBash     = regexp.MustCompile(`(?i)^[A-Z]:[\\/].*[\\/]bash\.exe$`)
)

func validateTarget(t Target) error {
	if t.Agent != (AgentProfile{}) {
		if err := t.Agent.Validate(); err != nil {
			return err
		}
	}
	if _, err := uuid.Parse(t.ConnectionID); err != nil {
		return ErrInvalidTarget
	}
	if len(t.DeviceID) == 0 || len(t.DeviceID) > 128 || len(t.InstanceID) == 0 || len(t.InstanceID) > 128 || !sessionName.MatchString(t.Session) {
		return ErrInvalidTarget
	}
	if !windowsBash.MatchString(t.BashPath) || len(t.BashPath) > 4096 {
		return ErrInvalidTarget
	}
	for _, value := range []string{t.DeviceID, t.InstanceID, t.BashPath} {
		if strings.ContainsRune(value, 0) {
			return ErrInvalidTarget
		}
	}
	return nil
}

type registrationPin struct {
	Scope       Scope
	Fingerprint string
}
type registrationPinKey struct{}

// PinRegistration adds a ledger-owned constraint, never authorization. Every
// subsequent resolve still checks current grants, owner and connection access.
func PinRegistration(ctx context.Context, scope Scope, fingerprint string) context.Context {
	return context.WithValue(ctx, registrationPinKey{}, registrationPin{Scope: scope, Fingerprint: fingerprint})
}

func TargetFingerprint(t Target) string {
	raw, _ := json.Marshal(t)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// HistoricalTargetMatches compares a ledger snapshot with a currently authorized
// registration. Native profile changes do not invalidate persisted metadata on
// the same Runtime/instance. This is never an execution or filesystem permit.
// Legacy rows without a snapshot retain the exact fingerprint requirement.
func HistoricalTargetMatches(current Target, snapshot *Target, fingerprint string) bool {
	if fingerprint == "" {
		return false
	}
	if snapshot == nil {
		return TargetFingerprint(current) == fingerprint
	}
	if TargetFingerprint(*snapshot) != fingerprint {
		return false
	}
	if current.NativeRuntimeID == "" || snapshot.NativeRuntimeID == "" {
		return TargetFingerprint(current) == fingerprint
	}
	return current.NativeRuntimeID == snapshot.NativeRuntimeID && current.ConnectionID == snapshot.ConnectionID && current.DeviceID == snapshot.DeviceID && current.InstanceID == snapshot.InstanceID
}

// ResolveTarget exposes only a grant-checked registration to the host service.
func (s *Service) ResolveTarget(ctx context.Context, scope Scope) (Target, error) {
	target, err := s.ResolveHistoricalTarget(ctx, scope)
	if err != nil {
		return Target{}, err
	}
	return s.withTaskRoot(ctx, scope, target)
}

func (s *Service) withTaskRoot(ctx context.Context, scope Scope, target Target) (Target, error) {
	if s.taskRoot != nil {
		root, err := s.taskRoot(target.NativeRuntimeID)
		if err != nil || !windowsAbsolute.MatchString(root) || len(root) > 4096 || strings.ContainsRune(root, 0) {
			return Target{}, ErrUnavailable
		}
		target.WorkDir = root
	}
	if pin, ok := ctx.Value(registrationPinKey{}).(registrationPin); ok && (pin.Scope != scope || pin.Fingerprint == "" || pin.Fingerprint != TargetFingerprint(target)) {
		return Target{}, ErrTargetChanged
	}
	return target, nil
}

// ResolveHistoricalTarget authorizes a stored identity without enabling execution.
func (s *Service) ResolveHistoricalTarget(ctx context.Context, scope Scope) (Target, error) {
	t, _, err := s.resolve(ctx, scope)
	return t, err
}

// AuthorizeOperationHistory checks the current Bot permission and selected scope.
// Callers must independently load the original owner/session/team-scoped ledger
// row. This grants no registration, filesystem, credential or execution access.
func (s *Service) AuthorizeOperationHistory(ctx context.Context, scope Scope) error {
	if err := toolcontext.CheckDelegationTarget(ctx, scope.BotID, scope.TargetID, "workspace_exec"); err != nil {
		return err
	}
	if err := toolcontext.CheckComputerTarget(ctx, scope.TargetID); err != nil {
		return err
	}
	if s == nil || s.permissions == nil || scope.UserID == "" {
		return ErrForbidden
	}
	allowed, err := s.permissions.HasBotPermission(ctx, scope.BotID, scope.UserID, "workspace_exec")
	if err != nil || !allowed {
		return ErrForbidden
	}
	return nil
}

func (s *Service) Client(ctx context.Context, scope Scope) (*Client, Target, error) {
	target, owner, err := s.resolve(ctx, scope)
	if err != nil {
		return nil, Target{}, err
	}
	target, err = s.withTaskRoot(ctx, scope, target)
	if err != nil {
		return nil, Target{}, err
	}
	c := NewClient(func(ctx context.Context, scope Scope) (Target, error) {
		t, currentOwner, err := s.resolve(ctx, scope)
		if err != nil {
			return Target{}, err
		}
		if currentOwner != owner {
			return Target{}, ErrTargetChanged
		}
		return s.withTaskRoot(ctx, scope, t)
	}, s.callNative)
	return c, target, nil
}

func (s *Service) resolve(ctx context.Context, scope Scope) (Target, string, error) {
	if err := toolcontext.CheckDelegationTarget(ctx, scope.BotID, scope.TargetID, "workspace_exec"); err != nil {
		return Target{}, "", err
	}
	if err := toolcontext.CheckComputerTarget(ctx, scope.TargetID); err != nil {
		return Target{}, "", err
	}
	if s == nil || s.store == nil || s.permissions == nil || scope.UserID == "" {
		return Target{}, "", ErrForbidden
	}
	allowed, err := s.permissions.HasBotPermission(ctx, scope.BotID, scope.UserID, "workspace_exec")
	if err != nil || !allowed {
		return Target{}, "", ErrForbidden
	}
	record, err := s.store.GetMount(ctx, scope.BotID, scope.TargetID)
	if err != nil || !MountMatchesOwner(record, scope.BotID, scope.TargetID) {
		return Target{}, "", ErrForbidden
	}
	// Historical registrations retain their stored identity, but cannot execute.
	target, err := DecodeRuntimeTarget(record.RuntimeProvider, record.RuntimeID, record.RuntimeProviderConfig)
	if err != nil {
		return Target{}, "", err
	}
	return target, record.RuntimeUserID, nil
}

// MountMatchesOwner checks that the selected mount still belongs to its Bot owner.
func MountMatchesOwner(record dbstore.BotRemoteRuntimeBindingRecord, botID, targetID string) bool {
	return record.BotID == botID && record.ID == targetID && !record.RuntimeRevoked && record.RuntimeUserID == record.BotOwnerUserID
}

func (s *Service) Execute(ctx context.Context, req Request) (Result, error) {
	client, _, err := s.Client(ctx, req.Scope)
	if err != nil {
		return Result{State: "not_started"}, err
	}
	return NewExecutor(client).Execute(ctx, req)
}
