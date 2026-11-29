package providers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/felinics/memoh/internal/catalogsync"
	"github.com/felinics/memoh/internal/db"
	"github.com/felinics/memoh/internal/models"
)

// CatalogApply persists a complete successful discovery atomically. It must
// preserve explicit user state and must not treat absent embedding models as
// removals: no-probe discovery may omit them.
type CatalogApply func(context.Context, string, []RemoteModel) error

const (
	catalogSyncInterval = 15 * time.Minute
	catalogRetryMin     = time.Minute
	catalogRetryMax     = 15 * time.Minute
)

type catalogSyncState struct {
	mu       sync.Mutex
	entries  map[string]*catalogSyncEntry
	now      func() time.Time
	discover sync.Mutex
}

type catalogSyncEntry struct {
	running  bool
	next     time.Time
	failures int
}

// SyncModelCatalog synchronizes an explicitly selected provider, subject to a
// per-provider cooldown. Discovery errors never reach apply. The target is
// supplied by the caller, not inferred from a model, hostname, or credential.
// It performs no inference requests, including embedding-dimensions probes.
func (s *Service) SyncModelCatalog(ctx context.Context, id string, apply CatalogApply) (bool, error) {
	if apply == nil {
		return false, errors.New("catalog apply is required")
	}
	providerID, err := db.ParseUUID(id)
	if err != nil {
		return false, err
	}
	id = providerID.String()
	if !s.catalogSync.begin(id, s.catalogSync.timeNow()) {
		return false, nil
	}
	success := false
	defer func() { s.catalogSync.finish(id, s.catalogSync.timeNow(), success) }()
	provider, err := s.queries.GetProviderByID(ctx, providerID)
	if err != nil {
		return true, err
	}
	clientType := models.ClientType(provider.ClientType)
	if !provider.Enable || (clientType != models.ClientTypeOpenAICompletions && clientType != models.ClientTypeOpenAIResponses) {
		return true, errors.New("catalog sync requires enabled OpenAI-compatible provider")
	}
	// Validate a complete Magpie response before any write. The ordinary SDK
	// can accept a response without a data array as an empty list; that must
	// not turn malformed upstream data into mass unavailability.
	catalog, err := s.DiscoverMediaCatalog(ctx, id)
	if err != nil {
		return true, err
	}
	validIDs := make(map[string]MediaCatalogModel, len(catalog.Models))
	for _, row := range catalog.Models {
		validIDs[row.ID] = row
	}
	remote, err := s.fetchRemoteModelsViaSDKWithEmbeddingProbe(ctx, provider, false)
	if err != nil {
		return true, err
	}
	if len(remote) == 0 && len(catalog.Models) != 0 {
		return true, errors.New("inconsistent empty provider catalog")
	}
	seen := make(map[string]bool, len(remote))
	for i := range remote {
		row := &remote[i]
		fact, ok := validIDs[row.ID]
		if !ok || seen[row.ID] || (fact.Kind != "" && fact.Kind != "chat") {
			return true, errors.New("inconsistent provider catalog")
		}
		seen[row.ID] = true
		// The upstream response, not template enrichment, owns these fields.
		row.ContextWindow = fact.ContextWindow
		row.MaxOutputTokens = fact.MaxOutputTokens
	}
	// These are separate upstream reads. A successful but shorter SDK response
	// must not hide models present in the validated complete chat catalog.
	for id, fact := range validIDs {
		if (fact.Kind == "" || fact.Kind == "chat") && !seen[id] {
			return true, ErrCatalogIncomplete
		}
	}
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if err := apply(ctx, id, remote); err != nil {
		return true, err
	}
	success = true
	return true, nil
}

// timeNow uses the real clock in production; tests may inject a controlled clock.
func (s *catalogSyncState) timeNow() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *catalogSyncState) begin(id string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]*catalogSyncEntry)
	}
	e := s.entries[id]
	if e == nil {
		e = &catalogSyncEntry{}
		s.entries[id] = e
	}
	if e.running || now.Before(e.next) {
		return false
	}
	e.running = true
	return true
}

func (s *catalogSyncState) finish(id string, now time.Time, success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[id]
	e.running = false
	if success {
		e.failures = 0
		e.next = now.Add(catalogSyncInterval)
		return
	}
	e.failures++
	delay := catalogRetryMin
	for n := 1; n < e.failures && delay < catalogRetryMax; n++ {
		delay *= 2
	}
	if delay > catalogRetryMax {
		delay = catalogRetryMax
	}
	e.next = now.Add(delay)
}

// SyncStoredModelCatalog connects discovery to the existing transactional store.
// Explicit provider selection and lifecycle scheduling are supplied by the caller.
func (s *Service) SyncStoredModelCatalog(ctx context.Context, id string) (bool, error) {
	parsed, err := db.ParseUUID(id)
	if err != nil {
		return false, err
	}
	id = parsed.String()
	if !s.catalogSync.begin(id, s.catalogSync.timeNow()) {
		return false, nil
	}
	success := false
	defer func() { s.catalogSync.finish(id, s.catalogSync.timeNow(), success) }()
	_, err = s.refreshStoredMagpieCatalog(ctx, id)
	success = err == nil
	return true, err
}

