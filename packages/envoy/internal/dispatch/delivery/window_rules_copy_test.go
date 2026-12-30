package delivery

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

// windowRuleReads counts the reads of the rules the fake GitHub takes: each list of the rulesets
// (one read at a server start) and each read of the rules of a branch (the read this change
// removed) in reads, and each read of one ruleset (the start's read of each listed ruleset, or the
// intake's read for a delivery without the ruleset) in rulesets.
func windowRuleReads(fake *windowTestGitHub) (reads, rulesets *atomic.Int32) {
	reads, rulesets = new(atomic.Int32), new(atomic.Int32)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.recordRequest = func(req *http.Request) {
		switch path := req.URL.Path; {
		case strings.Contains(path, "/rules/branches/") || strings.HasSuffix(path, "/rulesets"):
			reads.Add(1)
		case strings.Contains(path, "/rulesets/"):
			rulesets.Add(1)
		}
	}
	return reads, rulesets
}

var windowRulesetDeliveries atomic.Int64

// windowRulesetEnvelope is a repository_ruleset delivery of body with a delivery id of its own, so
// the intake takes each one.
func windowRulesetEnvelope(t *testing.T, body map[string]any) *contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	id := "repository_ruleset-" + strconv.FormatInt(windowRulesetDeliveries.Add(1), 10)
	delivery, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "repository_ruleset", Delivery: id, Body: body, BodyProjection: string(raw)})
	if !ok {
		t.Fatal("the configured App did not emit a GitHub repository_ruleset observation")
	}
	return &delivery
}

func windowRulesetEvent(t *testing.T, action string, id int64, enforcement string, rules ...map[string]any) *contracts.Envelope {
	t.Helper()
	if rules == nil {
		rules = []map[string]any{}
	}
	return windowRulesetEventAt(t, action, id, enforcement, "2026-09-03T12:03:00Z", rules)
}

