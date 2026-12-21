package provider

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

type fakeAdapter struct {
	name    string
	typ     string
	mu      sync.Mutex
	account quota.Account
	err     error
	calls   int
}

func (f *fakeAdapter) Name() string { return f.name }
func (f *fakeAdapter) Type() string { return f.typ }

func (f *fakeAdapter) set(account quota.Account, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.account, f.err = account, err
}

func (f *fakeAdapter) Fetch(ctx context.Context) (quota.Account, error) {
	f.mu.Lock()
	f.calls++
	account, err := f.account, f.err
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return quota.Account{}, err
	}
	return account, err
}

func testAccount(label string, used float64) quota.Account {
	return quota.Account{
		ID:      "adapter-supplied-id",
		Label:   label,
		Windows: []quota.Window{{ID: "quota", Kind: quota.KindOther, Label: "Key quota", UsedPercent: used}},
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestManagerFreshStaleExpiredAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	adapter := &fakeAdapter{name: "relay", typ: "newapi", account: testAccount("Fresh", 25)}
	m := NewManager([]Adapter{adapter}, time.Minute, time.Second, 10*time.Minute, discardLogger())
	m.now = func() time.Time { return now }

	m.RefreshOnce(context.Background())
	resp, ok := m.Quota(now)
	if !ok || len(resp.Accounts) != 1 {
		t.Fatalf("fresh quota = %+v, ok=%v", resp, ok)
	}
	if resp.Accounts[0].ID != "relay" || resp.Accounts[0].Windows[0].UsedPercent != 25 {
		t.Errorf("account = %+v", resp.Accounts[0])
	}
	if err := quota.ValidateResponse(resp); err != nil {
		t.Errorf("response invalid: %v", err)
	}
	st := m.Status(now)
	if len(st.Sources) != 1 || !st.Sources[0].OK || st.Sources[0].Stale || st.Sources[0].ErrorCount != 0 {
		t.Fatalf("fresh status = %+v", st.Sources)
	}

	// Upstream fails: cached data is served as stale.
	adapter.set(quota.Account{}, errors.New("upstream HTTP 401: bad key"))
	now = now.Add(time.Minute)
	m.RefreshOnce(context.Background())
	resp, ok = m.Quota(now)
	if !ok || len(resp.Accounts) != 1 || resp.Accounts[0].Label != "Fresh" {
		t.Fatalf("stale quota = %+v, ok=%v", resp, ok)
	}
	st = m.Status(now)
	src := st.Sources[0]
	if src.OK || !src.Stale || src.Expired || src.ErrorCount != 1 || src.LastError != "upstream HTTP 401: bad key" || len(src.Accounts) != 1 {
		t.Errorf("stale status = %+v", src)
	}
	if src.LastSuccessAt == nil || !src.LastSuccessAt.Equal(time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("lastSuccessAt = %v", src.LastSuccessAt)
	}

	// Another failure increments the error count.
	now = now.Add(time.Minute)
	m.RefreshOnce(context.Background())
	if got := m.Status(now).Sources[0].ErrorCount; got != 2 {
		t.Errorf("errorCount = %d, want 2", got)
	}

	// Past max_stale the old reading is no longer served to T3.
	now = now.Add(11 * time.Minute)
	resp, ok = m.Quota(now)
	if ok || len(resp.Accounts) != 0 {
		t.Fatalf("expired quota = %+v, ok=%v; want empty", resp, ok)
	}
	if resp.Accounts == nil {
		t.Error("accounts slice must not be nil so JSON encodes []")
	}
	st = m.Status(now)
	src = st.Sources[0]
	if src.OK || src.Stale || !src.Expired || len(src.Accounts) != 0 || src.LastError == "" {
		t.Errorf("expired status = %+v", src)
	}

	// Recovery replaces the cached reading and clears the failure state.
	adapter.set(testAccount("Recovered", 60), nil)
	now = now.Add(time.Minute)
	m.RefreshOnce(context.Background())
	resp, ok = m.Quota(now)
	if !ok || resp.Accounts[0].Label != "Recovered" || resp.Accounts[0].Windows[0].UsedPercent != 60 {
		t.Fatalf("recovered quota = %+v, ok=%v", resp, ok)
	}
	src = m.Status(now).Sources[0]
	if !src.OK || src.Stale || src.Expired || src.ErrorCount != 0 || src.LastError != "" {
		t.Errorf("recovered status = %+v", src)
	}
}

func TestManagerMaxStaleZeroNeverExpires(t *testing.T) {
	now := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	adapter := &fakeAdapter{name: "mm", typ: "minimax", account: testAccount("M", 10)}
	m := NewManager([]Adapter{adapter}, time.Minute, time.Second, 0, discardLogger())
	m.now = func() time.Time { return now }
	m.RefreshOnce(context.Background())

	adapter.set(quota.Account{}, errors.New("boom"))
	now = now.Add(24 * time.Hour)
	m.RefreshOnce(context.Background())
	resp, ok := m.Quota(now.Add(365 * 24 * time.Hour))
	if !ok || len(resp.Accounts) != 1 {
		t.Fatalf("max_stale=0 should serve cached data forever, got %+v ok=%v", resp, ok)
	}
	if src := m.Status(now.Add(time.Hour)).Sources[0]; !src.Stale || src.Expired {
		t.Errorf("status = %+v", src)
	}
}

func TestManagerPartialFailureAndInvalidAccounts(t *testing.T) {
	now := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	good := &fakeAdapter{name: "good", typ: "newapi", account: testAccount("Good", 10)}
	bad := &fakeAdapter{name: "bad", typ: "newapi", account: testAccount("Bad", 20)}
	m := NewManager([]Adapter{good, bad}, time.Minute, time.Second, time.Minute, discardLogger())
	m.now = func() time.Time { return now }
	m.RefreshOnce(context.Background())
	resp, ok := m.Quota(now)
	if !ok || len(resp.Accounts) != 2 {
		t.Fatalf("initial quota = %+v ok=%v", resp, ok)
	}
	if resp.Accounts[0].ID != "good" || resp.Accounts[1].ID != "bad" {
		t.Errorf("account ids = %q, %q; want adapter names", resp.Accounts[0].ID, resp.Accounts[1].ID)
	}

	// bad starts failing with no previous success -> it disappears from quota;
	// good keeps working. A brand-new source with an invalid account is rejected.
	bad.set(quota.Account{}, errors.New("boom"))
	newBad := &fakeAdapter{name: "invalid", typ: "minimax", account: quota.Account{ID: "invalid", Label: "  "}}
	m2 := NewManager([]Adapter{good, bad, newBad}, time.Minute, time.Second, time.Minute, discardLogger())
	m2.now = func() time.Time { return now }
	m2.RefreshOnce(context.Background())
	resp, ok = m2.Quota(now)
	if !ok || len(resp.Accounts) != 1 || resp.Accounts[0].ID != "good" {
		t.Fatalf("quota after failures = %+v ok=%v", resp, ok)
	}
	src := m2.Status(now).Sources[2]
	if src.OK || src.Stale || src.Expired || src.ErrorCount != 1 || src.Accounts == nil || len(src.Accounts) != 0 {
		t.Errorf("invalid source status = %+v", src)
	}
	if got := m2.Status(now).Sources[2].LastError; got == "" || !contains(got, "account label") {
		t.Errorf("invalid source error = %q", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