// FindSavedMagpieProvider is the existing Pi connection selection rule. An
// explicit binding, when available, is resolved by the caller instead.
func (s *Service) FindSavedMagpieProvider(ctx context.Context) (string, error) {
	list, err := s.List(ctx)
	if err != nil {
		return "", err
	}
	var id string
	for _, provider := range list {
		if !provider.Enable || !strings.Contains(strings.ToLower(provider.Name), MediaCatalogProtocolMagpie) {
			continue
		}
		if id != "" {
			return "", errors.New("multiple enabled Magpie providers")
		}
		id = provider.ID
	}
	return id, nil
}

// ResolveMagpieProvider keeps the explicit saved binding when present.
func (s *Service) ResolveMagpieProvider(ctx context.Context, id string) (string, error) {
	if id = strings.TrimSpace(id); id != "" {
		parsed, err := db.ParseUUID(id)
		if err != nil {
			return "", err
		}
		return parsed.String(), nil
	}
	return s.FindSavedMagpieProvider(ctx)
}

// RefreshMagpieChatCatalog publishes the complete validated upstream chat list.
func (s *Service) RefreshMagpieChatCatalog(ctx context.Context, id string) (string, []string, error) {
	id, err := s.ResolveMagpieProvider(ctx, id)
	if err != nil || id == "" {
		return "", nil, err
	}
	ids, err := s.refreshStoredMagpieCatalog(ctx, id)
	return id, ids, err
}

func (s *Service) refreshStoredMagpieCatalog(ctx context.Context, id string) ([]string, error) {
	store, ok := s.queries.(interface {
		ApplyModelCatalog(context.Context, string, []byte, string, []catalogsync.Model) error
	})
	if !ok {
		return nil, errors.New("atomic catalog store unavailable")
	}
	parsed, err := db.ParseUUID(id)
	if err != nil {
		return nil, err
	}
	// Keep the upstream read inside the same sequence as publication. A slow
	// periodic read cannot overwrite a newer on-demand snapshot.
	s.catalogSync.discover.Lock()
	defer s.catalogSync.discover.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	provider, err := s.queries.GetProviderByID(ctx, parsed)
	if err != nil {
		return nil, err
	}
	remote, err := s.discoverMediaCatalog(ctx, id, provider)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(remote.Models))
	records := make([]catalogsync.Model, 0, len(remote.Models))
	for _, m := range remote.Models {
		if !m.IsLLM() {
			continue
		}
		// The catalog's reasoning statement is a discovered fact like the token
		// numbers; an entry that makes none omits both keys.
		mode, efforts := catalogsync.Thinking(m.Reasoning, m.ReasoningLevels, m.ID)
		config, err := json.Marshal(models.LegacyModelConfig{ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens, ThinkingMode: mode, ReasoningEfforts: efforts})
		if err != nil {
			return nil, err
		}
		ids = append(ids, m.ID)
		records = append(records, catalogsync.Model{ID: m.ID, Name: m.ID, Config: config})
	}
	if err := store.ApplyModelCatalog(ctx, id, provider.Config, provider.ClientType, records); err != nil {
		return nil, err
	}
	return ids, nil
}

// ResolveCatalogSyncTarget checks the explicitly configured provider against
// the current team-scoped row on every iteration. It never infers a target.
func (s *Service) ResolveCatalogSyncTarget(ctx context.Context, id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", nil
	}
	parsed, err := db.ParseUUID(strings.TrimSpace(id))
	if err != nil {
		return "", err
	}
	row, err := s.queries.GetProviderByID(ctx, parsed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	typ := models.ClientType(row.ClientType)
	if !row.Enable || (typ != models.ClientTypeOpenAICompletions && typ != models.ClientTypeOpenAIResponses) {
		return "", nil
	}
	if !row.ID.Valid || row.ID != parsed {
		return "", errors.New("provider identity mismatch")
	}
	return row.ID.String(), nil
}

// CatalogTargetResolver returns the one explicitly selected existing provider ID.
// It must return an empty ID until that identity is established. It must never
// derive a provider from a hostname or from its model names.
type CatalogTargetResolver func(context.Context) (string, error)

// RunModelCatalogSync runs inside the existing server lifecycle. The caller
// supplies the established provider identity and cancels ctx on shutdown. The
// target resolver is supplied by the Server's persisted provider binding.
func (s *Service) RunModelCatalogSync(ctx context.Context, resolve CatalogTargetResolver) {
	if resolve == nil {
		return
	}
	tick := time.NewTicker(catalogRetryMin)
	defer tick.Stop()
	s.runModelCatalogSync(ctx, resolve, tick.C, nil)
}

// tick and after allow deterministic lifecycle tests without changing the
// production clock or cadence. The completion callback is nil in production.
func (s *Service) runModelCatalogSync(ctx context.Context, resolve CatalogTargetResolver, tick <-chan time.Time, after func()) {
	for {
		if ctx.Err() != nil {
			return
		}
		id, err := resolve(ctx)
		if err == nil && id != "" {
			if _, syncErr := s.SyncStoredModelCatalog(ctx, id); syncErr != nil && ctx.Err() == nil {
				s.logger.WarnContext(ctx, "automatic model catalog sync failed")
			}
		}
		if after != nil {
			after()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
	}
}
