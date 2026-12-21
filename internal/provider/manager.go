package provider

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

// Adapter fetches the quota of one upstream account.
type Adapter interface {
	Name() string
	Type() string
	Fetch(ctx context.Context) (quota.Account, error)
}

// Manager refreshes all adapters on an interval, caches their last good
// results and serves them to T3 Code and the dashboard.
type Manager struct {
	adapters []Adapter
	interval time.Duration
	timeout  time.Duration
	maxStale time.Duration
	logger   *slog.Logger
	now      func() time.Time

	mu          sync.RWMutex
	states      []sourceState
	lastCycleAt time.Time
	cycles      int
}

type sourceState struct {
	name          string
	typ           string
	ok            bool
	lastAttemptAt time.Time
	lastSuccessAt time.Time
	lastError     string
	errorCount    int
	accounts      []quota.Account
	duration      time.Duration
}

// NewManager creates a manager. It does not fetch anything until RefreshOnce
// or Run is called.
func NewManager(adapters []Adapter, interval, timeout, maxStale time.Duration, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	states := make([]sourceState, len(adapters))
	for i, a := range adapters {
		states[i] = sourceState{name: a.Name(), typ: a.Type()}
	}
	return &Manager{
		adapters: adapters,
		interval: interval,
		timeout:  timeout,
		maxStale: maxStale,
		logger:   logger,
		now:      time.Now,
		states:   states,
	}
}

type fetchResult struct {
	account  quota.Account
	err      error
	duration time.Duration
}

// RefreshOnce fetches every source concurrently, bounded by the per-request
// timeout, and updates the cache. It never returns early on a single failure.
func (m *Manager) RefreshOnce(ctx context.Context) {
	results := make([]fetchResult, len(m.adapters))
	var wg sync.WaitGroup
	for i, adapter := range m.adapters {
		wg.Add(1)
		go func(i int, adapter Adapter) {
			defer wg.Done()
			reqCtx, cancel := context.WithTimeout(ctx, m.timeout)
			defer cancel()
			started := time.Now()
			account, err := adapter.Fetch(reqCtx)
			results[i] = fetchResult{account: account, err: err, duration: time.Since(started)}
		}(i, adapter)
	}
	wg.Wait()

	now := m.now().UTC()
	type logEntry struct {
		level slog.Level
		msg   string
		args  []any
	}
	var logs []logEntry

	m.mu.Lock()
	next := make([]sourceState, len(m.adapters))
	for i, adapter := range m.adapters {
		prev := m.states[i]
		ns := prev
		ns.name, ns.typ = adapter.Name(), adapter.Type()
		ns.lastAttemptAt = now
		ns.duration = results[i].duration
		err := results[i].err
		var account quota.Account
		if err == nil {
			account = results[i].account
			account.ID = ns.name // guarantees unique, stable account ids
			if account.Windows == nil {
				account.Windows = []quota.Window{}
			}
			if vErr := quota.ValidateAccount(account); vErr != nil {
				err = fmt.Errorf("invalid account data: %w", vErr)
			}
		}
		if err != nil {
			ns.ok = false
			ns.errorCount++
			ns.lastError = err.Error()
			level := slog.LevelDebug
			msg := "source refresh still failing"
			if prev.lastAttemptAt.IsZero() || prev.ok || prev.errorCount == 0 {
				level = slog.LevelWarn
				msg = "source refresh failed"
			}
			logs = append(logs, logEntry{level: level, msg: msg, args: []any{
				"source", ns.name, "type", ns.typ, "error", ns.lastError, "duration_ms", ns.duration.Milliseconds(),
			}})
		} else {
			wasFailing := !prev.lastAttemptAt.IsZero() && !prev.ok
			ns.ok = true
			ns.errorCount = 0
			ns.lastError = ""
			ns.lastSuccessAt = now
			ns.accounts = []quota.Account{account}
			if wasFailing {
				logs = append(logs, logEntry{level: slog.LevelInfo, msg: "source recovered", args: []any{
					"source", ns.name, "type", ns.typ, "duration_ms", ns.duration.Milliseconds(),
				}})
			} else {
				logs = append(logs, logEntry{level: slog.LevelDebug, msg: "source refreshed", args: []any{
					"source", ns.name, "type", ns.typ, "duration_ms", ns.duration.Milliseconds(),
				}})
			}
		}
		next[i] = ns
	}
	m.states = next
	m.lastCycleAt = now
	m.cycles++
	m.mu.Unlock()

	for _, entry := range logs {
		m.logger.Log(ctx, entry.level, entry.msg, entry.args...)
	}
}

