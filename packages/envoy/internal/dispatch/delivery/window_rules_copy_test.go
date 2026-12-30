package delivery

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

// windowRuleReads counts the reads of rules the fake GitHub of r takes: the rules of a branch and a
// ruleset.
func windowRuleReads(fake *windowTestGitHub) *atomic.Int32 {
	var reads atomic.Int32
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.recordRequest = func(req *http.Request) {
		if strings.Contains(req.URL.Path, "/rules/") || strings.Contains(req.URL.Path, "/rulesets") {
			reads.Add(1)
		}
	}
	return &reads
}

func windowRulesetEvent(t *testing.T, action string, id int64, enforcement string, rules ...map[string]any) *contracts.Envelope {
	t.Helper()
	if rules == nil {
		rules = []map[string]any{}
	}
	return readinessDelivery(t, "repository_ruleset", map[string]any{
		"action": action, "repository": map[string]any{"full_name": "acme/widgets", "default_branch": "main"},
		"repository_ruleset": map[string]any{"id": id, "target": "branch", "enforcement": enforcement, "updated_at": "2026-09-03T12:03:00Z",
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}},
			"rules":      rules},
	})
}

func windowCheckRule(context string, app int64) map[string]any {
	check := map[string]any{"context": context}
	if app != 0 {
		check["integration_id"] = app
	}
	return map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{check}}}
}

func windowRulesIntake(t *testing.T, r *WindowReconcile) *Intake {
	return &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
}

// start_reads_once: the rules of the default branch are read once when the reconcile of a process
// first reads the repository. Its later passes, and the readiness sweep, read the stored copy. A
// reconcile of another process, a server start, reads them once more.
//
// Fails where a pass reads the rules again, as the read that repeated each period did.
func TestWindowRulesAreReadOnceAtEachStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	reads := windowRuleReads(fake)
	primeReadiness(t, r)
	for range 2 {
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if err := r.sweepGitHubReadiness(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("one process read the rules %d times in three passes and sweeps, want once", n)
	}
	repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) || !repository.Rules.Read {
		t.Fatalf("the repository's rules = %+v, %v; want CodeQL and ci-ok, read", repository, err)
	}
	if rules := readGitHubReadinessTest(t, r)["rules"]; rules == nil {
		t.Fatal("the readiness of #7 holds no rules from the copy")
	}
	started := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil)
	started.clock = r.clock
	for range 2 {
		if err := started.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := reads.Load(); n != 2 {
		t.Fatalf("the rules were read %d times after a second server start, want twice", n)
	}
}

// ruleset_change_decided_at_once: a repository_ruleset event changes the rules the window and the
// merge bot read at once, with no read of GitHub: the required checks with their Apps, the review
// rule and the merge methods. A ruleset that is deleted or disabled requires nothing more.
//
// Fails where the event's ruleset waits for a read of GitHub, or for the next pass, to take effect.
func TestWindowRulesetEventIsInEffectWithNoRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	fake.mu.Lock()
	fake.recordRequest = func(*http.Request) { requests.Add(1) }
	fake.mu.Unlock()
	in := windowRulesIntake(t, r)
	if _, err := in.route(ctx, nil, windowRulesetEvent(t, "created", 71, "active", windowCheckRule("merge-bot", 99),
		map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1,
			"allowed_merge_methods": []string{"squash"}}})); err != nil {
		t.Fatal(err)
	}
	repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil {
		t.Fatalf("read the repository: %+v, %v", repository, err)
	}
	if !slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok", "merge-bot"}) ||
		!slices.Equal(repository.Rules.CheckApps["merge-bot"], []int64{99}) || repository.Reviews.Approvals != 1 ||
		!slices.Equal(repository.Rules.MergeMethods, []string{"squash"}) || !repository.Rules.Read {
		t.Fatalf("after the event the repository's rules = %+v, want merge-bot of App 99, one approval and squash added", repository)
	}
	for _, tc := range []struct {
		name  string
		event *contracts.Envelope
	}{
		{"disabled", windowRulesetEvent(t, "edited", 71, "disabled", windowCheckRule("merge-bot", 99))},
		{"deleted", windowRulesetEvent(t, "deleted", 71, "active", windowCheckRule("merge-bot", 99))},
	} {
		if _, err := in.route(ctx, nil, windowRulesetEvent(t, "edited", 71, "active", windowCheckRule("merge-bot", 99))); err != nil {
			t.Fatal(err)
		}
		if _, err := in.route(ctx, nil, tc.event); err != nil {
			t.Fatal(err)
		}
		repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) || repository.Rules.MergeMethods != nil {
			t.Fatalf("%s: the repository's rules = %+v, %v; want the rules without ruleset 71", tc.name, repository, err)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the ruleset events made %d requests of GitHub, want none", n)
	}
}