// windowRulesetEventAt is a repository_ruleset delivery of ruleset id at revision updatedAt. A nil
// rules leaves the rules out of the ruleset, as a delivery that carries the ruleset without them.
func windowRulesetEventAt(t *testing.T, action string, id int64, enforcement, updatedAt string, rules []map[string]any) *contracts.Envelope {
	t.Helper()
	ruleset := map[string]any{"id": id, "target": "branch", "enforcement": enforcement, "updated_at": updatedAt,
		"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}}}
	if rules != nil {
		ruleset["rules"] = rules
	}
	return windowRulesetEnvelope(t, map[string]any{
		"action": action, "repository": map[string]any{"full_name": "acme/widgets", "default_branch": "main"},
		"repository_ruleset": ruleset,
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
	reads, rulesetReads := windowRuleReads(fake)
	primeReadiness(t, r)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	atStart := rulesetReads.Load()
	if atStart == 0 {
		t.Fatal("the start's read listed the rulesets and read none of them")
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if n, m := reads.Load(), rulesetReads.Load(); n != 1 || m != atStart {
		t.Fatalf("one process listed the rulesets %d times and read %d single rulesets in two passes and two sweeps, want one list and the %d reads of the start",
			n, m, atStart)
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
// Fails where the event's ruleset waits for a read of GitHub, or for the next pass, to take effect,
// or where an edit delivered after the ruleset's deletion, at the same revision, brings it back.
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
	if _, err := in.route(ctx, nil, windowRulesetEvent(t, "edited", 71, "active", windowCheckRule("merge-bot", 99))); err != nil {
		t.Fatal(err)
	}
	if repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets"); err != nil || repository == nil ||
		!slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) {
		t.Fatalf("after an edit of ruleset 71 delivered after its deletion, at the same revision, the repository's rules = %+v, %v; want the rules without ruleset 71",
			repository, err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the ruleset events made %d requests of GitHub, want none", n)
	}
}

// A deleted ruleset stays deleted. GitHub gives its id to no other ruleset, so each edit of it that
// arrives after the deletion is older than the deletion, whatever revision the edit names. A read at
// a server start that no longer lists the ruleset keeps the deletion, so that an edit delivered
// after that read finds it too.
//
// Fails where an edit with a later revision than the deletion's brings the ruleset back, or where a
// start's read drops the deletion and a late edit then writes the ruleset again.
func TestADeletedRulesetStaysDeleted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	route := func(event *contracts.Envelope) {
		t.Helper()
		if _, err := in.route(ctx, nil, event); err != nil {
			t.Fatal(err)
		}
	}
	without71 := func(when string) {
		t.Helper()
		repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) {
			t.Fatalf("%s, the repository's rules = %+v, %v; want the rules without ruleset 71", when, repository, err)
		}
		var action string
		if err := r.pool.QueryRow(ctx, `select witness->>'action' from merge_window_readiness_policy_fences
			where repo = 'acme/widgets' and ruleset_id = 71`).Scan(&action); err != nil || action != "deleted" {
			t.Fatalf("%s, the copy holds ruleset 71 as %q, %v; want its deletion", when, action, err)
		}
	}
	route(windowRulesetEventAt(t, "created", 71, "active", "2026-09-03T12:03:00Z", []map[string]any{windowCheckRule("merge-bot", 99)}))
	route(windowRulesetEventAt(t, "deleted", 71, "active", "2026-09-03T12:03:00Z", []map[string]any{windowCheckRule("merge-bot", 99)}))
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:09:00Z", []map[string]any{windowCheckRule("merge-bot", 99)}))
	without71("after an edit with a later revision than the deletion")
	r.rulesMu.Lock()
	r.rulesRead = nil // a new server start: the next pass reads the rulesets once
	r.rulesMu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	without71("after a start's read that does not list ruleset 71")
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:02:00Z", []map[string]any{windowCheckRule("merge-bot", 99)}))
	without71("after an edit older than the deletion, delivered after the start's read")
}

// A ruleset that a read at a server start no longer lists stays out of the copy for each edit of it
// older than that list. GitHub deleted it, and its deletion's delivery has not come: the delivery of
// an edit made before the deletion can still arrive after the start. An edit made after the list,
// as where the ruleset applies to branches again, brings it back.
//
// Fails where the start's read drops the ruleset's row, so that a late, older edit writes the
// ruleset again.
func TestARulesetAStartNoLongerListsTakesNoOlderEdit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	route := func(event *contracts.Envelope) {
		t.Helper()
		if _, err := in.route(ctx, nil, event); err != nil {
			t.Fatal(err)
		}
	}
	requires := func(when string, want ...string) {
		t.Helper()
		repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, want) || !repository.Rules.Read {
			t.Fatalf("%s, the repository's rules = %+v, %v; want %v, read", when, repository, err, want)
		}
	}
	mergeBot := []map[string]any{windowCheckRule("merge-bot", 99)}
	route(windowRulesetEventAt(t, "created", 71, "active", "2026-09-03T12:03:00Z", mergeBot))
	requires("after ruleset 71 was created", "CodeQL", "ci-ok", "merge-bot")
	r.rulesMu.Lock()
	r.rulesRead = nil // a new server start, after GitHub deleted ruleset 71 and before the deletion's delivery
	r.rulesMu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	requires("after a start's read that does not list ruleset 71", "CodeQL", "ci-ok")
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:05:00Z", mergeBot))
	requires("after an edit made before the start's list, delivered after it", "CodeQL", "ci-ok")
	var listed time.Time
	if err := r.pool.QueryRow(ctx, `select (witness->>'updated_at')::timestamptz from merge_window_readiness_policy_fences
		where repo = 'acme/widgets' and ruleset_id = 71 and witness->>'action' = 'absent'`).Scan(&listed); err != nil {
		t.Fatalf("the copy holds no absence of ruleset 71: %v", err)
	}
	route(windowRulesetEventAt(t, "edited", 71, "active", listed.Add(time.Minute).UTC().Format(time.RFC3339), mergeBot))
	requires("after an edit made after the start's list", "CodeQL", "ci-ok", "merge-bot")
}

// A read at a server start that fails leaves the rules unread, also where an earlier start wrote
// the copy: GitHub sends no event for a change to a ruleset of the organization, so that copy can
// hold rules GitHub no longer applies. Until a read succeeds, the merge bot reads no rules (it starts
// no group and lands nothing), and the readiness of a pull request holds no rules.
//
// Fails where a start whose read failed takes the rules from the copy an earlier start wrote.
func TestAFailedReadAtAStartLeavesTheRulesUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	read := func(when string, want bool) {
		t.Helper()
		repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil || repository.Rules.Read != want {
			t.Fatalf("%s, the repository's rules = %+v, %v; want read %v", when, repository, err, want)
		}
		if rules := readGitHubReadinessTest(t, r)["rules"]; (rules != nil) != want {
			t.Fatalf("%s, the readiness of #7 holds rules %v; want rules %v", when, rules, want)
		}
	}
	read("after the first start", true)
	fake.mu.Lock()
	fake.refuseRulesets = true
	fake.mu.Unlock()
	r.rulesMu.Lock()
	r.rulesRead = nil // a new server start, whose read of the rulesets fails
	r.rulesMu.Unlock()
	_ = r.Pass(ctx)
	_ = r.sweepGitHubReadiness(ctx)
	read("after a start whose read failed", false)
	fake.mu.Lock()
	fake.refuseRulesets = false
	fake.mu.Unlock()
	primeReadiness(t, r)
	read("after the read succeeded", true)
}

