package cievents

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func idlessAnswer(t *testing.T, s testStatus, readAt time.Time, seq uint64) Message {
	t.Helper()
	status := s.rest()
	status.ID = nil
	return repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: s.context, Need: "12", HeadSHA: s.sha,
		Reason: contracts.RepairOverdue, Boundary: seq - 1, BoundaryEpoch: testEpoch, ReadAt: readAt, Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{status}),
	}, seq)
}

func windowServes(t *testing.T, pool *store.Pool, sha, context string) bool {
	t.Helper()
	var current bool
	if err := pool.QueryRow(t.Context(), `select ci_window_evidence_current($1, $2, jsonb_build_object('stream_epoch', $4::bigint,
			'passed', jsonb_build_array($3::text), 'evidence', jsonb_build_object('generation', e.generation, 'repository_id', e.repository_id,
				'lane_generation', e.lane_generation, 'gap_to', e.gap_to, 'lane_gap_rule', 'known_at')))
		from ci_window_evidence_stamp($1, $2) e`, testRepo, sha, context, testEpoch+1000).Scan(&current); err != nil {
		t.Fatal(err)
	}
	return current
}

// A gap of the lane holds a status until two rules prove it: one asks for a newer status that came
// after the gap or, at an open pull request's head, for a read that holds the context (arrived); the
// other for GitHub's own time of the status or a read that holds it or a newer one (known). The
// record, the merge window and the repair's need 12 answer alike, and need 12 asks at open heads
// alone.
// Mutants, each in ci_status_gap_proved_at: greatest in place of least, or either rule alone (a case
// where the other one holds is served; fails).
func TestAStatusAfterAGapIsServedOnlyWhereBothRulesProveIt(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	open, queued := strings.Repeat("a", 40), strings.Repeat("b", 40)
	insertPullRequest(t, pool, 1, open, "open")
	mergeGroupRun(t, pool, 9201, 8201, queued, time.Now().UTC().Add(-time.Hour), 1)
	gap := at(200)
	insertLaneGap(t, pool, gap)
	seq := sequence{next: 10}
	for _, c := range []struct {
		context                      string
		after                        func(s testStatus, seq uint64) Message
		arrivedOpen, arrivedInQueue  bool
		known                        bool
		servedOpen, servedInTheQueue bool
	}{
		{context: "ci/nothing-came"},
		{
			context: "ci/newer-but-created-before-the-gap", arrivedOpen: true, arrivedInQueue: true,
			after: func(s testStatus, seq uint64) Message {
				s.id, s.created = s.id+1, stamp(150)
				return s.delivery(t, seq)
			},
		},
		{
			context: "ci/the-same-in-an-answer", arrivedOpen: true, known: true, servedOpen: true,
			after: func(s testStatus, seq uint64) Message {
				return statusAnswer(t, s.sha, s.context, []testStatus{s}, seq-1, at(210), seq)
			},
		},
		{
			context: "ci/the-same-in-an-answer-without-an-id", arrivedOpen: true, known: true, servedOpen: true,
			after: func(s testStatus, seq uint64) Message { return idlessAnswer(t, s, at(210), seq) },
		},
		{
			context: "ci/an-older-one-in-an-answer", arrivedOpen: true,
			after: func(s testStatus, seq uint64) Message {
				older := s
				older.id, older.created = s.id-1, stamp(5)
				return statusAnswer(t, s.sha, s.context, []testStatus{older}, seq-1, at(210), seq)
			},
		},
		{
			context: "ci/newer-and-created-after-the-gap", arrivedOpen: true, arrivedInQueue: true, known: true, servedOpen: true, servedInTheQueue: true,
			after: func(s testStatus, seq uint64) Message {
				s.id, s.created = s.id+1, stamp(205)
				return s.delivery(t, seq)
			},
		},
		{
			context: "ci/another-one-of-its-second-in-a-late-answer", arrivedOpen: true, arrivedInQueue: true, known: true, servedOpen: true,
			servedInTheQueue: true,
			after: func(s testStatus, seq uint64) Message {
				s.state = "failure"
				return idlessAnswer(t, s, s.created.Add(sameSecondWait), seq)
			},
		},
	} {
		for _, head := range []struct {
			name, sha       string
			open            bool
			arrived, served bool
		}{{"open", open, true, c.arrivedOpen, c.servedOpen}, {"merge group", queued, false, c.arrivedInQueue, c.servedInTheQueue}} {
			id := int64(100 * (seq.next + 1))
			status := testStatus{head.sha, c.context, "success", id, stamp(10), botA}
			applyEach(t, pool, status.delivery(t, seq.take()))
			if c.after != nil {
				applyEach(t, pool, c.after(status, 1000+seq.take()))
			}
			var arrived, known, asked bool
			if err := pool.QueryRow(ctx, `select coalesce(ci_status_proved_at(s.newer_at, s.status_read_at, $4) >= $5, false),
					coalesce(ci_status_known_at(s) >= $5, false),
					exists (select from ci_repair_needs n where n.need = 12 and n.head_sha = s.head_sha and n.object_name = s.context)
				from ci_commit_statuses s where s.repo = $1 and s.head_sha = $2 and s.context = $3`,
				testRepo, head.sha, c.context, head.open, gap).Scan(&arrived, &known, &asked); err != nil {
				t.Fatal(err)
			}
			if arrived != head.arrived || known != c.known {
				t.Errorf("control, %s head, %s: proved by its arrival %t and by its known time %t, want %t and %t",
					head.name, c.context, arrived, known, head.arrived, c.known)
			}
			_, held := readHead(t, pool, testRepo, head.sha).Touched(c.context)
			if window := windowServes(t, pool, head.sha, c.context); held == head.served || window != head.served || asked != (head.open && !head.served) {
				t.Errorf("%s head, %s: the record holds it %t, the window serves it %t and need 12 asks for it %t, want served %t",
					head.name, c.context, held, window, asked, head.served)
			}
			if _, err := pool.Exec(ctx, `delete from ci_commit_statuses where head_sha = $1`, head.sha); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A gap that a covered loss range holds is none of need 12's: it holds no status, since a receipt
// names each context that it lost. An older gap that no range covers still is.
// Mutant: need 12 takes the newest recorded gap (it asks for the status under the covered one; fails).
func TestNeed12AsksOnlyForAGapThatNoCoveredRangeHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	sha := strings.Repeat("c", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	between, before := testStatus{sha, "ci/between", "success", 1, stamp(150), botA}, testStatus{sha, "ci/before", "success", 2, stamp(10), botA}
	applyEach(t, pool, before.delivery(t, 11), between.delivery(t, 150))
	asked := func() []string {
		t.Helper()
		names, err := collect(ctx, pool, `select object_name from ci_repair_needs where need = 12 order by object_name`,
			func(name *string) []any { return []any{name} })
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured)
		values ($1, 5, 7, $2, $3, $3, false)`, testEpoch, at(160), at(200)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(asked(), " "); got != "ci/before ci/between" {
		t.Fatalf("control: with no range the need asks for %q, want both", got)
	}
	if _, err := pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
		receipt_covered_at, receipt_covered_epoch) values ($1, 5, 7, 7, $2, $3, 'ready', $3, $4)`, testEpoch, at(160), at(200), testEpoch+1); err != nil {
		t.Fatal(err)
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("under the covered gap the need asks for %q, want nothing", got)
	}
	insertLaneGap(t, pool, at(100))
	if got := strings.Join(asked(), " "); got != "ci/before" {
		t.Errorf("with an older gap that no range covers the need asks for %q, want ci/before alone", got)
	}
}
