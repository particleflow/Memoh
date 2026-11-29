package core

import (
	"log/slog"
	"time"

	sessionruntime "github.com/felinics/memoh/internal/agent/runtime/session"
	"github.com/felinics/memoh/internal/agent/runtime/session/ledger"
	"github.com/felinics/memoh/internal/config"
	"github.com/felinics/memoh/internal/followupqueue"
)

func newSessionRuntimeManager(log *slog.Logger, cfg config.Config, runs ledger.Store, fence sessionruntime.FenceActivator, durable *followupqueue.Backend) (*sessionruntime.Manager, error) {
	var manager *sessionruntime.Manager
	var err error
	if durable == nil {
		manager, err = sessionruntime.NewManagerFromConfig(log, cfg.SessionRuntime, runs, fence)
	} else {
		var stateTTL, leaseTTL, lossGrace time.Duration
		stateTTL, err = time.ParseDuration(cfg.SessionRuntime.StateTTLOrDefault())
		if err != nil {
			return nil, err
		}
		leaseTTL, err = cfg.SessionRuntime.OwnerLeaseTTLDuration()
		if err != nil {
			return nil, err
		}
		lossGrace, err = cfg.SessionRuntime.BackendLossGraceDuration()
		if err != nil {
			return nil, err
		}
		manager = sessionruntime.NewManager(durable, sessionruntime.Options{StateTTL: stateTTL, OwnerLeaseTTL: leaseTTL, BackendLossGrace: lossGrace, Cluster: cfg.SessionRuntime.Cluster, Ledger: runs, Fence: fence, Logger: log})
	}
	return manager, err
}
