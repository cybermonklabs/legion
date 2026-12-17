package delivery

import (
	"net/http"
	"sync"
	"testing"
)

// The rules read answers the merge_queue rule's max_entries_to_build and max_entries_to_merge: each
// rule's own where one ruleset holds the rule, the smallest of each where several do, 0 for a
// setting no rule holds and for one a rule answers without it, and the cached settings where
// GitHub answers 304. A read that takes either setting from another rule's field, keeps the
// largest of two rules, or forgets the settings on a 304 fails a case.
func TestWindowRulesReadTheMergeQueueSettings(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	r := NewWindowReconcile(nil, fake.newTestClient(), nil, []string{"acme/widgets"}, nil)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	const checks = `{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci-ok"}]}}`
	queue := func(parameters string) string {
		return `{"type":"merge_queue","parameters":{"check_response_timeout_minutes":180,"grouping_strategy":"ALLGREEN",` + parameters + `,"merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0}}`
	}
	var mu sync.Mutex
	var answer struct {
		etag, body string
		status     int
	}
	fake.handle("GET /repos/acme/widgets/rules/branches/{branch}", func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if answer.etag != "" {
			w.Header().Set("ETag", answer.etag)
		}
		if answer.status == http.StatusNotModified && req.Header.Get("If-None-Match") != answer.etag {
			t.Errorf("a 304 answered a read that sent validator %q, want %q", req.Header.Get("If-None-Match"), answer.etag)
		}
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	})
	for _, row := range []struct {
		name, etag, body string
		status           int
		build, merge     int
	}{
		{"one rule", `"one"`, `[` + checks + `,` + queue(`"max_entries_to_build":5,"max_entries_to_merge":10`) + `]`, http.StatusOK, 5, 10},
		{"a 304 keeps the cached settings", `"one"`, ``, http.StatusNotModified, 5, 10},
		{"two rules, the smallest of each", `"two"`, `[` + queue(`"max_entries_to_build":50,"max_entries_to_merge":10`) + `,` + checks + `,` + queue(`"max_entries_to_build":5,"max_entries_to_merge":50`) + `]`, http.StatusOK, 5, 10},
		{"no merge_queue rule", `"none"`, `[` + checks + `]`, http.StatusOK, 0, 0},
		{"a rule without max_entries_to_build", `"no-build"`, `[` + queue(`"max_entries_to_merge":10`) + `]`, http.StatusOK, 0, 10},
		{"one of two rules without max_entries_to_merge", `"no-merge"`, `[` + queue(`"max_entries_to_build":5,"max_entries_to_merge":10`) + `,` + queue(`"max_entries_to_build":50`) + `]`, http.StatusOK, 5, 0},
		{"a setting of 0", `"zero"`, `[` + queue(`"max_entries_to_build":0,"max_entries_to_merge":10`) + `]`, http.StatusOK, 0, 10},
	} {
		mu.Lock()
		answer.etag, answer.body, answer.status = row.etag, row.body, row.status
		mu.Unlock()
		got, err := r.readRules(t.Context(), repo, "main")
		if err != nil || got.maxEntriesToBuild != row.build || got.maxEntriesToMerge != row.merge {
			t.Fatalf("%s: settings %d to build and %d to merge (%v); want %d and %d", row.name, got.maxEntriesToBuild, got.maxEntriesToMerge, err, row.build, row.merge)
		}
	}
}
