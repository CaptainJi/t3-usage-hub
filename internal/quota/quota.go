// Package quota defines the HTTP quota payload consumed by T3 Code.
//
// T3 Code's "HTTP quota source" (kind: "http") polls a URL with
// GET + Accept: application/json and expects:
//
//	{"version": 1, "accounts": [{"id", "label", "providerInstanceId"?, "windows": [
//	  {"id", "kind", "label", "usedPercent", "resetsAt"?}
//	]}]}
//
// The constraints below mirror packages/contracts/src/providerUsageLimits.ts
// and packages/contracts/src/providerInstance.ts in pingdotgg/t3code.
package quota

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// Window kinds accepted by T3 Code.
const (
	KindSession = "session"
	KindWeekly  = "weekly"
	KindMonthly = "monthly"
	KindOther   = "other"
)

// Response is the top-level document returned by GET /v1/quota.
type Response struct {
	Version  int       `json:"version"`
	Accounts []Account `json:"accounts"`
}

// Account is one quota card shown by T3 Code.
type Account struct {
	ID                 string   `json:"id"`
	Label              string   `json:"label"`
	ProviderInstanceID string   `json:"providerInstanceId,omitempty"`
	Windows            []Window `json:"windows"`
}

// Window is one quota bar inside an account.
type Window struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Label       string  `json:"label"`
	UsedPercent float64 `json:"usedPercent"`
	ResetsAt    string  `json:"resetsAt,omitempty"`
}

// ValidKind reports whether kind is one of T3 Code's window kinds.
func ValidKind(kind string) bool {
	switch kind {
	case KindSession, KindWeekly, KindMonthly, KindOther:
		return true
	default:
		return false
	}
}

// ClampPercent rounds v to two decimals and clamps it into [0, 100].
// NaN and infinite values become 0.
func ClampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	v = math.Round(v*100) / 100
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

var providerInstanceIDPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

// ValidateAccount checks an account against the constraints T3 Code enforces.
func ValidateAccount(a Account) error {
	if a.ID == "" || strings.TrimSpace(a.ID) != a.ID {
		return errors.New("account id must be a non-empty trimmed string")
	}
	if a.Label == "" || strings.TrimSpace(a.Label) != a.Label {
		return errors.New("account label must be a non-empty trimmed string")
	}
	if a.ProviderInstanceID != "" {
		if len(a.ProviderInstanceID) > 64 || !providerInstanceIDPattern.MatchString(a.ProviderInstanceID) {
			return fmt.Errorf("account %q: invalid providerInstanceId %q", a.ID, a.ProviderInstanceID)
		}
	}
	if len(a.Windows) == 0 {
		return fmt.Errorf("account %q: at least one window is required", a.ID)
	}
	seen := make(map[string]struct{}, len(a.Windows))
	for _, w := range a.Windows {
		if w.ID == "" || strings.TrimSpace(w.ID) != w.ID {
			return fmt.Errorf("account %q: window id must be a non-empty trimmed string", a.ID)
		}
		if _, dup := seen[w.ID]; dup {
			return fmt.Errorf("account %q: duplicate window id %q", a.ID, w.ID)
		}
		seen[w.ID] = struct{}{}
		if !ValidKind(w.Kind) {
			return fmt.Errorf("account %q window %q: invalid kind %q", a.ID, w.ID, w.Kind)
		}
		if w.Label == "" || strings.TrimSpace(w.Label) != w.Label {
			return fmt.Errorf("account %q window %q: label must be a non-empty trimmed string", a.ID, w.ID)
		}
		if math.IsNaN(w.UsedPercent) || math.IsInf(w.UsedPercent, 0) || w.UsedPercent < 0 || w.UsedPercent > 100 {
			return fmt.Errorf("account %q window %q: usedPercent must be between 0 and 100", a.ID, w.ID)
		}
		if w.ResetsAt != "" {
			if _, err := time.Parse(time.RFC3339Nano, w.ResetsAt); err != nil {
				return fmt.Errorf("account %q window %q: resetsAt must be an ISO-8601 timestamp: %v", a.ID, w.ID, err)
			}
		}
	}
	return nil
}

// ValidateResponse checks the whole payload and rejects duplicate account ids.
func ValidateResponse(r Response) error {
	if r.Version != 1 {
		return fmt.Errorf("unsupported quota version %d", r.Version)
	}
	if r.Accounts == nil {
		return errors.New("accounts must be an array")
	}
	seen := make(map[string]struct{}, len(r.Accounts))
	for _, a := range r.Accounts {
		if err := ValidateAccount(a); err != nil {
			return err
		}
		if _, dup := seen[a.ID]; dup {
			return fmt.Errorf("duplicate account id %q", a.ID)
		}
		seen[a.ID] = struct{}{}
	}
	return nil
}
