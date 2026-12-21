package delivery

import (
	"net/http"
	"reflect"
	"sync"
	"testing"
)

// The rules read answers, by required status check, the integration_id of each App a rule takes it
// from alone, and whether a merge_queue rule applies: a check no rule pins has no entry, a check
// two rulesets pin to two Apps has both, ascending, a merge_queue rule counts whatever settings it
// answers, and a 304 keeps the cached read. A read that keeps only the names, keeps one App of
// two, takes the queue's presence from its settings, or forgets either on a 304 fails a case.
func TestWindowRulesReadTheCheckAppsAndTheMergeQueue(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	r := NewWindowReconcile(nil, fake.newTestClient(), nil, []string{"acme/widgets"}, nil)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	checks := func(contexts string) string {
		return `{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[` + contexts + `]}}`
	}
	const queue = `{"type":"merge_queue","parameters":{"check_response_timeout_minutes":180,"grouping_strategy":"ALLGREEN","max_entries_to_build":2,"max_entries_to_merge":10,"merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0}}`
	var mu sync.Mutex
	var answer struct {
		etag, body string
		status     int
	}
	fake.handle("GET /repos/acme/widgets/rules/branches/{branch}", func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("ETag", answer.etag)
		if answer.status == http.StatusNotModified && req.Header.Get("If-None-Match") != answer.etag {
			t.Errorf("a 304 answered a read that sent validator %q, want %q", req.Header.Get("If-None-Match"), answer.etag)
		}
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	})
	for _, row := range []struct {
		name, etag, body string
		status           int
		apps             map[string][]int64
		mergeQueue       bool
	}{
		{"the cutover's rules", `"cutover"`, `[` + checks(`{"context":"ci-ok","integration_id":15368},{"context":"pr-title","integration_id":15368},{"context":"merge-bot","integration_id":5341240}`) + `]`,
			http.StatusOK, map[string][]int64{"ci-ok": {15368}, "pr-title": {15368}, "merge-bot": {5341240}}, false},
		{"a 304 keeps the cached read", `"cutover"`, ``, http.StatusNotModified, map[string][]int64{"ci-ok": {15368}, "pr-title": {15368}, "merge-bot": {5341240}}, false},
		{"today's rules: a merge_queue rule, merge-bot by name alone", `"today"`, `[` + checks(`{"context":"ci-ok","integration_id":15368},{"context":"merge-bot"}`) + `,` + queue + `]`,
			http.StatusOK, map[string][]int64{"ci-ok": {15368}}, true},
		{"two rulesets pin one check to two Apps", `"two"`, `[` + checks(`{"context":"merge-bot","integration_id":5341240}`) + `,` + checks(`{"context":"merge-bot","integration_id":15368},{"context":"merge-bot","integration_id":5341240}`) + `]`,
			http.StatusOK, map[string][]int64{"merge-bot": {15368, 5341240}}, false},
		{"a merge_queue rule that answers no setting", `"bare"`, `[{"type":"merge_queue","parameters":{}}]`, http.StatusOK, map[string][]int64{}, true},
	} {
		mu.Lock()
		answer.etag, answer.body, answer.status = row.etag, row.body, row.status
		mu.Unlock()
		got, err := r.readRules(t.Context(), repo, "main")
		if err != nil || !reflect.DeepEqual(got.checkApps, row.apps) || got.mergeQueue != row.mergeQueue {
			t.Fatalf("%s: Apps %v and merge_queue %t (%v); want %v and %t", row.name, got.checkApps, got.mergeQueue, err, row.apps, row.mergeQueue)
		}
	}
}