// Run refreshes once per interval until ctx is cancelled. Call RefreshOnce
// once before Run to populate the cache at startup.
func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.RefreshOnce(ctx)
		}
	}
}

// servedAccountsLocked returns the accounts currently servable for a source.
// Fresh readings are always served. After a failure, the last good reading is
// served until max_stale elapses (0 means it never expires).
func (m *Manager) servedAccountsLocked(st sourceState, at time.Time) []quota.Account {
	if len(st.accounts) == 0 {
		return nil
	}
	if st.ok {
		return st.accounts
	}
	if st.lastSuccessAt.IsZero() {
		return nil
	}
	if m.maxStale > 0 && at.Sub(st.lastSuccessAt) > m.maxStale {
		return nil
	}
	return st.accounts
}

func cloneAccount(a quota.Account) quota.Account {
	out := a
	out.Windows = append([]quota.Window(nil), a.Windows...)
	return out
}

// Quota returns the T3 Code payload and whether any usable account exists.
func (m *Manager) Quota(at time.Time) (quota.Response, bool) {
	at = at.UTC()
	m.mu.RLock()
	defer m.mu.RUnlock()
	accounts := make([]quota.Account, 0, len(m.states))
	for _, st := range m.states {
		for _, a := range m.servedAccountsLocked(st, at) {
			accounts = append(accounts, cloneAccount(a))
		}
	}
	return quota.Response{Version: 1, Accounts: accounts}, len(accounts) > 0
}

// SourceStatus is the dashboard/metrics view of one source.
type SourceStatus struct {
	Name          string          `json:"name"`
	Type          string          `json:"type"`
	OK            bool            `json:"ok"`
	Stale         bool            `json:"stale"`
	Expired       bool            `json:"expired"`
	LastAttemptAt *time.Time      `json:"lastAttemptAt,omitempty"`
	LastSuccessAt *time.Time      `json:"lastSuccessAt,omitempty"`
	LastError     string          `json:"lastError,omitempty"`
	ErrorCount    int             `json:"errorCount"`
	DurationMs    int64           `json:"durationMs"`
	Accounts      []quota.Account `json:"accounts"`
}

// Status is the JSON document served by GET /api/status.
type Status struct {
	GeneratedAt            time.Time      `json:"generatedAt"`
	RefreshIntervalSeconds int            `json:"refreshIntervalSeconds"`
	MaxStaleSeconds        int            `json:"maxStaleSeconds"`
	Sources                []SourceStatus `json:"sources"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// Status returns a consistent view of all sources at the given time.
func (m *Manager) Status(at time.Time) Status {
	at = at.UTC()
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := Status{
		GeneratedAt:            m.lastCycleAt,
		RefreshIntervalSeconds: int(m.interval / time.Second),
		MaxStaleSeconds:        int(m.maxStale / time.Second),
		Sources:                make([]SourceStatus, 0, len(m.states)),
	}
	for _, st := range m.states {
		served := m.servedAccountsLocked(st, at)
		expired := !st.ok && len(st.accounts) > 0 && len(served) == 0
		accounts := make([]quota.Account, 0, len(served))
		for _, a := range served {
			accounts = append(accounts, cloneAccount(a))
		}
		out.Sources = append(out.Sources, SourceStatus{
			Name:          st.name,
			Type:          st.typ,
			OK:            st.ok,
			Stale:         !st.ok && len(served) > 0,
			Expired:       expired,
			LastAttemptAt: timePtr(st.lastAttemptAt),
			LastSuccessAt: timePtr(st.lastSuccessAt),
			LastError:     st.lastError,
			ErrorCount:    st.errorCount,
			DurationMs:    st.duration.Milliseconds(),
			Accounts:      accounts,
		})
	}
	return out
}
