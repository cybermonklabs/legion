package cievents

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

const firstNeed = 90000

func (rig *budgetRig) seedNeeds(statuses, runs int) *world {
	rig.t.Helper()
	ackCopies(rig.t, rig.jetStream())
	activatedLongAgo(rig.t, rig.pool)
	w := &world{t: rig.t, pool: rig.pool}
	w.openHead("acme/app", 1, readerSHA)
	began := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	for i := range statuses {
		w.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_delivery_at,
			last_message_at, stream_seq, stream_epoch, delivery) values ('acme/app', $1, $2, $3, true, $4, $4, $4, 1, $5, 'marker')`,
			testRepoID, readerSHA, "ci/"+strconv.Itoa(firstNeed+i), began.Add(time.Duration(i)*time.Second), testEpoch)
	}
	for i := range runs {
		w.unresolvedRun(int64(firstNeed+statuses+i), began.Add(time.Hour+time.Duration(i)*time.Second))
	}
	return w
}

func (w *world) unresolvedRun(id int64, at time.Time) {
	w.t.Helper()
	w.run(runRow{ID: id, Repo: "acme/app", HeadSHA: readerSHA, runState: runState{AppID: otherApp, CheckSuiteID: 1, Status: "completed",
		Conclusion: "failure", CompletedAt: &at}, FirstDeliveryAt: &at, LastDeliveryAt: &at, Unresolved: true, UnresolvedAt: &at})
}

type passReads struct {
	statuses, runs, lost int
	twice                []string
}

func (rig *budgetRig) readSoFar(statuses int) passReads {
	rig.t.Helper()
	var got passReads
	for id, n := range rig.github.reads() {
		number, err := strconv.Atoi(id)
		if err != nil {
			rig.t.Fatal(err)
		}
		switch {
		case number < firstNeed:
			got.lost++
		case number < firstNeed+statuses:
			got.statuses++
		default:
			got.runs++
		}
		if n > 1 {
			got.twice = append(got.twice, id)
		}
	}
	return got
}

// The objects that the record proves incomplete and the lost objects share the CIRepairReadsPerPass
// requests that an installation has in a pass. The needs go first and take at most NeedReadsPerPass,
// NeedGraphQLReadsPerPass of them by GraphQL, and the lost objects get what they leave. acme owes 15
// status contexts, due first, and 45 unresolved runs, and has lost so many copies that all are read in
// three passes. Each row has its own rig. Controls, each a change of the rule and not of a constant:
// the needs take a whole pass; the needs get one request in a pass; the needs have a budget beside the
// pass's; the needs have no limit of their own for GraphQL; the needs go after the recovery; a pass
// past the hour's 17 still reads the needs (each fails).
func TestNeedsAndLostObjectsShareTheHundred(t *testing.T) {
	t.Parallel()
	const (
		statuses, runs = 15, 45
		credentials    = 2
		lost           = 2*CIRepairReadsPerPass - NeedReadsPerPass
	)
	owing := func(t *testing.T) (*budgetRig, *budgetAccount) {
		t.Helper()
		acme := &budgetAccount{name: "acme", id: 101, objects: lost, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		rig.step.ReadPace = time.Millisecond
		rig.seedNeeds(statuses, runs)
		return rig, acme
	}
	check := func(t *testing.T, rig *budgetRig, when string, want passReads) {
		t.Helper()
		got := rig.readSoFar(statuses)
		if got.statuses != want.statuses || got.runs != want.runs || got.lost != want.lost || len(got.twice) != 0 {
			t.Errorf("%s GitHub was asked for %+v, want %+v and nothing twice\n%s", when, got, want, rig.logs)
		}
	}

	t.Run("a process with no token", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		rig.pass(t.Context())
		check(t, rig, "after one pass", passReads{statuses: NeedGraphQLReadsPerPass,
			runs: NeedReadsPerPass - NeedGraphQLReadsPerPass - credentials, lost: CIRepairReadsPerPass - NeedReadsPerPass})
		sent := rig.github.taken()[acme.name]
		if requests(sent) != CIRepairReadsPerPass || sent.lookups != 1 || sent.mints != 1 || sent.mostInFlight > 1 {
			t.Errorf("the pass sent %d requests (%+v), want %d with the one lookup and the one token among the needs' %d, one at a time",
				requests(sent), sent, CIRepairReadsPerPass, NeedReadsPerPass)
		}
		applied, _ := applyAnswers(t, rig.jetStream(), rig.pool, 0)
		rig.pass(t.Context())
		check(t, rig, "after two passes", passReads{statuses: statuses, runs: runs,
			lost: 2*CIRepairReadsPerPass - statuses - runs - credentials})
		if both := requests(rig.github.taken()[acme.name]); both != 2*CIRepairReadsPerPass {
			t.Errorf("two passes sent %d requests, want %d", both, 2*CIRepairReadsPerPass)
		}
		applyAnswers(t, rig.jetStream(), rig.pool, applied)
		rig.pass(t.Context())
		check(t, rig, "after three passes", passReads{statuses: statuses, runs: runs, lost: lost})
		if begun := rig.passesBegun(); begun != 3 {
			t.Errorf("%d passes are recorded, want 3", begun)
		}
	})

	t.Run("no need is owed", func(t *testing.T) {
		t.Parallel()
		acme := &budgetAccount{name: "acme", id: 101, objects: lost, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		rig.step.ReadPace = time.Millisecond
		rig.seedNeeds(0, 0)
		rig.seen(acme)
		rig.pass(t.Context())
		check(t, rig, "with no need", passReads{lost: CIRepairReadsPerPass})
	})

	t.Run("17 passes began", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		rig.seen(acme)
		if _, err := rig.pool.Exec(t.Context(), `insert into ci_repair_passes (started_at)
			select clock_timestamp() - n * interval '1 minute' from generate_series(1, $1::integer) n`, CIRepairPassesPerHour); err != nil {
			t.Fatal(err)
		}
		rig.pass(t.Context())
		check(t, rig, "with 17 passes begun", passReads{})
		if sent := rig.github.taken()[acme.name]; sent != (budgetCounts{}) {
			t.Errorf("the 18th pass sent %+v, want nothing", sent)
		}
	})

	t.Run("at the ceiling, then under it", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		at := func(rest, graphQL int) {
			rig.use(acme, rest, graphQL)
			rig.step.ReadPace = time.Millisecond
			rig.seen(acme)
		}
		at(usedCeiling(gitHubLimit), usedCeiling(gitHubGraphQLLimit))
		rig.pass(t.Context())
		check(t, rig, "at 60% of both limits", passReads{})
		const needsByREST, more = NeedReadsPerPass - NeedGraphQLReadsPerPass, 5
		at(usedCeiling(gitHubLimit)-needsByREST-more, 1)
		rig.pass(t.Context())
		check(t, rig, "with five more REST requests left under 60% than the needs may take",
			passReads{statuses: NeedGraphQLReadsPerPass, runs: needsByREST, lost: more})
	})

	t.Run("a pass cut after its first need", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		rig.seen(acme)
		ctx, cancel := context.WithCancel(t.Context())
		rig.step.turnTaken = cancel
		if got := rig.pass(ctx); !slices.Equal(got, []string{strconv.Itoa(firstNeed)}) {
			t.Fatalf("the cut pass read %v, want the first need alone", got)
		}
		rig.step.turnTaken = nil
		applyAnswers(t, rig.jetStream(), rig.pool, 0)
		rig.pass(t.Context())
		check(t, rig, "after the repeated pass", passReads{statuses: 1 + NeedGraphQLReadsPerPass,
			runs: NeedReadsPerPass - NeedGraphQLReadsPerPass, lost: CIRepairReadsPerPass - NeedReadsPerPass})
	})
}

// The needs leave an object to the loss recovery where that will read it, so one pass never asks for it
// twice, and where only that may: a receipt that nothing covers for 12 hours. Four unresolved runs are
// owed. The first has a receipt in the lost range, stored a moment before the run fell due; its read is
// the recovery's, once. The second has a receipt of 13 hours whose copy the stream holds: nobody reads
// it. Controls: the same with a receipt of 11 hours, and a run with no receipt, are read as needs. The
// range is a proven loss in one row, and in the other a purge that no pass has captured. Mutant: the
// exclusion names no lost range (the first run is read twice; fails).
func TestTheNeedsLeaveALostReceiptsObjectToTheRecovery(t *testing.T) {
	t.Parallel()
	for _, purge := range []bool{false, true} {
		t.Run(fmt.Sprintf("purge=%t", purge), func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.step.ReadPace = time.Millisecond
			w := rig.seedNeeds(0, 0)
			if purge {
				w.exec(`with lost as (delete from ci_loss_recovery returning *)
					insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
					select stream_epoch, first_seq, last_seq, earliest_at, observed_at, observed_at, true from lost`)
			}
			now := time.Now().UTC()
			w.unresolvedRun(70000, now)
			for id, hours := range map[int64]int{firstNeed: 13, firstNeed + 1: 11} {
				w.unresolvedRun(id, now.Add(-time.Duration(hours+1)*time.Hour))
				w.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
						stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
					values ('acme/app', 1, $1, 'check_run', $2::bigint, '', 0, 'held-' || $2::bigint, $3, 2, $4, 2, $5)`,
					readerSHA, id, rig.epoch, now.Add(-time.Duration(hours)*time.Hour), cievidence.CopiesStream)
			}
			w.unresolvedRun(firstNeed+2, now.Add(-time.Hour))
			rig.pass(t.Context())
			got := rig.github.reads()
			want := map[string]int{"70000": 1, "90000": 0, "90001": 1, "90002": 1}
			for id, n := range want {
				if got[id] != n {
					t.Errorf("one pass read %s %d times, want %d", id, got[id], n)
				}
			}
			if t.Failed() {
				t.Logf("%s", rig.logs)
			}
		})
	}
}
