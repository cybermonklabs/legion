package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// windowRulesIntake is the intake of the tests of the copy. The read at a server start of r's first
// pass began at the database's clock, after each revision of these tests, which are on 2026-09-03; so
// that their events are later than that read, the copy's boundary goes back to a read that began,
// and whose list came back, at 12:00:00 that day, the revision of the fake's ruleset 1.
func windowRulesIntake(t *testing.T, r *WindowReconcile) *Intake {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update merge_window_readiness_policy_fences
		set witness = witness || '{"updated_at": "2026-09-03T12:00:00Z", "listed_until": "2026-09-03T12:00:00Z"}'
		where repo = 'acme/widgets' and ruleset_id = $1`, windowRulesReadID); err != nil {
		t.Fatal(err)
	}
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
	// Each later edit has a later revision, as GitHub gives it: two edits with other rules at one
	// revision cannot be ordered (TestTwoEditsAtOneRevisionLeaveTheRulesUnread).
	merge := []map[string]any{windowCheckRule("merge-bot", 99)}
	for _, tc := range []struct {
		name, edited string
		event        *contracts.Envelope
	}{
		{"disabled", "2026-09-03T12:04:00Z", windowRulesetEventAt(t, "edited", 71, "disabled", "2026-09-03T12:05:00Z", merge)},
		{"deleted", "2026-09-03T12:06:00Z", windowRulesetEventAt(t, "deleted", 71, "active", "2026-09-03T12:07:00Z", merge)},
	} {
		if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", tc.edited, merge)); err != nil {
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
	if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:07:00Z", merge)); err != nil {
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

// A ruleset that the latest read at a server start did not list stays out of the copy for each event
// of it older than that read: by then GitHub had deleted it, or it applied to no branch, and the
// delivery of its deletion may not have come. This holds for a ruleset the copy held before the read,
// for one it never held, and after a later read too. An edit made after the read's list brings it in.
// An edit in the read's seconds, which whole-second revisions cannot order against the list, leaves
// the rules unread until the next pass reads the rulesets again, and so does a second such edit.
//
// Fails where an older delivery, after the read, writes a ruleset the read did not list, or where an
// edit in the read's seconds is taken as either older or newer than the list, also once an earlier
// edit in those seconds left the ruleset's id in the copy.
func TestARulesetAStartDidNotListTakesNoOlderEvent(t *testing.T) {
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
	start := func() {
		t.Helper()
		r.rulesMu.Lock()
		r.rulesRead = nil // a new server start
		r.rulesMu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mergeBot := []map[string]any{windowCheckRule("merge-bot", 99)}
	route(windowRulesetEventAt(t, "created", 71, "active", "2026-09-03T12:03:00Z", mergeBot))
	requires("after ruleset 71 was created", "CodeQL", "ci-ok", "merge-bot")
	start() // GitHub deleted ruleset 71, and the deletion's delivery has not come
	requires("after a start's read that does not list ruleset 71", "CodeQL", "ci-ok")
	// Each read begins at the database's clock, after each revision here; this stands for a read that
	// began at 12:10 and whose list came back at 12:11.
	readAt := func() {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `update merge_window_readiness_policy_fences
			set witness = witness || '{"updated_at": "2026-09-03T12:10:00Z", "listed_until": "2026-09-03T12:11:00Z"}'
			where repo = 'acme/widgets' and ruleset_id = 0`); err != nil {
			t.Fatal(err)
		}
	}
	readAt()
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:05:00Z", mergeBot))
	requires("after an edit of ruleset 71 made before the read, delivered after it", "CodeQL", "ci-ok")
	route(windowRulesetEventAt(t, "created", 72, "active", "2026-09-03T12:04:00Z", mergeBot))
	requires("after the creation of ruleset 72, which the copy never held, made before the read and delivered after it", "CodeQL", "ci-ok")
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:10:30Z", mergeBot))
	if repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets"); err != nil || repository == nil || repository.Rules.Read {
		t.Fatalf("after an edit of ruleset 71 in the read's seconds, the repository's rules = %+v, %v; want not read", repository, err)
	}
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:10:45Z", mergeBot))
	if repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets"); err != nil || repository == nil || repository.Rules.Read {
		t.Fatalf("after a second edit of ruleset 71 in the read's seconds, the repository's rules = %+v, %v; want not read", repository, err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	requires("after the next pass read the rulesets again, which do not list ruleset 71", "CodeQL", "ci-ok")
	readAt()
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:20:00Z", mergeBot))
	requires("after an edit of ruleset 71 made after the read's list", "CodeQL", "ci-ok", "merge-bot")
	start() // GitHub still does not list ruleset 71
	requires("after a second start's read that does not list ruleset 71", "CodeQL", "ci-ok")
	route(windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:30:00Z", mergeBot))
	requires("after an edit of ruleset 71 made between the two reads, delivered after the second", "CodeQL", "ci-ok")
}

// pauseWindowRuleset holds the first read of ruleset id that the fake GitHub takes from now on, with
// the ruleset as the fake held it when the read came, until letGo. paused closes when that read
// comes.
func pauseWindowRuleset(t *testing.T, fake *windowTestGitHub, id int) (paused <-chan struct{}, letGo func()) {
	t.Helper()
	came, release := make(chan struct{}), make(chan struct{})
	letGo = sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var once sync.Once
	fake.app.handle(fmt.Sprintf("GET /repos/acme/widgets/rulesets/%d", id), func(w http.ResponseWriter, req *http.Request) {
		fake.mu.Lock()
		rulesets := fake.windowRulesets()
		fake.mu.Unlock()
		once.Do(func() {
			close(came)
			<-release
		})
		for _, s := range rulesets {
			if fmt.Sprint(s["id"]) == strconv.Itoa(id) {
				mustEncode(t, w, s)
				return
			}
		}
		http.NotFound(w, req)
	})
	return came, letGo
}

// An edit made while a read at a server start reads single rulesets, after its list, is taken when
// its delivery comes after that read: the list may not show it.
//
// Fails where the read's boundary is taken after its reads of single rulesets, so an edit made during
// them counts as older than the read.
func TestAnEditMadeDuringAStartsReadIsTaken(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	mergeBot := []map[string]any{windowCheckRule("merge-bot", 99)}
	if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "created", 71, "active", "2026-09-03T12:03:00Z", mergeBot)); err != nil {
		t.Fatal(err)
	}
	paused, letGo := pauseWindowRuleset(t, fake, 1)
	r.rulesMu.Lock()
	r.rulesRead = nil // a new server start, whose list leaves out ruleset 71
	r.rulesMu.Unlock()
	passed := make(chan error, 1)
	go func() { passed <- r.Pass(ctx) }()
	testwait.Receive(t, "the start's read of ruleset 1", paused)
	var edited time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&edited); err != nil {
		t.Fatal(err)
	}
	// GitHub's revision is the next whole second; the read goes on past it.
	revision := edited.Truncate(time.Second).Add(time.Second)
	if _, err := r.pool.Exec(ctx, `select pg_sleep(1.1)`); err != nil {
		t.Fatal(err)
	}
	letGo()
	if err := testwait.Receive(t, "the pass of the start", passed); err != nil {
		t.Fatal(err)
	}
	if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", revision.UTC().Format(time.RFC3339), mergeBot)); err != nil {
		t.Fatal(err)
	}
	repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok", "merge-bot"}) || !repository.Rules.Read {
		t.Fatalf("after an edit of ruleset 71 made while the start read ruleset 1, the repository's rules = %+v, %v; want merge-bot of ruleset 71, read",
			repository, err)
	}
}

// An edit made before a read at a server start, of a ruleset the read's list does not give, stays out
// of the copy when its delivery comes during the read, before the read writes the copy: GitHub's list
// came after the edit.
//
// Fails where the read keeps each row an event wrote since the read began, whatever its revision.
func TestAnOldEditDeliveredDuringAStartsReadStaysOut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	mergeBot := []map[string]any{windowCheckRule("merge-bot", 99)}
	if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "created", 71, "active", "2026-09-03T12:03:00Z", mergeBot)); err != nil {
		t.Fatal(err)
	}
	paused, letGo := pauseWindowRuleset(t, fake, 1)
	r.rulesMu.Lock()
	r.rulesRead = nil // a new server start, after GitHub deleted ruleset 71
	r.rulesMu.Unlock()
	passed := make(chan error, 1)
	go func() { passed <- r.Pass(ctx) }()
	testwait.Receive(t, "the start's read of ruleset 1", paused)
	if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:05:00Z", mergeBot)); err != nil {
		t.Fatal(err)
	}
	letGo()
	if err := testwait.Receive(t, "the pass of the start", passed); err != nil {
		t.Fatal(err)
	}
	repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
	if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) || !repository.Rules.Read {
		t.Fatalf("after an edit of ruleset 71 made before the start's read and delivered during it, the repository's rules = %+v, %v; want the rules without ruleset 71, read",
			repository, err)
	}
}

// requireWindowRules fails t unless the rules of acme/widgets are as want says: read, with exactly
// the required checks want, or, for read false, not read.
func requireWindowRules(t *testing.T, r *WindowReconcile, when string, read bool, want ...string) {
	t.Helper()
	repository, err := ReadWindowRepository(t.Context(), r.pool, "acme/widgets")
	if err != nil || repository == nil || repository.Rules.Read != read || read && !slices.Equal(repository.RequiredChecks, want) {
		t.Fatalf("%s, the repository's rules = %+v, %v; want read %t, %v", when, repository, err, read, want)
	}
}

// startPausedAt begins the pass of a new server start of r, whose read of the rulesets is held at
// its read of ruleset id, after its list, until letGo. passed answers the pass.
func startPausedAt(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, id int) (passed <-chan error, letGo func()) {
	t.Helper()
	paused, letGo := pauseWindowRuleset(t, fake, id)
	r.rulesMu.Lock()
	r.rulesRead = nil
	r.rulesMu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.Pass(t.Context()) }()
	testwait.Receive(t, fmt.Sprintf("the start's read of ruleset %d", id), paused)
	return done, letGo
}

// An edit delivered while a read at a server start is under way, at the revision that read gives for
// the ruleset but with other rules, cannot be ordered against the read's answer: GitHub's revisions
// have whole seconds. The rules stay unread until the next pass reads the rulesets again, also where
// another delivery at that revision comes first.
//
// Fails where the read's answer, from before the edit, replaces the edit, or where a later delivery
// at that revision fills the ruleset the copy could not order.
func TestAnEditAtTheRevisionAStartReadsLeavesTheRulesUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	ruleset71 := func(check string) []any {
		rule := windowCheckRule(check, 0)
		rule["ruleset_id"] = 71
		return append(windowDefaultRules(), rule)
	}
	fake.mu.Lock()
	fake.readinessBranchRules = ruleset71("merge-bot")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	requireWindowRules(t, r, "after the first start's read", true, "CodeQL", "ci-ok", "merge-bot")
	passed, letGo := startPausedAt(t, r, fake, 71)
	fake.mu.Lock()
	fake.readinessBranchRules = ruleset71("lint") // GitHub edits ruleset 71 in the second of its revision
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:00:00Z",
		[]map[string]any{windowCheckRule("lint", 0)})); err != nil {
		t.Fatal(err)
	}
	letGo()
	testwait.Receive(t, "the pass of the start", passed) // it can fail at its branch rules: the copy cannot say
	requireWindowRules(t, r, "after the start's read wrote its answer from before the edit", false)
	// GitHub's clock can run ahead of the database's, so a revision can be later than the list.
	if _, err := r.pool.Exec(ctx, `update merge_window_readiness_policy_fences
		set witness = witness || '{"updated_at": "2026-09-03T11:00:00Z", "listed_until": "2026-09-03T11:00:00Z"}'
		where repo = 'acme/widgets' and ruleset_id = $1`, windowRulesReadID); err != nil {
		t.Fatal(err)
	}
	if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:00:00Z",
		[]map[string]any{windowCheckRule("merge-bot", 0)})); err != nil { // the earlier edit, delivered late
		t.Fatal(err)
	}
	requireWindowRules(t, r, "after a delivery at that revision, before the next pass", false)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	requireWindowRules(t, r, "after the next pass read the rulesets again", true, "CodeQL", "ci-ok", "lint")
}

// Two deliveries of one ruleset at one revision, with different rules, cannot be ordered: GitHub's
// revisions have whole seconds, and its deliveries can come out of order. The rules stay unread until
// the next pass reads the rulesets again, which gives GitHub's rules; a third delivery at that
// revision does not settle it, since it too can be older than the others. A delivery that comes again
// with the same rules leaves the rules as they are.
//
// Fails where the delivery that came last is taken as the later edit, or where a third delivery
// fills the ruleset the copy could not order.
func TestTwoEditsAtOneRevisionLeaveTheRulesUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	// The read's list came back before 12:00, so the events at 12:00 are later than it.
	if _, err := r.pool.Exec(ctx, `update merge_window_readiness_policy_fences
		set witness = witness || '{"updated_at": "2026-09-03T11:00:00Z", "listed_until": "2026-09-03T11:00:00Z"}'
		where repo = 'acme/widgets' and ruleset_id = $1`, windowRulesReadID); err != nil {
		t.Fatal(err)
	}
	lint := windowCheckRule("lint", 0)
	lint["ruleset_id"] = 71
	fake.mu.Lock()
	fake.readinessBranchRules = append(windowDefaultRules(), lint)
	fake.mu.Unlock()
	route := func(check string, app int64) {
		t.Helper()
		if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:00:00Z",
			[]map[string]any{windowCheckRule(check, app)})); err != nil {
			t.Fatal(err)
		}
	}
	route("lint", 0)
	requireWindowRules(t, r, "after the edit GitHub made last", true, "CodeQL", "ci-ok", "lint")
	route("lint", 0)
	requireWindowRules(t, r, "after that edit came again", true, "CodeQL", "ci-ok", "lint")
	route("merge-bot", 99)
	requireWindowRules(t, r, "after an edit at the same revision with other rules, delivered after it", false)
	route("lint", 0)
	requireWindowRules(t, r, "after a third delivery at that revision, before the next pass", false)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	requireWindowRules(t, r, "after the next pass read the rulesets again", true, "CodeQL", "ci-ok", "lint")
}

// Two deliveries of one ruleset at one revision whose rules differ only in their order are the same
// ruleset: the copy compares rules as the read at a start does (sameRuleset), so the rules stay read.
//
// Fails where the order of the rules makes the deliveries a conflict.
func TestTheSameRulesInAnotherOrderLeaveTheRulesRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	// The read's list came back before 12:00, so the events at 12:00 are later than it.
	if _, err := r.pool.Exec(ctx, `update merge_window_readiness_policy_fences
		set witness = witness || '{"updated_at": "2026-09-03T11:00:00Z", "listed_until": "2026-09-03T11:00:00Z"}'
		where repo = 'acme/widgets' and ruleset_id = $1`, windowRulesReadID); err != nil {
		t.Fatal(err)
	}
	route := func(rules ...map[string]any) *WindowRepository {
		t.Helper()
		if _, err := in.route(ctx, nil, windowRulesetEventAt(t, "edited", 71, "active", "2026-09-03T12:00:00Z", rules)); err != nil {
			t.Fatal(err)
		}
		repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil {
			t.Fatalf("read the repository: %+v, %v", repository, err)
		}
		return repository
	}
	lint, merge := windowCheckRule("lint", 0), windowCheckRule("merge-bot", 99)
	first := route(lint, merge)
	if !first.Rules.Read || !slices.Contains(first.RequiredChecks, "lint") || !slices.Contains(first.RequiredChecks, "merge-bot") {
		t.Fatalf("after the edit, the repository's rules = %+v; want read with lint and merge-bot", first)
	}
	if second := route(merge, lint); !second.Rules.Read || !slices.Equal(second.RequiredChecks, first.RequiredChecks) {
		t.Fatalf("after the same rules in another order at that revision, the repository's rules = %+v; want read, %v",
			second, first.RequiredChecks)
	}
}

// A ruleset event that is parked owes a read of the rulesets: the copy may lack the change it
// carried. Its body may not decode, or, on an organization's readiness subject, its payload may name
// no ruleset. The rules stay unread until the next pass reads the rulesets again.
//
// Each case fails where the park records a gap and leaves the rules read.
func TestAParkedRulesetEventLeavesTheRulesUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	body := windowRulesetEvent(t, "edited", 71, "active", windowCheckRule("merge-bot", 99))
	body.GithubEvent, body.GithubBody = "repository_ruleset", "{"
	organization := windowOrganizationRulesetEvent(t, "edited", 500, "2026-09-03T12:00:00Z")
	var payload map[string]any
	if err := json.Unmarshal([]byte(organization.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	delete(payload, "ruleset_id")
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	organization.Payload = string(raw)
	for i, tc := range []struct {
		name  string
		event *contracts.Envelope
	}{
		{"a ruleset event whose body does not decode", body},
		{"an organization's ruleset event that names no ruleset", organization},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireWindowRules(t, r, "before "+tc.name, true, "CodeQL", "ci-ok")
			_, err := in.route(ctx, nil, tc.event)
			var window *windowDeliveryError
			if !errors.Is(err, errWindowMalformed) || !errors.As(err, &window) {
				t.Fatalf("route of %s = %v; want its malformed source", tc.name, err)
			}
			if _, err := in.parkPastCap(withDeliveryID(ctx, fmt.Sprintf("delivery-parked-ruleset-%d", i)), tc.event.Topic, window); err != nil {
				t.Fatal(err)
			}
			requireWindowRules(t, r, "after the park of "+tc.name, false)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			requireWindowRules(t, r, "after the next pass read the rulesets again", true, "CodeQL", "ci-ok")
		})
	}
}

// A ruleset event parked while a read at a server start is under way, after that read's list, owes a
// read that the read under way cannot pay: its list may be older than the parked event's change. The
// rules stay unread until a read that began after the park.
//
// Fails where the read under way marks the copy read again.
func TestARulesetEventParkedDuringAStartsReadLeavesTheRulesUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	passed, letGo := startPausedAt(t, r, fake, 1)
	if _, err := parkWindowEvent(withDeliveryID(ctx, "delivery-parked-during-read"), r.pool, []string{"acme/widgets"}, 0,
		windowRepairMalformed, errWindowMalformed, "", true); err != nil {
		t.Fatal(err)
	}
	requireWindowRules(t, r, "after the park", false)
	letGo()
	testwait.Receive(t, "the pass of the start", passed) // it can fail at its branch rules: the copy cannot say
	requireWindowRules(t, r, "after the read under way at the park wrote the copy", false)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	requireWindowRules(t, r, "after a read that began after the park", true, "CodeQL", "ci-ok")
}

// A read at a server start that began before another read, and writes the copy after it, changes
// nothing: the other read's list is newer. Here GitHub deleted a ruleset between the two lists, and
// the older read would write it back.
//
// Fails where the older read writes the rulesets of its list over the newer read's copy.
func TestAnOlderReadDoesNotUndoANewerOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	defaults := windowDefaultRules()
	ruleset71 := map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "merge-bot", "integration_id": 99}}}}
	fake.mu.Lock()
	fake.readinessBranchRules = append(slices.Clone(defaults), ruleset71)
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	requires := func(when string, want ...string) {
		t.Helper()
		repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil || !slices.Equal(repository.RequiredChecks, want) || !repository.Rules.Read {
			t.Fatalf("%s, the repository's rules = %+v, %v; want %v, read", when, repository, err, want)
		}
	}
	requires("after the first start", "CodeQL", "ci-ok", "merge-bot")
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	paused, letGo := pauseWindowRuleset(t, fake, 71)
	older := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil)
	older.clock = r.clock
	read := make(chan error, 1)
	go func() { read <- older.readRulesOnce(ctx, repo) }()
	testwait.Receive(t, "the older read's read of ruleset 71", paused)
	fake.mu.Lock()
	fake.readinessBranchRules = defaults // GitHub deletes ruleset 71
	fake.mu.Unlock()
	r.rulesMu.Lock()
	r.rulesRead = nil // another process starts, and its read writes the copy first
	r.rulesMu.Unlock()
	if err := r.readRulesOnce(ctx, repo); err != nil {
		t.Fatal(err)
	}
	requires("after the newer read", "CodeQL", "ci-ok")
	letGo()
	if err := testwait.Receive(t, "the older read", read); err != nil {
		t.Fatal(err)
	}
	requires("after the older read wrote last", "CodeQL", "ci-ok")
}

// windowDefaultRules are the rules of the fake GitHub's ruleset 1 (windowRulesets): ci-ok and the
// code-scanning tool CodeQL.
func windowDefaultRules() []any {
	return []any{
		map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}},
		map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}},
	}
}

// windowOrganizationRulesetEvent is a repository_ruleset delivery of ruleset id of organization acme,
// at revision updatedAt, which requires merge-bot of every repository's default branch: it names the
// organization and no repository.
func windowOrganizationRulesetEvent(t *testing.T, action string, id int64, updatedAt string) *contracts.Envelope {
	t.Helper()
	return windowRulesetEnvelope(t, map[string]any{"action": action, "organization": map[string]any{"login": "acme"},
		"repository_ruleset": map[string]any{"id": id, "target": "branch", "enforcement": "active", "updated_at": updatedAt,
			"source_type": "Organization", "source": "acme",
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}},
				"repository_name": map[string]any{"include": []string{"~ALL"}, "exclude": []string{}}},
			"rules": []map[string]any{windowCheckRule("merge-bot", 99)}}})
}

// A repository_ruleset event of an organization's own ruleset names the organization and no
// repository, and does not say which repositories the ruleset applies to. It reaches the intake on
// the organization's readiness subject where the window reads a repository of that organization, and
// the rulesets of each such repository are read again once, those of the organization included; the
// rules are not read until then. A deletion of the organization's ruleset takes no read.
//
// Fails where the event is dropped, as an event with no repository was, or where it reaches one
// repository's copy alone: the copy keeps the rules it held before the organization's change.
func TestAnOrganizationsRulesetEventReadsItsRepositoriesRulesetsAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	// acme/gadgets is the window's other repository of organization acme.
	if _, err := r.pool.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, merge_queue)
		values ('acme/gadgets', 'main', 'base', '{}', now(), false)`); err != nil {
		t.Fatal(err)
	}
	in.windowRepos = []string{"acme/widgets", "acme/gadgets"}
	lists, _ := windowRuleReads(fake)
	rules := func(when string, read bool, want ...string) {
		t.Helper()
		repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets")
		if err != nil || repository == nil || repository.Rules.Read != read || read && !slices.Equal(repository.RequiredChecks, want) {
			t.Fatalf("%s, the repository's rules = %+v, %v; want read %t, %v", when, repository, err, read, want)
		}
	}
	passes := func(when string, n int, wantLists int32) {
		t.Helper()
		before := lists.Load()
		for range n {
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if got := lists.Load() - before; got != wantLists {
			t.Fatalf("%s, %d passes read the rulesets %d times; want %d", when, n, got, wantLists)
		}
	}
	created := windowOrganizationRulesetEvent(t, "created", 500, "2026-09-03T12:00:00Z")
	if want := "notifications.github.acme.~org.readiness"; created.Topic != want {
		t.Fatalf("the organization's ruleset event went on %q; want %q", created.Topic, want)
	}
	raw, err := json.Marshal(created)
	if err != nil {
		t.Fatal(err)
	}
	msg := &natsgo.Msg{Subject: created.Topic, Data: raw}
	if key, _, wanted := intakeKey(msg, []string{"acme/widgets"}, nil); !wanted || key != "readiness acme/~org" {
		t.Fatalf("the intake key of the organization's ruleset event = %q, wanted %t; want readiness acme/~org", key, wanted)
	}
	if _, _, wanted := intakeKey(msg, []string{"other/widgets"}, nil); wanted {
		t.Fatal("the intake took an organization's ruleset event where it reads no repository of that organization")
	}
	merge := windowCheckRule("merge-bot", 99)
	merge["ruleset_id"] = 500
	fake.mu.Lock()
	fake.readinessBranchRules = append(windowDefaultRules(), merge) // GitHub applies the organization's ruleset
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, created); err != nil {
		t.Fatal(err)
	}
	rules("after the organization's ruleset event, before the next pass", false)
	var owed int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_readiness_policy_fences where repo = 'acme/gadgets' and (
		ruleset_id = 500 and coalesce(witness->>'enforcement', '') = '' or ruleset_id = $1 and witness->>'action' = $2 and witness ? 'owed_at')`,
		windowRulesReadID, windowRulesUnreadAction).Scan(&owed); err != nil || owed != 2 {
		t.Fatalf("after the organization's ruleset event the copy of acme/gadgets holds %d of ruleset 500's id alone and an owed read, %v; want both",
			owed, err)
	}
	passes("after the organization's ruleset event", 2, 1)
	rules("after the next pass read the rulesets again", true, "CodeQL", "ci-ok", "merge-bot")
	fake.mu.Lock()
	fake.readinessBranchRules = nil
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowOrganizationRulesetEvent(t, "deleted", 500, "2026-09-03T12:06:00Z")); err != nil {
		t.Fatal(err)
	}
	rules("after the organization deleted its ruleset", true, "CodeQL", "ci-ok")
	passes("after the organization deleted its ruleset", 1, 0)
}

// An organization's edit of its ruleset at the revision the copy already holds cannot be ordered
// against the copy: GitHub's revisions have whole seconds, and the event's id alone does not replace
// the ruleset the copy holds. The copy owes a read, so the rules stay unread until the next pass
// reads the rulesets again.
//
// Fails where the copy keeps the rules it held before the organization's edit.
func TestAnOrganizationsEditAtTheRevisionTheCopyHoldsLeavesTheRulesUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	organizationRule := func(check string, app int64) []any {
		rule := windowCheckRule(check, app)
		rule["ruleset_id"] = 500
		return append(windowDefaultRules(), rule)
	}
	fake.mu.Lock()
	fake.readinessBranchRules = organizationRule("merge-bot", 99)
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	in := windowRulesIntake(t, r)
	requireWindowRules(t, r, "after the start's read", true, "CodeQL", "ci-ok", "merge-bot")
	fake.mu.Lock()
	fake.readinessBranchRules = organizationRule("lint", 0) // an edit in the second of the revision the copy holds
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowOrganizationRulesetEvent(t, "edited", 500, "2026-09-03T12:00:00Z")); err != nil {
		t.Fatal(err)
	}
	requireWindowRules(t, r, "after the organization edited its ruleset at the revision the copy holds", false)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	requireWindowRules(t, r, "after the next pass read the rulesets again", true, "CodeQL", "ci-ok", "lint")
}

// A read at a server start that fails leaves the rules unread, also where an earlier start wrote
// the copy: GitHub's events do not cover every change (a delivery can be lost, and an enterprise's
// ruleset may send none), so that copy can hold rules GitHub no longer applies. Until a read
// succeeds, the merge bot reads no rules (it starts no group and lands nothing), and the readiness
// of a pull request holds no rules.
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

// A read at a server start that its caller's deadline ends leaves the rules unread, as a read that
// fails does: the record that the rules are not read does not take the read's deadline.
//
// Fails where the expired deadline stops that record, so the copy an earlier start wrote stays in
// effect.
func TestAReadAtAStartPastItsDeadlineLeavesTheRulesUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.app.handle("GET /repos/acme/widgets/rulesets", func(_ http.ResponseWriter, req *http.Request) {
		<-req.Context().Done()
	})
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	r.rulesMu.Lock()
	r.rulesRead = nil // a new server start, whose list does not answer before the deadline
	r.rulesMu.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := r.readRulesOnce(readCtx, repo); err == nil {
		t.Fatal("a read whose list never answered succeeded")
	}
	if repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets"); err != nil || repository == nil || repository.Rules.Read {
		t.Fatalf("after a start whose read passed its deadline, the repository's rules = %+v, %v; want not read", repository, err)
	}
}

// A read at a server start that fails does not undo a read on another process that began after it
// and succeeded: that read's copy is newer than the failure.
//
// Fails where the late failure marks the newer copy as not read.
func TestAFailedReadLeavesALaterSuccessfulReadInEffect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{})
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	failing := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil)
	failing.clock = r.clock
	paused, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var lists atomic.Int32
	fake.app.handle("GET /repos/acme/widgets/rulesets", func(w http.ResponseWriter, _ *http.Request) {
		if lists.Add(1) == 1 {
			close(paused)
			<-release
			w.WriteHeader(http.StatusInternalServerError)
			mustEncode(t, w, map[string]any{"message": "Server Error"})
			return
		}
		fake.mu.Lock()
		rulesets := fake.windowRulesets()
		fake.mu.Unlock()
		list := make([]any, 0, len(rulesets))
		for _, s := range rulesets {
			list = append(list, map[string]any{"id": s["id"], "target": s["target"], "enforcement": s["enforcement"],
				"updated_at": s["updated_at"], "source_type": "Repository"})
		}
		mustEncode(t, w, list)
	})
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	failed := make(chan error, 1)
	go func() { failed <- failing.readRulesOnce(ctx, repo) }()
	testwait.Receive(t, "the list of the process whose read fails", paused)
	r.rulesMu.Lock()
	r.rulesRead = nil // another process starts, and its read succeeds first
	r.rulesMu.Unlock()
	if err := r.readRulesOnce(ctx, repo); err != nil {
		t.Fatal(err)
	}
	letGo()
	if err := testwait.Receive(t, "the read that fails", failed); err == nil {
		t.Fatal("the read whose list GitHub refused succeeded")
	}
	if repository, err := ReadWindowRepository(ctx, r.pool, "acme/widgets"); err != nil || repository == nil || !repository.Rules.Read {
		t.Fatalf("after a failed read that began before a successful one, the repository's rules = %+v, %v; want read", repository, err)
	}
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
