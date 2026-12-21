package provider

import (
	"fmt"
	"net/http"

	"github.com/CaptainJi/t3-usage-hub/internal/config"
)

// BuildAdapters constructs adapters for every enabled source, in config order.
func BuildAdapters(cfg *config.Config, client *http.Client, userAgent string) ([]Adapter, error) {
	adapters := make([]Adapter, 0, len(cfg.Sources))
	for _, src := range cfg.Sources {
		if !src.IsEnabled() {
			continue
		}
		switch src.Type {
		case "newapi":
			adapters = append(adapters, NewNewAPIAdapter(
				src.Name, src.Label, src.ProviderInstanceID, src.BaseURL, src.APIKey,
				src.WindowKind, src.WindowLabel, userAgent, client,
			))
		case "minimax":
			baseURL := src.BaseURL
			if baseURL == "" {
				if src.Region == "global" {
					baseURL = MiniMaxGlobalBaseURL
				} else {
					baseURL = MiniMaxCNBaseURL
				}
			}
			adapters = append(adapters, NewMiniMaxAdapter(
				src.Name, src.Label, src.ProviderInstanceID, baseURL, src.APIKey,
				src.SessionLabel, src.WeeklyLabel, userAgent, client,
			))
		default:
			return nil, fmt.Errorf("source %q: unsupported type %q", src.Name, src.Type)
		}
	}
	return adapters, nil
}
