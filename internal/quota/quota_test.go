package quota

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func validAccount() Account {
	return Account{
		ID:      "relay",
		Label:   "Relay token",
		Windows: []Window{{ID: "quota", Kind: KindOther, Label: "Key quota", UsedPercent: 12.35}},
	}
}

func TestValidateResponse(t *testing.T) {
	resp := Response{Version: 1, Accounts: []Account{validAccount()}}
	if err := ValidateResponse(resp); err != nil {
		t.Fatalf("valid response rejected: %v", err)
	}

	empty := Response{Version: 1, Accounts: []Account{}}
	if err := ValidateResponse(empty); err != nil {
		t.Fatalf("empty accounts array should be valid: %v", err)
	}

	if err := ValidateResponse(Response{Version: 2, Accounts: []Account{}}); err == nil {
		t.Error("expected unsupported version error")
	}
	if err := ValidateResponse(Response{Version: 1, Accounts: nil}); err == nil {
		t.Error("expected nil accounts error")
	}
	dup := validAccount()
	dup.Label = "second"
	if err := ValidateResponse(Response{Version: 1, Accounts: []Account{validAccount(), dup}}); err == nil || !strings.Contains(err.Error(), "duplicate account id") {
		t.Errorf("expected duplicate account error, got %v", err)
	}
}

func TestValidateAccountRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Account)
		want   string
	}{
		{"empty id", func(a *Account) { a.ID = "" }, "account id"},
		{"untrimmed id", func(a *Account) { a.ID = " relay" }, "account id"},
		{"empty label", func(a *Account) { a.Label = " " }, "account label"},
		{"bad provider id", func(a *Account) { a.ProviderInstanceID = "1bad" }, "providerInstanceId"},
		{"no windows", func(a *Account) { a.Windows = nil }, "at least one window"},
		{"empty window id", func(a *Account) { a.Windows[0].ID = "" }, "window id"},
		{"duplicate window id", func(a *Account) { a.Windows = append(a.Windows, a.Windows[0]) }, "duplicate window id"},
		{"bad kind", func(a *Account) { a.Windows[0].Kind = "yearly" }, "invalid kind"},
		{"empty window label", func(a *Account) { a.Windows[0].Label = "" }, "label"},
		{"percent low", func(a *Account) { a.Windows[0].UsedPercent = -0.1 }, "usedPercent"},
		{"percent high", func(a *Account) { a.Windows[0].UsedPercent = 100.01 }, "usedPercent"},
		{"percent NaN", func(a *Account) { a.Windows[0].UsedPercent = math.NaN() }, "usedPercent"},
		{"bad resetsAt", func(a *Account) { a.Windows[0].ResetsAt = "tomorrow" }, "resetsAt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := validAccount()
			tc.mutate(&a)
			err := ValidateAccount(a)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateAccount error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestValidateAccountAcceptsOptionalFields(t *testing.T) {
	a := validAccount()
	a.ProviderInstanceID = "codex-work_1"
	a.Windows[0].Kind = KindMonthly
	a.Windows[0].ResetsAt = "2026-12-31T23:59:59Z"
	if err := ValidateAccount(a); err != nil {
		t.Fatalf("valid account rejected: %v", err)
	}
}

func TestClampPercent(t *testing.T) {
	cases := map[float64]float64{
		12.3456:     12.35,
		12.3444:     12.34,
		-5:          0,
		150:         100,
		math.NaN():  0,
		math.Inf(1): 0,
	}
	for in, want := range cases {
		if got := ClampPercent(in); got != want {
			t.Errorf("ClampPercent(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestResponseJSONShapeMatchesT3Contract(t *testing.T) {
	acct := validAccount()
	acct.ProviderInstanceID = "codex"
	acct.Windows[0].ResetsAt = "2026-12-21T12:00:00Z"
	raw, err := json.Marshal(Response{Version: 1, Accounts: []Account{acct}})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := `{"version":1,"accounts":[{"id":"relay","label":"Relay token","providerInstanceId":"codex","windows":[{"id":"quota","kind":"other","label":"Key quota","usedPercent":12.35,"resetsAt":"2026-12-21T12:00:00Z"}]}]}`
	if string(raw) != want {
		t.Errorf("JSON mismatch\n got: %s\nwant: %s", raw, want)
	}

	empty, _ := json.Marshal(Response{Version: 1, Accounts: []Account{}})
	if string(empty) != `{"version":1,"accounts":[]}` {
		t.Errorf("empty response JSON = %s", empty)
	}

	noReset, _ := json.Marshal(Window{ID: "quota", Kind: "other", Label: "Key quota"})
	if strings.Contains(string(noReset), "resetsAt") {
		t.Errorf("resetsAt should be omitted when empty: %s", noReset)
	}
}
