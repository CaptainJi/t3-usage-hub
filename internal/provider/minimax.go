package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

// MiniMax M Plan API origins. Keys are region-specific and not interchangeable.
const (
	MiniMaxCNBaseURL     = "https://api.minimax.cn"
	MiniMaxGlobalBaseURL = "https://api.minimax.io"
	miniMaxUsagePath     = "/backend/account/token_plan/remains_percent"

	miniMaxStatusActive    = 1
	miniMaxStatusExhausted = 2
	miniMaxStatusNoLimit   = 3
)

// MiniMaxAdapter reads M Plan quota windows (5-hour and weekly) using an
// M Plan subscription key.
type MiniMaxAdapter struct {
	name               string
	label              string
	providerInstanceID string
	baseURL            string
	apiKey             string
	sessionLabel       string
	weeklyLabel        string
	userAgent          string
	client             *http.Client
}

// NewMiniMaxAdapter creates an adapter for one MiniMax M Plan key.
func NewMiniMaxAdapter(name, label, providerInstanceID, baseURL, apiKey, sessionLabel, weeklyLabel, userAgent string, client *http.Client) *MiniMaxAdapter {
	return &MiniMaxAdapter{
		name:               name,
		label:              label,
		providerInstanceID: providerInstanceID,
		baseURL:            strings.TrimRight(baseURL, "/"),
		apiKey:             apiKey,
		sessionLabel:       sessionLabel,
		weeklyLabel:        weeklyLabel,
		userAgent:          userAgent,
		client:             client,
	}
}

// Name implements Adapter.
func (a *MiniMaxAdapter) Name() string { return a.name }

// Type implements Adapter.
func (a *MiniMaxAdapter) Type() string { return "minimax" }

// Fetch implements Adapter.
func (a *MiniMaxAdapter) Fetch(ctx context.Context) (quota.Account, error) {
	body, err := fetchJSON(ctx, a.client, a.baseURL+miniMaxUsagePath, a.apiKey, a.userAgent)
	if err != nil {
		return quota.Account{}, err
	}
	return a.parse(body)
}

type miniMaxEnvelope struct {
	ModelRemains []miniMaxRemain `json:"model_remains"`
	BaseResp     *struct {
		StatusCode flexInt `json:"status_code"`
		StatusMsg  string  `json:"status_msg"`
	} `json:"base_resp"`
}

type miniMaxRemain struct {
	ModelName                  string       `json:"model_name"`
	CurrentIntervalUsedPercent percentField `json:"current_interval_used_percent"`
	CurrentIntervalTotalPct    percentField `json:"current_interval_total_percent"`
	CurrentIntervalStatus      flexInt      `json:"current_interval_status"`
	EndTime                    flexInt      `json:"end_time"`
	CurrentWeeklyUsedPercent   percentField `json:"current_weekly_used_percent"`
	CurrentWeeklyTotalPct      percentField `json:"current_weekly_total_percent"`
	CurrentWeeklyStatus        flexInt      `json:"current_weekly_status"`
	WeeklyEndTime              flexInt      `json:"weekly_end_time"`
}

func (a *MiniMaxAdapter) parse(body []byte) (quota.Account, error) {
	var env miniMaxEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return quota.Account{}, fmt.Errorf("minimax returned invalid JSON: %w", err)
	}
	if env.BaseResp != nil && env.BaseResp.StatusCode.Set && env.BaseResp.StatusCode.Value != 0 {
		msg := sanitizeMessage(env.BaseResp.StatusMsg)
		if msg != "" {
			return quota.Account{}, fmt.Errorf("minimax API error %d: %s", env.BaseResp.StatusCode.Value, msg)
		}
		return quota.Account{}, fmt.Errorf("minimax API error %d", env.BaseResp.StatusCode.Value)
	}
	if len(env.ModelRemains) == 0 {
		return quota.Account{}, errors.New("minimax response has no model_remains entries")
	}
	entry := env.ModelRemains[0]
	for _, candidate := range env.ModelRemains {
		if candidate.ModelName == "general" {
			entry = candidate
			break
		}
	}

	windows := make([]quota.Window, 0, 2)
	session, err := buildMiniMaxWindow("session", quota.KindSession, a.sessionLabel,
		entry.CurrentIntervalUsedPercent, entry.CurrentIntervalTotalPct, entry.CurrentIntervalStatus, entry.EndTime)
	if err != nil {
		return quota.Account{}, fmt.Errorf("minimax 5-hour window: %w", err)
	}
	if session != nil {
		windows = append(windows, *session)
	}
	weekly, err := buildMiniMaxWindow("weekly", quota.KindWeekly, a.weeklyLabel,
		entry.CurrentWeeklyUsedPercent, entry.CurrentWeeklyTotalPct, entry.CurrentWeeklyStatus, entry.WeeklyEndTime)
	if err != nil {
		return quota.Account{}, fmt.Errorf("minimax weekly window: %w", err)
	}
	if weekly != nil {
		windows = append(windows, *weekly)
	}
	if len(windows) == 0 {
		return quota.Account{}, errors.New("minimax response has no finite quota windows (all limits are unlimited or missing)")
	}

	label := a.label
	if label == "" {
		label = "MiniMax M Plan"
	}
	return quota.Account{
		ID:                 a.name,
		Label:              label,
		ProviderInstanceID: a.providerInstanceID,
		Windows:            windows,
	}, nil
}

// buildMiniMaxWindow converts one official MiniMax window into a T3 window.
// It returns (nil, nil) when the official API reports no limit for the window
// (status 3, e.g. the 5-hour window on the Scale tier) or omits it entirely.
func buildMiniMaxWindow(id, kind, label string, usedPct, totalPct percentField, status flexInt, endTime flexInt) (*quota.Window, error) {
	if status.Set && status.Value == miniMaxStatusNoLimit {
		return nil, nil
	}
	exhausted := status.Set && status.Value == miniMaxStatusExhausted
	if !usedPct.Set && !exhausted {
		return nil, nil
	}

	var percent float64
	if exhausted {
		// Status 2 means exhausted even if the percentage string is missing.
		percent = 100
	} else {
		used, err := usedPct.Value()
		if err != nil {
			return nil, err
		}
		percent = used
		if totalPct.Set {
			total, err := totalPct.Value()
			if err != nil {
				return nil, err
			}
			// total is normally 100%. If a pool exposes less, express usage
			// relative to the pool's own total.
			if total > 0 && total != 100 {
				percent = used / total * 100
			}
		}
	}

	w := quota.Window{
		ID:          id,
		Kind:        kind,
		Label:       label,
		UsedPercent: quota.ClampPercent(percent),
	}
	if endTime.Set && endTime.Value > 0 {
		w.ResetsAt = time.UnixMilli(endTime.Value).UTC().Format(time.RFC3339)
	}
	return &w, nil
}
