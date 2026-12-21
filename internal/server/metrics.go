package server

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// promLabelValue escapes a label value per the Prometheus text exposition format.
func promLabelValue(v string) string {
	var b strings.Builder
	for _, r := range v {
		switch r {
		case '\\':
			b.WriteString("\\\\")
		case '"':
			b.WriteString("\\\"")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			// drop carriage returns
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func metricFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func metricSeconds(t time.Time) string {
	return strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', 3, 64)
}

func (s *Server) metricsText() string {
	now := s.now()
	status := s.manager.Status(now)
	var b strings.Builder

	writeHeader := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}

	writeHeader("t3_usage_hub_build_info", "Build information for t3-usage-hub.", "gauge")
	fmt.Fprintf(&b, "t3_usage_hub_build_info{version=\"%s\",commit=\"%s\"} 1\n",
		promLabelValue(s.info.Version), promLabelValue(s.info.Commit))

	writeHeader("t3_usage_hub_last_refresh_timestamp_seconds", "Unix time of the last completed refresh cycle.", "gauge")
	if !status.GeneratedAt.IsZero() {
		fmt.Fprintf(&b, "t3_usage_hub_last_refresh_timestamp_seconds %s\n", metricSeconds(status.GeneratedAt))
	}

	totalAccounts := 0
	for _, src := range status.Sources {
		totalAccounts += len(src.Accounts)
	}
	writeHeader("t3_usage_hub_accounts", "Number of quota accounts currently served to T3 Code.", "gauge")
	fmt.Fprintf(&b, "t3_usage_hub_accounts %d\n", totalAccounts)

	sourceLabels := func(srcName, srcType string) string {
		return fmt.Sprintf("source=\"%s\",type=\"%s\"", promLabelValue(srcName), promLabelValue(srcType))
	}

	writeHeader("t3_usage_hub_source_up", "Whether the last refresh of a source succeeded (1) or failed (0).", "gauge")
	for _, src := range status.Sources {
		up := 0
		if src.OK {
			up = 1
		}
		fmt.Fprintf(&b, "t3_usage_hub_source_up{%s} %d\n", sourceLabels(src.Name, src.Type), up)
	}

	writeHeader("t3_usage_hub_source_stale", "Whether a source is serving its last good reading after a failed refresh (1) or not (0).", "gauge")
	for _, src := range status.Sources {
		stale := 0
		if src.Stale {
			stale = 1
		}
		fmt.Fprintf(&b, "t3_usage_hub_source_stale{%s} %d\n", sourceLabels(src.Name, src.Type), stale)
	}

	writeHeader("t3_usage_hub_source_consecutive_errors", "Number of consecutive failed refreshes for a source.", "gauge")
	for _, src := range status.Sources {
		fmt.Fprintf(&b, "t3_usage_hub_source_consecutive_errors{%s} %d\n", sourceLabels(src.Name, src.Type), src.ErrorCount)
	}

	writeHeader("t3_usage_hub_source_duration_seconds", "Duration of the last fetch of a source.", "gauge")
	for _, src := range status.Sources {
		fmt.Fprintf(&b, "t3_usage_hub_source_duration_seconds{%s} %s\n", sourceLabels(src.Name, src.Type), metricFloat(float64(src.DurationMs)/1000))
	}

	writeHeader("t3_usage_hub_source_last_attempt_timestamp_seconds", "Unix time of the last refresh attempt for a source.", "gauge")
	for _, src := range status.Sources {
		if src.LastAttemptAt != nil && !src.LastAttemptAt.IsZero() {
			fmt.Fprintf(&b, "t3_usage_hub_source_last_attempt_timestamp_seconds{%s} %s\n", sourceLabels(src.Name, src.Type), metricSeconds(*src.LastAttemptAt))
		}
	}

	writeHeader("t3_usage_hub_source_last_success_timestamp_seconds", "Unix time of the last successful refresh for a source.", "gauge")
	for _, src := range status.Sources {
		if src.LastSuccessAt != nil && !src.LastSuccessAt.IsZero() {
			fmt.Fprintf(&b, "t3_usage_hub_source_last_success_timestamp_seconds{%s} %s\n", sourceLabels(src.Name, src.Type), metricSeconds(*src.LastSuccessAt))
		}
	}

	writeHeader("t3_usage_hub_window_used_percent", "Used percentage of each quota window currently served.", "gauge")
	for _, src := range status.Sources {
		for _, acct := range src.Accounts {
			for _, win := range acct.Windows {
				fmt.Fprintf(&b, "t3_usage_hub_window_used_percent{source=\"%s\",account=\"%s\",window=\"%s\",kind=\"%s\"} %s\n",
					promLabelValue(src.Name), promLabelValue(acct.ID), promLabelValue(win.ID), promLabelValue(win.Kind), metricFloat(win.UsedPercent))
			}
		}
	}

	writeHeader("t3_usage_hub_window_resets_at_timestamp_seconds", "Unix time when each quota window resets, when reported.", "gauge")
	for _, src := range status.Sources {
		for _, acct := range src.Accounts {
			for _, win := range acct.Windows {
				if win.ResetsAt == "" {
					continue
				}
				t, err := time.Parse(time.RFC3339Nano, win.ResetsAt)
				if err != nil {
					continue
				}
				fmt.Fprintf(&b, "t3_usage_hub_window_resets_at_timestamp_seconds{source=\"%s\",account=\"%s\",window=\"%s\"} %s\n",
					promLabelValue(src.Name), promLabelValue(acct.ID), promLabelValue(win.ID), metricSeconds(t))
			}
		}
	}

	return b.String()
}
