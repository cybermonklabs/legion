package delivery

import (
	"net/http"
	"reflect"
	"sync"
	"testing"
)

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
		if err != nil || !got.Checks.Read || !reflect.DeepEqual(got.Checks.CheckApps, row.apps) || got.Checks.MergeQueue != row.mergeQueue {
			t.Fatalf("%s: Apps %v and merge_queue %t (%v); want %v and %t", row.name, got.Checks.CheckApps, got.Checks.MergeQueue, err, row.apps, row.mergeQueue)
		}
	}
}

// TestBranchRulesReaderVersionsTheRulesNotTheValidator holds the reader's Version to the rules
// GitHub answers: a 304 keeps it; another token's read of the same rules, which GitHub answers
// with another ETag, keeps it; changed rules change it; and a failed read answers its error, not
// the last rules, while the next read still revalidates them.
func TestBranchRulesReaderVersionsTheRulesNotTheValidator(t *testing.T) {
	t.Parallel()
	const ci = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci-ok","integration_id":15368}]}}]`
	const merge = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci-ok","integration_id":15368},{"context":"merge-bot","integration_id":5341240}]}}]`
	type answer struct {
		sent, etag, body string
		status           int
	}
	var mu sync.Mutex
	var answers []answer
	serve := func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if len(answers) == 0 {
			t.Errorf("unexpected rules read: %s", req.URL)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		a := answers[0]
		answers = answers[1:]
		if sent := req.Header.Get("If-None-Match"); sent != a.sent {
			t.Errorf("the read sent validator %q, want %q", sent, a.sent)
		}
		if a.etag != "" {
			w.Header().Set("ETag", a.etag)
		}
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/rules/branches/{branch}", serve)
	reader := NewBranchRulesReader(fake.newTestClient(), nil)
	read := func(name string, wantErr bool, next answer) (version string) {
		t.Helper()
		mu.Lock()
		answers = []answer{next}
		mu.Unlock()
		got, err := reader.ReadBranchRules(t.Context(), "acme/widgets", "main")
		mu.Lock()
		left := len(answers)
		mu.Unlock()
		switch {
		case left != 0:
			t.Fatalf("%s: the read did not reach GitHub", name)
		case wantErr && (err == nil || got.Checks.Read || got.Checks.Version != "" || len(got.Required) != 0):
			t.Fatalf("%s: a failed read answered %+v, %v; want its error and no rules", name, got, err)
		case wantErr:
			return ""
		case err != nil || !got.Checks.Read || got.Checks.Version == "" || got.Ref != "main":
			t.Fatalf("%s: %+v, %v; want read rules of main with a version", name, got, err)
		}
		return got.Checks.Version
	}
	first := read("the first read", false, answer{etag: `"a"`, body: ci, status: http.StatusOK})
	if got := read("a 304", false, answer{sent: `"a"`, status: http.StatusNotModified}); got != first {
		t.Fatalf("a 304 changed the version from %q to %q", first, got)
	}
	if got := read("the same rules under a new validator", false, answer{sent: `"a"`, etag: `"b"`, body: ci, status: http.StatusOK}); got != first {
		t.Fatalf("the same rules under another ETag changed the version from %q to %q", first, got)
	}
	read("a failed read", true, answer{sent: `"b"`, body: `{"message":"temporarily unavailable"}`, status: http.StatusServiceUnavailable})
	if got := read("a 304 after a failed read", false, answer{sent: `"b"`, status: http.StatusNotModified}); got != first {
		t.Fatalf("a 304 after a failed read changed the version from %q to %q", first, got)
	}
	changed := read("changed rules", false, answer{sent: `"b"`, etag: `"c"`, body: merge, status: http.StatusOK})
	if changed == first {
		t.Fatalf("changed rules kept the version %q", first)
	}
	other := newFakeGitHub(t)
	other.installID = fake.installID + 1
	other.handle("GET /repos/acme/widgets/rules/branches/{branch}", serve)
	reader.github = other.newTestClient()
	if got := read("another token's read of the same rules", false, answer{etag: `"other-token"`, body: merge, status: http.StatusOK}); got != changed {
		t.Fatalf("another token's read of the same rules gave version %q, want %q", got, changed)
	}
}

// A repository's ruleset delivery wakes the repository its payload names, where its subject is that
// repository's: acme/a.b and acme/a_b share one subject, since a subject's segment sanitizes the
// dot, so the subject alone cannot tell which of the two changed. An organization's delivery wakes
// each repository of the organization.
//
// Fails where the wake takes the first repository whose subject matches, so a.b's delivery wakes
// nothing or a_b, or where a payload's repository wakes under another repository's subject.
func TestARulesetWakeWakesTheRepositoryThePayloadNames(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/a.b", "acme/a_b", "other/c"}
	for _, row := range []struct {
		topic string
		repo  string
		want  []string
	}{
		{"notifications.github.acme.a_b.readiness", "acme/a.b", []string{"acme/a.b"}},
		{"notifications.github.acme.a_b.readiness", "acme/a_b", []string{"acme/a_b"}},
		{"notifications.github.other.c.readiness", "acme/a.b", nil},
		{"notifications.github.acme.~organization.readiness", "", []string{"acme/a.b", "acme/a_b"}},
	} {
		payload := map[string]string{"kind": "ruleset", "repo": row.repo}
		if row.repo == "" {
			payload = map[string]string{"kind": "ruleset", "org": "acme"}
		}
		if got := windowRulesetSource(repos, row.topic, payload).wakes; !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s naming %q woke %v, want %v", row.topic, row.repo, got, row.want)
		}
	}
}
