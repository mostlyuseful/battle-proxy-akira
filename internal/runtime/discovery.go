package runtime

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"time"

	"battle-proxy-akira/internal/provider"
	"battle-proxy-akira/internal/router"
)

const (
	initialRetry = time.Second
	maxRetry     = 5 * time.Minute
)

type discoveryRetry struct {
	name  string
	delay time.Duration
}

// Keep configured and discovered models separate. Never inherit a static list
// or a different provider's catalog when a reload changes configuration.
func (m *Manager) discover(snap *Snapshot) []discoveryRetry {
	old := m.current.Load()
	var pending []discoveryRetry
	for name, cfg := range snap.Config.Providers {
		if len(cfg.Models) != 0 {
			continue
		}
		delay := m.discoverOnce(context.Background(), snap, name, initialRetry)
		if delay == 0 {
			continue
		}
		if old != nil && reflect.DeepEqual(old.Config.Providers[name], cfg) {
			snap.Router.SetProviderModels(name, old.Router.ProviderModels(name))
		}
		pending = append(pending, discoveryRetry{name, delay})
	}
	return pending
}

// discoverOnce returns the delay until another attempt, or zero to stop.
func (m *Manager) discoverOnce(ctx context.Context, snap *Snapshot, name string, retry time.Duration) time.Duration {
	models, err := snap.Providers[name].Models(ctx)
	if ctx.Err() != nil {
		return 0
	}
	if err == nil && len(models) != 0 {
		snap.Router.SetProviderModels(name, router.Catalog(models))
		return 0
	}
	// Never log the upstream URL, response body or token-source errors.
	code, status := "empty_catalog", 0
	if err != nil {
		code = "discovery_error"
		var classified *provider.Error
		if errors.As(err, &classified) {
			code, status = classified.Code, classified.StatusCode
			if classified.RetryAfter != nil {
				retry = max(retry, time.Until(*classified.RetryAfter))
			}
		}
	}
	m.discoveryLogger().Warn("provider model discovery failed", "provider", name, "reason", code, "status", status, "retry_in", retry)
	return retry
}

func (m *Manager) discoveryLogger() *slog.Logger {
	if m.logger != nil {
		return m.logger
	}
	return slog.Default()
}

// activate runs only after a successful build. Old workers can publish only
// into their own router, never into a replacement snapshot.
func (m *Manager) activate(snap *Snapshot, pending []discoveryRetry) {
	if m.cancel != nil {
		m.cancel()
	}
	m.current.Store(snap)
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	for _, retry := range pending {
		m.workers.Add(1)
		go func() {
			defer m.workers.Done()
			m.recoverProvider(ctx, snap, retry)
		}()
	}
}

func (m *Manager) recoverProvider(ctx context.Context, snap *Snapshot, retry discoveryRetry) {
	delay := initialRetry
	timer := time.NewTimer(retry.delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		delay = min(delay*2, maxRetry)
		next := m.discoverOnce(ctx, snap, retry.name, delay)
		if ctx.Err() != nil {
			return
		}
		if next == 0 {
			m.discoveryLogger().Info("provider model discovery recovered", "provider", retry.name, "models", len(snap.Router.ProviderModels(retry.name)))
			return
		}
		timer.Reset(next)
	}
}

// Close stops background discovery and prevents future reloads. It does not
// cancel client requests that already hold a snapshot.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Unlock()
	m.workers.Wait()
}
