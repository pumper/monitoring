// Package api is the small authenticated read-only JSON API plus test-run
// registration.
package api

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"
)

// HomerLink builds a HOMER search deep link for SIP Call-IDs (format from
// homer-ui source, see docs/VERIFICATION.md V7). Returns "" when the call is
// older than the HOMER retention ("SIP not retained").
func HomerLink(base string, callIDs []string, start, end time.Time, retention time.Duration, now time.Time) string {
	if base == "" || len(callIDs) == 0 {
		return ""
	}
	if end.IsZero() {
		end = start
	}
	if end.Before(now.Add(-retention)) {
		return ""
	}
	q := map[string]any{
		"timestamp": map[string]int64{"from": start.Add(-5 * time.Minute).UnixMilli(), "to": end.Add(5 * time.Minute).UnixMilli()},
		"param": map[string]any{
			"search":      map[string]any{"1_call": map[string]any{"callid": callIDs}},
			"location":    map[string]any{},
			"transaction": map[string]any{},
			"id":          map[string]any{},
			"timezone":    map[string]any{},
		},
	}
	b, _ := json.Marshal(q)
	return strings.TrimRight(base, "/") + "/search/result?" + url.QueryEscape(string(b)) + "="
}
