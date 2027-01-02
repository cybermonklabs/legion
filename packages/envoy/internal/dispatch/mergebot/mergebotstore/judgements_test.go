package mergebotstore_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestNewerUnchangedJudgementRefusesAStaleChangedGroup(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	first := group(t, pool, "acme/widgets", day)
	first.Judgement = 1
	record(t, s, first)
	unchanged := first
	unchanged.ID = newID(t)
	unchanged.Judgement = 2
	unchanged.PassAt = day.Add(-time.Hour)
	if inserted, err := s.RecordGroup(t.Context(), unchanged); err != nil || inserted {
		t.Fatalf("unchanged newer judgement inserted=%t error=%v", inserted, err)
	}
	stale := first
	stale.ID = newID(t)
	stale.PassAt = day.Add(time.Hour)
	stale.BaseSHA = "stale changed base"
	if inserted, err := s.RecordGroup(t.Context(), stale); err != nil || inserted {
		t.Fatalf("stale judgement overwrote unchanged newer judgement: inserted=%t error=%v", inserted, err)
	}
	if latest, err := s.LatestJudgement(t.Context(), first.Repo); err != nil || latest != 2 {
		t.Fatalf("latest judgement=%d error=%v", latest, err)
	}
	current := unchanged
	current.ID = newID(t)
	current.BaseSHA = "current changed base"
	if inserted, err := s.RecordGroup(t.Context(), current); err != nil || !inserted {
		t.Fatalf("current judgement recheck inserted=%t error=%v", inserted, err)
	}
	got, held, err := s.LastGroup(t.Context(), first.Repo)
	if err != nil || !held || got.Judgement != 2 || got.BaseSHA != current.BaseSHA {
		t.Fatalf("clock-skewed latest group=%+v held=%t error=%v", got, held, err)
	}
}

func TestStagingWindowInputPrefersPendingThenCompleted(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "" {
		t.Fatalf("an unread window invented an input: %q %v", input, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_window_passes(repo,completed,pending) values($1,'old-input','new-input')`, repo); err != nil {
		t.Fatal(err)
	}
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "new-input" {
		t.Fatalf("pending input did not supersede completed input: %q %v", input, err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_window_passes set completed='new-input',pending='' where repo=$1`, repo); err != nil {
		t.Fatal(err)
	}
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "new-input" {
		t.Fatalf("completed input disappeared after publication: %q %v", input, err)
	}
}

// Store.WindowDecisions reads what the window's decision journal records of each pull request. A
// writer of an earlier build changes a repository's rows and the decided_at of its inputs row, and
// leaves the columns it does not know as they were. So while the inputs row's admission_decided_at
// is not its decided_at, every row of that repository reads the admission "", which no evaluation
// of the merge bot matches. The old writer here leaves the judgement 0, as a pass that the merge bot
// does not judge does. The controls: rows that the current build wrote read back whole, and so do
// the rows of a repository with no inputs row.
func TestWindowDecisionsReadAnOldWritersRowsAsUnknown(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo, other = "acme/widgets", "acme/gadgets"
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(repo string, numbers ...int) map[int]mergewindow.JournalDecision {
		t.Helper()
		got, err := s.WindowDecisions(t.Context(), repo, numbers)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	exec(`insert into merge_window_decisions (repo,number,head,verdict,mergeable,admission,conflict_read_pending) values
		($1,1,'h1','free','MERGEABLE','free',false), ($1,2,'h2','unread','UNKNOWN','not_judged',true), ($2,3,'h3','free','','waits_for_cap',false)`, repo, other)
	exec(`insert into merge_window_decision_inputs (repo,input,decided_at,judgement,admission_decided_at) values ($1,'input-1',$2,0,$2)`, repo, day)
	want := map[int]mergewindow.JournalDecision{
		1: {Head: "h1", Verdict: "free", Mergeable: "MERGEABLE", Admission: "free"},
		2: {Head: "h2", Verdict: "unread", Mergeable: "UNKNOWN", Admission: "not_judged", ConflictReadPending: true},
	}
	if got := read(repo, 1, 2); !maps.Equal(got, want) {
		t.Fatalf("control: the rows that the current build wrote read %+v, want %+v", got, want)
	}
	if got, want := read(other, 3), (mergewindow.JournalDecision{Head: "h3", Verdict: "free", Admission: "waits_for_cap"}); got[3] != want {
		t.Fatalf("control: the row of a repository with no inputs row reads %+v, want %+v", got[3], want)
	}
	exec(`update merge_window_decisions set verdict='held' where repo=$1 and number=1`, repo)
	exec(`update merge_window_decision_inputs set input='input-2', decided_at=$2, judgement=0 where repo=$1`, repo, day.Add(time.Second))
	old := read(repo, 1, 2)
	for number, d := range want {
		d.Admission = ""
		if number == 1 {
			d.Verdict = "held"
		}
		if old[number] != d {
			t.Errorf("after an old writer's pass, #%d reads %+v, want %+v", number, old[number], d)
		}
	}
	exec(`update merge_window_decision_inputs set admission_decided_at=decided_at where repo=$1`, repo)
	if got := read(repo, 2); got[2] != want[2] {
		t.Fatalf("control: after the current build writes again, #2 reads %+v, want %+v", got[2], want[2])
	}
}