// A delivery that carries a ruleset without its rules, at the revision the copy already holds with
// its rules, leaves the rules in the copy: it says nothing new of what the ruleset requires.
//
// Fails where such a delivery replaces the stored rules with none.
func TestARulesetWithoutItsRulesKeepsTheStoredRulesOfItsRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.app.handle("GET /repos/acme/widgets/rulesets/71", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	in := windowRulesIntake(t, r)
	for _, event := range []*contracts.Envelope{
		windowRulesetEventAt(t, "created", 71, "active", "2026-09-03T12:03:00Z", []map[string]any{windowCheckRule("merge-bot", 99)}),
		windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:03:00Z", nil),
	} {
		if _, err := in.route(ctx, nil, event); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok", "merge-bot"}) || !repository.Rules.Read {
		t.Fatalf("after the ruleset came again without its rules, at the same revision, the repository's rules = %+v, %v; want merge-bot of ruleset 71, read",
			repository, err)
	}
}

// A repository whose rulesets no read at a server start recorded has its rules unread: the
// readiness of its pull requests holds no rules and names why. A later sweep reads them again, and
// the first read that succeeds is the only one.
//
// Fails where a sweep without a copy takes rules from anywhere else.
func TestWindowRulesWithNoCopyAreNotRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.refuseRulesets = true
	reads, _ := windowRuleReads(fake)
	logs := &logtest.Buffer{}
	r.logger = slog.New(slog.NewTextHandler(logs, nil))
	_ = r.sweepGitHubReadiness(ctx)
	if rules := readGitHubReadinessTest(t, r)["rules"]; rules != nil || reads.Load() != 1 {
		t.Fatalf("with the rulesets refused the readiness holds rules %v after %d lists; want none after one", rules, reads.Load())
	}
	if logged := logs.String(); !strings.Contains(logged, errWindowRulesNotRead.Error()) {
		t.Fatalf("the unread rules name no reason: %s", logged)
	}
	fake.mu.Lock()
	fake.refuseRulesets = false
	fake.mu.Unlock()
	primeReadiness(t, r)
	_ = r.sweepGitHubReadiness(ctx)
	if rules := readGitHubReadinessTest(t, r)["rules"]; rules == nil || reads.Load() != 2 {
		t.Fatalf("after the start's read the readiness holds rules %v after %d lists; want rules after two", rules, reads.Load())
	}
}

