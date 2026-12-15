package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

func TestMergeBaseReadsTheComparisonAndRefusesUnreadableAnswers(t *testing.T) {
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "base", status: http.StatusOK, body: `{"merge_base_commit":{"sha":"` + base + `"}}`, want: base},
		{name: "missing base", status: http.StatusOK, body: `{}`},
		{name: "malformed base", status: http.StatusOK, body: `{"merge_base_commit":{"sha":"not-a-commit"}}`},
		{name: "invalid JSON", status: http.StatusOK, body: `{`},
		{name: "unavailable", status: http.StatusServiceUnavailable, body: `{"message":"unavailable"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/compare/main..."+head || r.URL.RawQuery != "per_page=1&page=2" || r.Header.Get("Authorization") != "Bearer ghs_installation" {
					t.Errorf("unexpected comparison request: %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			got, err := client.MergeBase(context.Background(), "ghs_installation", "acme", "widgets", head)
			if tc.want != "" {
				if err != nil || got != tc.want {
					t.Fatalf("merge base=%q err=%v, want %q", got, err, tc.want)
				}
			} else if err == nil || got != "" {
				t.Fatalf("unreadable comparison accepted: base=%q err=%v", got, err)
			}
		})
	}
	if _, err := (*Client)(nil).MergeBase(context.Background(), "", "acme", "widgets", head); err != ErrNoAppKey {
		t.Fatalf("nil client: %v", err)
	}
}