// A repository whose copy no read recorded has its rules unread: the readiness of its pull
// requests holds no rules and names why, and nothing reads GitHub's rules for them.
//
// Fails where the readiness sweep reads the rules from GitHub itself.
func TestWindowRulesWithNoCopyAreNotRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	reads := windowRuleReads(fake)
	logs := &logtest.Buffer{}
	r.logger = slog.New(slog.NewTextHandler(logs, nil))
	_ = r.sweepGitHubReadiness(ctx)
	if rules := readGitHubReadinessTest(t, r)["rules"]; rules != nil || reads.Load() != 0 {
		t.Fatalf("with no copy the readiness holds rules %v after %d reads of GitHub's rules; want none and none", rules, reads.Load())
	}
	if logged := logs.String(); !strings.Contains(logged, errWindowRulesNotRead.Error()) {
		t.Fatalf("the unread rules name no reason: %s", logged)
	}
	primeReadiness(t, r)
	if rules := readGitHubReadinessTest(t, r)["rules"]; rules == nil || reads.Load() != 1 {
		t.Fatalf("after the start's read the readiness holds rules %v after %d reads; want rules after one", rules, reads.Load())
	}
}

// A ruleset event whose body GitHub's delivery left out names the ruleset alone: the intake reads
// that ruleset once and records it. Where that read fails, the copy cannot say what the rules
// require: the rules are unread, so the bot starts no group, until a later event or start reads
// them.
//
// Fails where an event without a ruleset leaves the earlier rules in effect, or reads more than the
// one ruleset.
func TestWindowRulesetEventWithoutItsBodyReadsTheRulesetOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var refuse atomic.Bool
	fake.app.handle("GET /repos/acme/widgets/rulesets/71", func(w http.ResponseWriter, _ *http.Request) {
		if refuse.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			mustEncode(t, w, map[string]any{"message": "Server Error"})
			return
		}
		mustEncode(t, w, map[string]any{"id": 71, "target": "branch", "enforcement": "active", "updated_at": "2026-09-03T12:04:00Z",
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}}},
			"rules":      []any{windowCheckRule("lint", 7)}})
	})
	reads := windowRuleReads(fake)
	omitted := func() *contracts.Envelope {
		full := windowRulesetEvent(t, "edited", 71, "active", windowCheckRule("lint", 7))
		var body map[string]any
		if err := json.Unmarshal([]byte(full.GithubBody), &body); err != nil {
			t.Fatal(err)
		}
		e := contracts.GithubBodyMarker(*full, contracts.GithubEnvelopeInput{Event: "repository_ruleset", Delivery: "repository_ruleset", Body: body},
			len(full.GithubBody), "body exceeds the hub limit")
		return &e
	}
	in := windowRulesIntake(t, r)
	if _, err := in.route(ctx, nil, omitted()); err != nil {
		t.Fatal(err)
	}
	repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || !slices.Contains(repository.RequiredChecks, "lint") || reads.Load() != 1 {
		t.Fatalf("after the event the repository's rules = %+v, %v after %d reads; want lint after one", repository, err, reads.Load())
	}
	refuse.Store(true)
	if _, err := in.route(ctx, nil, omitted()); err != nil {
		t.Fatal(err)
	}
	repository, err = ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || repository.Rules.Read {
		t.Fatalf("after an event whose ruleset could not be read the rules = %+v, %v; want them unread", repository, err)
	}
}
