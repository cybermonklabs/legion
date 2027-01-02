package mergewindow_test

import (
	"context"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestBotRepositoryReceivesOneJudgedEvaluationAfterEachBoot(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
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
	requireDatabaseInCI(t)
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

// The evaluation a pass gives the merge bot names a database time before the pass read the
// snapshot it judged (InputReadAt), so the bot can tell that the facts were read after a time of
// its own, such as the end of a staging run. The judgement's stamp (PassAt) cannot tell that: it
// comes after the pass's questions, which can take minutes. The control: the read starts before
// that stamp.
func TestBotEvaluationNamesATimeBeforeItsSnapshotRead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := newPair(t).h
	load := h.Evaluator.Load
	var reads []time.Time
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		if repo == mergewindowtest.Repo {
			var at time.Time
			if err := h.Store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
				t.Error(err)
			}
			reads = append(reads, at)
		}
		return load(ctx, repo, now)
	}
	var got []mergewindow.Evaluation
	h.Evaluator.WantsJudgement = func(repo string) bool { return repo == mergewindowtest.Repo }
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
		got = append(got, evaluation)
	}
	h.Pass()
	if len(got) != 1 || len(reads) == 0 || got[0].PassAt.IsZero() || !reads[0].Before(got[0].PassAt) {
		t.Fatalf("control: the pass gave %d evaluations, read the window %d times (first %v), and stamped %+v; want one evaluation stamped after the read", len(got), len(reads), reads, got)
	}
	if at := got[0].InputReadAt; at.IsZero() || at.After(reads[0]) {
		t.Fatalf("the evaluation names %v, want a time no later than the window's read at %v", at, reads[0])
	}
}

func TestPrintBotBootJudgementRespectsRefusedCheckMintBackoff(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	h.Pass()
	h.Evaluator = replica(h.Evaluator)
	seedMints := h.GitHub.CheckMints(mergewindowtest.Repo)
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

// JournalDecisions gives, from the snapshot and the evaluation that a pass hands the merge bot,
// what that pass recorded in the decision journal (merge_window_decisions), so the bot can tell
// where a later pass, of either replica, decided otherwise of a pull request. Both pull requests of
// the pair are approved, so the pass judges both: #2 free and #1, whose change conflicts with #2's
// above it, held. The pass also marks the repository's inputs row (admission_decided_at) as written
// by this build, so Store trusts the admissions of its rows. The control: the pass judged both pull
// requests of the pair.
func TestBotEvaluationNamesWhatItsPassJournals(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	var judged []map[int]mergewindow.JournalDecision
	h.Evaluator.WantsJudgement = func(repo string) bool { return repo == mergewindowtest.Repo }
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		judged = append(judged, mergewindow.JournalDecisions(s, e))
	}
	h.Pass()
	if len(judged) != 1 || len(judged[0]) != 2 {
		t.Fatalf("control: the pass gave the bot %d evaluations deciding %v; want one that decides both pull requests", len(judged), judged)
	}
	rows, err := h.Store.Pool.Query(t.Context(), `select number, head, verdict, mergeable, admission, conflict_read_pending from merge_window_decisions where repo=$1`, mergewindowtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	recorded := map[int]mergewindow.JournalDecision{}
	for rows.Next() {
		var number int
		var d mergewindow.JournalDecision
		if err := rows.Scan(&number, &d.Head, &d.Verdict, &d.Mergeable, &d.Admission, &d.ConflictReadPending); err != nil {
			t.Fatal(err)
		}
		recorded[number] = d
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(recorded, judged[0]) {
		t.Fatalf("the pass recorded %+v in the decision journal; the evaluation it gave the bot decides %+v", recorded, judged[0])
	}
	var marked bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select admission_decided_at = decided_at from merge_window_decision_inputs where repo=$1`, mergewindowtest.Repo).Scan(&marked); err != nil || !marked {
		t.Fatalf("the pass left its inputs row unmarked as written by this build: marked=%t %v", marked, err)
	}
}

// A pass that cannot record its decisions in the decision journal (merge_window_decisions) does not
// complete its input. The merge bot lands on a pass's evaluation only while the journal holds what
// that pass decided, so a pass whose journal write failed leaves the input pending and tries it
// again at its retry time. The control: once the journal takes writes, the pass at that time
// completes the input that it journaled.
func TestAPassThatCannotJournalItsDecisionsTriesTheInputAgain(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	h.Exec(`create function refuse_decision_inputs() returns trigger language plpgsql as $$ begin raise exception 'the journal takes no write'; end $$`)
	h.Exec(`create trigger refuse_decision_inputs before insert or update on merge_window_decision_inputs for each row execute function refuse_decision_inputs()`)
	h.Pass()
	var completed, pending string
	var retry *time.Time
	read := func() {
		t.Helper()
		if err := h.Store.Pool.QueryRow(t.Context(), `select completed, pending, retry_at from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&completed, &pending, &retry); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if completed != "" || pending == "" || retry == nil {
		t.Fatalf("the pass that could not journal its decisions left completed=%q pending=%q retry=%v; want its input pending with a retry time", completed, pending, retry)
	}
	h.Exec(`drop trigger refuse_decision_inputs on merge_window_decision_inputs`)
	h.Clock.Set(*retry)
	h.Pass()
	read()
	var journaled string
	if err := h.Store.Pool.QueryRow(t.Context(), `select input from merge_window_decision_inputs where repo=$1`, mergewindowtest.Repo).Scan(&journaled); err != nil {
		t.Fatalf("control: the pass at the retry time journaled no input: %v", err)
	}
	if completed == "" || completed != journaled {
		t.Fatalf("control: the pass at the retry time completed %q and journaled %q; want the same input", completed, journaled)
	}
}
