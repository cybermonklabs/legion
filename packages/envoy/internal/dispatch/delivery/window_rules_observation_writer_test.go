package delivery_test

// The writer half of the rules observation (dispatch://INFRA-7889, R5): each pass of the window's
// evaluator records the App it posts the merge-window check as and its build, which the rules
// source answers beside the reconcile's rules half. It runs on mergewindowtest's harness, whose
// fake GitHub answers the App's identity (GET /app) as App 1, so it is a test of this package
// apart from the reconcile's (window_rules_observation_test.go): the harness imports this package.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writerHalf is a repository's writer half of merge_window_rules_observations.
type writerHalf struct {
	app      int64
	revision string
	seen     *time.Time
}

func readWriterHalf(t *testing.T, h *mergewindowtest.Harness) writerHalf {
	t.Helper()
	var half writerHalf
	if err := h.Store.Pool.QueryRow(t.Context(), `
		select writer_app_id, writer_revision, writer_seen_at from merge_window_rules_observations where repo = $1`,
		mergewindowtest.Repo).Scan(&half.app, &half.revision, &half.seen); err != nil {
		t.Fatalf("read the writer half of %s: %v", mergewindowtest.Repo, err)
	}
	return half
}

// requireSeenDuring fails the test unless the writer half was recorded by a pass between before
// and after.
func requireSeenDuring(t *testing.T, step string, half writerHalf, before, after time.Time) {
	t.Helper()
	if half.seen == nil || half.seen.Before(before.Truncate(time.Microsecond)) || half.seen.After(after) {
		t.Fatalf("%s: the writer was seen at %v, want during the pass, between %v and %v", step, half.seen, before, after)
	}
}

// Each pass of the evaluator writes the writer half: the App its check token is of, as GitHub's
// GET /app names it, and its build's commit, "" for an unstamped build. A pass that finds its
// input unchanged and judges nothing records it too, so a window whose input does not change keeps
// a writer. The rules source answers the half beside the reconcile's rules: no half at all is no
// App (wrong_app), and a half older than mergewindow.CoverageFresh names no build (no_writer).
func TestRulesObservationNamesTheWritersAppAndBuild(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	ctx := t.Context()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const app = 1 // the harness's GET /app
	h.Evaluator.Build = "legion@" + commit
	source := delivery.NewWindowRulesSource(h.Store.Pool, h.Clock.Now)
	coverage := func() mergewindow.Coverage {
		return mergewindow.CoverageAt(ctx, source, source, mergewindowtest.Repo, h.Clock.Now())
	}
	// The reconcile's rules half, as its rules read records it: main requires merge-window, bound
	// to the App the harness's evaluator posts as, read now.
	observe := func() {
		t.Helper()
		if _, err := h.Store.Pool.Exec(ctx, `
			insert into merge_window_rules_observations (repo, trunk, known, unread, required_check, integration_id, observed_at)
			values ($1, 'refs/heads/main', true, '', true, $2, $3)
			on conflict (repo) do update set observed_at = excluded.observed_at`, mergewindowtest.Repo, app, h.Clock.Now()); err != nil {
			t.Fatalf("record the rules half: %v", err)
		}
	}
	observe()
	if got := coverage(); got != (mergewindow.Coverage{Reason: mergewindow.CoverageWrongApp}) {
		t.Fatalf("with no writer half the coverage is %+v, want wrong_app", got)
	}

	before := h.Clock.Now()
	h.Pass()
	half := readWriterHalf(t, h)
	requireSeenDuring(t, "the first pass", half, before, h.Clock.Now())
	if half.app != app || half.revision != commit {
		t.Fatalf("the first pass recorded the writer %+v, want App %d at %s", half, app, commit)
	}
	if got := coverage(); !got.Enforced {
		t.Fatalf("after the writer's pass the coverage is %+v, want enforced", got)
	}

	// A pass at the same input posts nothing and judges nothing again; it still records that the
	// writer lives.
	posted := len(h.Posted())
	h.Clock.Advance(mergewindow.PassInterval)
	observe()
	before = h.Clock.Now()
	h.Pass()
	if len(h.Posted()) != posted {
		t.Fatalf("a pass at the same input posted %+v", h.Posted()[posted:])
	}
	half = readWriterHalf(t, h)
	requireSeenDuring(t, "a pass at the same input", half, before, h.Clock.Now())
	if got := coverage(); !got.Enforced {
		t.Fatalf("after a pass at the same input the coverage is %+v, want enforced", got)
	}

	// No pass for longer than CoverageFresh: the source names no build.
	h.Clock.Advance(mergewindow.CoverageFresh + time.Second)
	observe()
	observation, err := source.Rules(ctx, mergewindowtest.Repo)
	if err != nil || observation.WriterAppID != app || observation.WriterRevision != "" {
		t.Fatalf("a writer half older than CoverageFresh reads %+v, %v; want App %d and no build", observation, err, app)
	}
	if got := coverage(); got != (mergewindow.Coverage{Reason: mergewindow.CoverageNoWriter}) {
		t.Fatalf("a writer half older than CoverageFresh gives %+v, want no_writer", got)
	}

	// An unstamped build, as a test binary is, records no build.
	if build := buildversion.ConnectionBuild(); build != "" {
		t.Fatalf("this test binary names the build %q, so it cannot stand for an unstamped one", build)
	}
	unstamped := &mergewindow.Evaluator{Pool: h.Evaluator.Pool, Load: h.Evaluator.Load, GitHub: h.Evaluator.GitHub, Worker: h.Evaluator.Worker,
		Repos: h.Evaluator.Repos, Clock: h.Evaluator.Clock, Log: h.Evaluator.Log}
	before = h.Clock.Now()
	unstamped.Pass(ctx)
	half = readWriterHalf(t, h)
	requireSeenDuring(t, "an unstamped build's pass", half, before, h.Clock.Now())
	if half.app != app || half.revision != "" {
		t.Fatalf("an unstamped build recorded the writer %+v, want App %d and no build", half, app)
	}
	if got := coverage(); got != (mergewindow.Coverage{Reason: mergewindow.CoverageNoWriter}) {
		t.Fatalf("an unstamped writer gives %+v, want no_writer", got)
	}
}
