package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

// NewAPIAdapter reads the quota of one API token from a New API / One API
// compatible relay via GET /api/usage/token.
type NewAPIAdapter struct {
	name               string
	label              string
	providerInstanceID string
	baseURL            string
	apiKey             string
	windowKind         string
	windowLabel        string
	userAgent          string
	client             *http.Client
}

// NewNewAPIAdapter creates an adapter for a relay token.
func NewNewAPIAdapter(name, label, providerInstanceID, baseURL, apiKey, windowKind, windowLabel, userAgent string, client *http.Client) *NewAPIAdapter {
	return &NewAPIAdapter{
		name:               name,
		label:              label,
		providerInstanceID: providerInstanceID,
		baseURL:            strings.TrimRight(baseURL, "/"),
		apiKey:             apiKey,
		windowKind:         windowKind,
		windowLabel:        windowLabel,
		userAgent:          userAgent,
		client:             client,
	}
}

// Name implements Adapter.
func (a *NewAPIAdapter) Name() string { return a.name }

// Type implements Adapter.
func (a *NewAPIAdapter) Type() string { return "newapi" }

// Fetch implements Adapter.
func (a *NewAPIAdapter) Fetch(ctx context.Context) (quota.Account, error) {
	body, err := fetchJSON(ctx, a.client, a.baseURL+"/api/usage/token", a.apiKey, a.userAgent)
	var statusErr *httpStatusError
	// Older One API builds only register the trailing-slash route. Go follows
	// same-host 301 redirects, but some deployments answer 404/405 directly.
	if errors.As(err, &statusErr) && (statusErr.Code == http.StatusNotFound || statusErr.Code == http.StatusMethodNotAllowed) {
		body2, err2 := fetchJSON(ctx, a.client, a.baseURL+"/api/usage/token/", a.apiKey, a.userAgent)
		if err2 == nil {
			body, err = body2, nil
		} else {
			err = err2
		}
	}
	if err != nil {
		return quota.Account{}, err
	}
	return a.parse(body)
}

type newAPIEnvelope struct {
	Code    json.RawMessage `json:"code"`
	Success *bool           `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type newAPITokenData struct {
	Object         string    `json:"object"`
	Name           string    `json:"name"`
	TotalGranted   flexFloat `json:"total_granted"`
	TotalUsed      flexFloat `json:"total_used"`
	TotalAvailable flexFloat `json:"total_available"`
	UnlimitedQuota *bool     `json:"unlimited_quota"`
}

// parseSuccessFlag interprets the envelope status fields. It returns
// (value, present). true/false, 0/200 and their string forms are understood.
func parseSuccessFlag(raw json.RawMessage) (bool, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return false, false
	}
	if strings.HasPrefix(s, "\"") {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return false, true
		}
		s = strings.TrimSpace(str)
	}
	switch strings.ToLower(s) {
	case "true", "0", "200", "ok", "success":
		return true, true
	case "false", "1":
		return false, true
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return n == 0 || n == 200, true
	}
	return false, true
}

func (a *NewAPIAdapter) parse(body []byte) (quota.Account, error) {
	var env newAPIEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return quota.Account{}, fmt.Errorf("relay returned invalid JSON: %w", err)
	}
	if ok, present := parseSuccessFlag(env.Code); present && !ok {
		if msg := sanitizeMessage(env.Message); msg != "" {
			return quota.Account{}, fmt.Errorf("relay rejected the request: %s", msg)
		}
		return quota.Account{}, errors.New("relay rejected the request")
	}
	if env.Success != nil && !*env.Success {
		if msg := sanitizeMessage(env.Message); msg != "" {
			return quota.Account{}, fmt.Errorf("relay rejected the request: %s", msg)
		}
		return quota.Account{}, errors.New("relay rejected the request")
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return quota.Account{}, errors.New("relay response has no data")
	}

	var data newAPITokenData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return quota.Account{}, fmt.Errorf("relay returned an unexpected token usage payload: %w", err)
	}

	label := a.label
	if label == "" {
		label = strings.TrimSpace(data.Name)
	}
	if label == "" {
		label = a.name
	}

	unlimited := data.UnlimitedQuota != nil && *data.UnlimitedQuota
	if unlimited {
		// T3 Code has no "unlimited" percentage. Show an explicit 0% bar
		// labelled "Unlimited quota" instead of inventing a cap.
		return quota.Account{
			ID:                 a.name,
			Label:              label,
			ProviderInstanceID: a.providerInstanceID,
			Windows: []quota.Window{{
				ID:          "quota",
				Kind:        quota.KindOther,
				Label:       "Unlimited quota",
				UsedPercent: 0,
			}},
		}, nil
	}

	if data.TotalGranted.Set && data.TotalGranted.Value < 0 ||
		data.TotalUsed.Set && data.TotalUsed.Value < 0 ||
		data.TotalAvailable.Set && data.TotalAvailable.Value < 0 {
		return quota.Account{}, errors.New("relay returned negative quota values")
	}
	if !data.TotalGranted.Set && data.TotalUsed.Set && data.TotalAvailable.Set {
		// Some forks omit total_granted; derive it from used + available.
		data.TotalGranted = flexFloat{Value: data.TotalUsed.Value + data.TotalAvailable.Value, Set: true}
	}
	if !data.TotalGranted.Set || data.TotalGranted.Value <= 0 {
		return quota.Account{}, errors.New("relay reports no granted quota for this token")
	}
	var used float64
	switch {
	case data.TotalUsed.Set:
		used = data.TotalUsed.Value
	case data.TotalAvailable.Set:
		used = data.TotalGranted.Value - data.TotalAvailable.Value
	default:
		return quota.Account{}, errors.New("relay response has neither total_used nor total_available")
	}
	percent := quota.ClampPercent(used / data.TotalGranted.Value * 100)
	return quota.Account{
		ID:                 a.name,
		Label:              label,
		ProviderInstanceID: a.providerInstanceID,
		Windows: []quota.Window{{
			ID:          "quota",
			Kind:        a.windowKind,
			Label:       a.windowLabel,
			UsedPercent: percent,
		}},
	}, nil
}
