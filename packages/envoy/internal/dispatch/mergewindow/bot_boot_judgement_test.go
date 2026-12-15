package mergewindow_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestBotRepositoryReceivesOneJudgedEvaluationAfterEachBoot(t *testing.T) {
	t.Parallel()
	storetest.RequireDatabaseInCI(t)
	for _, wants := range []bool{false, true} {
		name := "control_without_bot"
		if wants {
			name = "bot_repository"
		}
		t.Run(name, func(t *testing.T) {
			x := newPair(t)
			h := x.h
			h.Pass()
			var completed string
			if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&completed); err != nil || completed == "" {
				t.Fatalf("control pass did not complete its input: %q %v", completed, err)
			}
			posted := len(h.Posted())
			calls := 0
			boot := func() {
				h.Evaluator = replica(h.Evaluator)
				h.Evaluator.WantsJudgement = func(repo string) bool { return wants && repo == mergewindowtest.Repo }
				h.Evaluator.OnEvaluation = func(_ context.Context, repo string, _ mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
					calls++
					if repo != mergewindowtest.Repo || evaluation.Judgement <= 0 || evaluation.PassAt.IsZero() {
						t.Errorf("boot delivered no usable bot judgement: %s %+v", repo, evaluation)
					}
				}
			}
			for boots := 1; boots <= 2; boots++ {
				boot()
				for range 2 {
					h.Clock.Advance(time.Second)
					h.Pass()
				}
				want := 0
				if wants {
					want = boots
				}
				if calls != want {
					t.Fatalf("unchanged input after %d boots delivered %d judgements, want %d", boots, calls, want)
				}
			}
			if len(h.Posted()) != posted {
				t.Fatal("replaying the bot's boot judgement republished unchanged checks")
			}
		})
	}
}

func TestBotReplicaReceivesTheInputAnotherReplicaAlreadyJudged(t *testing.T) {
	t.Parallel()
	storetest.RequireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	first := h.Evaluator
	firstCalls := 0
	var firstInput string
	first.WantsJudgement = func(string) bool { return true }
	first.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
		firstCalls++
		firstInput = evaluation.InputFingerprint
	}
	h.Pass()
	second := replica(first)
	secondCalls := 0
	second.WantsJudgement = first.WantsJudgement
	second.OnEvaluation = func(context.Context, string, mergewindow.Snapshot, mergewindow.Evaluation) { secondCalls++ }
	h.Evaluator = second
	h.Pass()
	var before string
	if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&before); err != nil {
		t.Fatal(err)
	}
	h.Approve(2, x.q)
	h.Clock.Advance(time.Second)
	h.Pass()
	var after string
	if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before == "" || after == "" || before == after || secondCalls != 2 {
		t.Fatalf("control did not change and judge the input: %q %q calls=%d", before, after, secondCalls)
	}
	h.Evaluator = first
	h.Clock.Advance(time.Second)
	h.Pass()
	h.Pass()
	if firstCalls != 2 {
		t.Fatalf("replica did not refresh exactly once after the peer's changed input: %d", firstCalls)
	}
	if firstInput != after {
		t.Fatalf("delivered fingerprint %q differs from the recorded window input %q", firstInput, after)
	}
}

func TestPrintBotBootJudgementRespectsRefusedCheckMintBackoff(t *testing.T) {
	t.Parallel()
	storetest.RequireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	h.Pass()
	h.Evaluator = replica(h.Evaluator)
	seedMints := h.GitHub.CheckMints(mergewindowtest.Repo)
	// Print subscribes through these hooks, but cannot hold a usable judgement
	// until the window's check-token mint succeeds.
	h.Evaluator.WantsJudgement = func(string) bool { return true }
	delivered := 0
	h.Evaluator.OnEvaluation = func(context.Context, string, mergewindow.Snapshot, mergewindow.Evaluation) { delivered++ }
	h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 100)
	h.Pass()
	var version string
	var failures int
	var retry time.Time
	if err := h.Store.Pool.QueryRow(t.Context(), `select xmin::text,failures,mint_retry_at from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&version, &failures, &retry); err != nil {
		t.Fatal(err)
	}
	if version == "" || failures != 1 || !retry.After(h.Clock.Now()) {
		t.Fatalf("control did not record one refused mint: version=%q failures=%d retry=%v", version, failures, retry)
	}
	for range 3 {
		h.Clock.Advance(time.Second)
		h.Pass()
	}
	var heldVersion string
	if err := h.Store.Pool.QueryRow(t.Context(), `select xmin::text from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&heldVersion); err != nil {
		t.Fatal(err)
	}
	if heldVersion != version || delivered != 0 || h.GitHub.CheckMints(mergewindowtest.Repo) != seedMints+1 {
		t.Fatalf("boot replay bypassed mint backoff: row %s -> %s, delivered=%d, mints=%d", version, heldVersion, delivered, h.GitHub.CheckMints(mergewindowtest.Repo))
	}
	h.GitHub.RefuseCheckMints(mergewindowtest.Repo, 0, 0)
	h.Clock.Set(retry)
	h.Pass()
	if delivered != 1 || h.GitHub.CheckMints(mergewindowtest.Repo) != seedMints+2 {
		t.Fatalf("the pass at the mint deadline did not resume once: delivered=%d mints=%d", delivered, h.GitHub.CheckMints(mergewindowtest.Repo))
	}
	h.Pass()
	if delivered != 1 {
		t.Fatalf("unchanged input repeated its recovered judgement: %d", delivered)
	}
}