// A ruleset event whose body GitHub's delivery left out names the ruleset alone: the intake reads
// that ruleset once and records it. Where that read fails, the copy cannot say what the rules
// require: the rules are unread, so the bot starts no group. The next pass reads the rulesets again,
// as at a server start, and once the copy answers, the passes after it read nothing.
//
// Fails where an event without a ruleset leaves the earlier rules in effect, reads more than the
// one ruleset, or leaves the rules unread until a restart.
func TestWindowRulesetEventWithoutItsBodyReadsTheRulesetOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var refuse atomic.Bool
	var rulesetReads atomic.Int32
	var revision atomic.Value
	revision.Store("2026-09-03T12:04:00Z")
	fake.app.handle("GET /repos/acme/widgets/rulesets/71", func(w http.ResponseWriter, _ *http.Request) {
		rulesetReads.Add(1)
		if refuse.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			mustEncode(t, w, map[string]any{"message": "Server Error"})
			return
		}
		mustEncode(t, w, map[string]any{"id": 71, "target": "branch", "enforcement": "active", "updated_at": revision.Load(),
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}}},
			"rules":      []any{windowCheckRule("lint", 7)}})
	})
	reads, _ := windowRuleReads(fake)
	omitted := func(revision string) *contracts.Envelope {
		full := windowRulesetEnvelope(t, map[string]any{
			"action": "edited", "repository": map[string]any{"full_name": "acme/widgets", "default_branch": "main"},
			"repository_ruleset": map[string]any{"id": 71, "target": "branch", "enforcement": "active", "updated_at": revision,
				"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}},
				"rules":      []any{windowCheckRule("lint", 7)}},
		})
		var body map[string]any
		if err := json.Unmarshal([]byte(full.GithubBody), &body); err != nil {
			t.Fatal(err)
		}
		id := "omitted-" + strconv.FormatInt(windowRulesetDeliveries.Add(1), 10)
		e := contracts.GithubBodyMarker(*full, contracts.GithubEnvelopeInput{Event: "repository_ruleset", Delivery: id, Body: body},
			len(full.GithubBody), "body exceeds the hub limit")
		return &e
	}
	in := windowRulesIntake(t, r)
	if _, err := in.route(ctx, nil, omitted("2026-09-03T12:03:00Z")); err != nil {
		t.Fatal(err)
	}
	repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || !slices.Contains(repository.RequiredChecks, "lint") || rulesetReads.Load() != 1 || reads.Load() != 0 {
		t.Fatalf("after the event the repository's rules = %+v, %v after %d reads of ruleset 71 and %d lists; want lint after one and none",
			repository, err, rulesetReads.Load(), reads.Load())
	}
	refuse.Store(true)
	if _, err := in.route(ctx, nil, omitted("2026-09-03T12:05:00Z")); err != nil {
		t.Fatal(err)
	}
	repository, err = ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || repository.Rules.Read {
		t.Fatalf("after an event whose ruleset could not be read the rules = %+v, %v; want them unread", repository, err)
	}
	fake.mu.Lock()
	fake.readinessBranchRules = []any{
		map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}},
		map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}},
		map[string]any{"ruleset_id": 71, "type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "lint", "integration_id": 7}}}},
	}
	fake.mu.Unlock()
	refuse.Store(false)
	revision.Store("2026-09-03T12:05:00Z")
	for pass := range 2 {
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("pass %d after the refused read: %v", pass+1, err)
		}
		repository, err = ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil || !repository.Rules.Read || !slices.Contains(repository.RequiredChecks, "lint") || reads.Load() != 1 {
			t.Fatalf("after pass %d the repository's rules = %+v, %v after %d lists; want lint, read, after one list",
				pass+1, repository, err, reads.Load())
		}
	}
	refuse.Store(true)
	partial := windowRulesetEnvelope(t, map[string]any{
		"action": "edited", "repository": map[string]any{"full_name": "acme/widgets", "default_branch": "main"},
		"repository_ruleset": map[string]any{"id": 71, "target": "branch", "enforcement": "active", "updated_at": "2026-09-03T12:06:00Z",
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}}},
	})
	if _, err := in.route(ctx, nil, partial); err != nil {
		t.Fatal(err)
	}
	repository, err = ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || repository.Rules.Read {
		t.Fatalf("after an event that gave active ruleset 71 without its rules, whose read failed, the rules = %+v, %v; want them unread", repository, err)
	}
	refuse.Store(false)
	revision.Store("2026-09-03T12:06:00Z")
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the pass after the event without the rules: %v", err)
	}
	repository, err = ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || !repository.Rules.Read || !slices.Contains(repository.RequiredChecks, "lint") || reads.Load() != 2 {
		t.Fatalf("after the pass the repository's rules = %+v, %v after %d lists; want lint, read, after two lists", repository, err, reads.Load())
	}
}
