//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func partsHead(n int) string { return fmt.Sprintf("%040x", n) }

func partsBlocks(ids ...string) string {
	var blocks strings.Builder
	for _, id := range ids {
		blocks.WriteString(apitest.CheckStatesBlock(id, apitest.CiCheckOrdinary, "The server keeps the rule "+id+" names.") + "\n")
	}
	return blocks.String()
}

func numberedChecks(count int) []string {
	ids := make([]string, count)
	for index := range ids {
		ids[index] = fmt.Sprintf("n%02d", index+1)
	}
	return ids
}

func storeResults(t *testing.T, rig *testserver.CheckStatesRig, checks, verdict, head string) {
	t.Helper()
	rig.Exec(t, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, $3::text,
			case when $3::text = 'fail' then 1 else 0 end, '{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $4::uuid and block_id like $5`,
		rig.Issue, head, verdict, rig.Verification, checks)
}

func newManyHeadsRig(t *testing.T, heads, checks int) *testserver.CheckStatesRig {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, partsBlocks(numberedChecks(checks)...))
	openManyHeads(t, rig, heads)
	return rig
}

func openManyHeads(t *testing.T, rig *testserver.CheckStatesRig, heads int) {
	t.Helper()
	for n := 1; n <= heads; n++ {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+n, partsHead(n), "open", rig.Issue)
		if n%2 == 0 {
			storeResults(t, rig, "n%", "pass", partsHead(n))
		}
	}
}

func newTasksRig(t *testing.T, verification string) (*testserver.CheckStatesRig, func(head int)) {
	t.Helper()
	tasks := testserver.TaskSettlementFixture{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t), Team: uuid.NewString()}
	tasks.ServeRepositoryRead(apitest.CiJobRepository)
	testserver.SetDefaultRepository(t, tasks.Handler, core.LegionProjectOfForTest(tasks.Issue.Key), apitest.CiJobRepository)
	tasks.SetPlan(t, map[string]any{"id": "test", "role": "tester"}, map[string]any{"id": "after", "role": "reviewer", "needs": []string{"test"}})
	callers, err := tasks.Database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	rig := &testserver.CheckStatesRig{Handler: tasks.StepHandler(t), Database: tasks.Database, Served: tasks.Served, Issue: tasks.Issue.Key, Callers: callers}
	rig.Verification = rig.Upload(t, rig.Issue, verification)
	rig.Settler = rig.NewSettler(t, "check states")
	return rig, func(head int) {
		t.Helper()
		pull := 100 + head
		tasks.ServeTaskPullIdentity(apitest.CiJobRepository, pull)
		apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CiJobRepository, pull)
		_, pass := tasks.StartOn(t, "test", apitest.CiJobRepository, pull, partsHead(head))
		tasks.RequireStoredDecision(t, pass().ID, "pass")
		tasks.StartOn(t, "after", apitest.CiJobRepository, pull, partsHead(head))
		testserver.SettleOwed(t, rig)
	}
}

const (
	partsStillEmpty     = 1
	partsFailed         = 2
	partsMadeReady      = 3
	partsReadyBefore    = 4
	partsReadyBeforeToo = 6
	partsBacklog        = 7
	partsLeft           = 8

	partsChangedStates = 141
)

func newChangedSetRig(t *testing.T) *testserver.CheckStatesRig {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, partsBlocks("a01", "removed"))
	settleTheSet(t, rig)
	changeTheSet(t, rig)
	return rig
}

func newChangedSetRigWithTasks(t *testing.T) *testserver.CheckStatesRig {
	t.Helper()
	rig, runTasksAt := newTasksRig(t, partsBlocks("a01", "removed"))
	settleTheSet(t, rig)
	runTasksAt(partsReadyBefore)
	changeTheSet(t, rig)
	return rig
}

func settleTheSet(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	for n := partsStillEmpty; n <= partsLeft; n++ {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+n, partsHead(n), "open", rig.Issue)
	}
	for _, n := range []int{partsMadeReady, partsReadyBefore, partsReadyBeforeToo, partsBacklog, partsLeft} {
		storeResults(t, rig, "a01", "pass", partsHead(n))
	}
	for _, n := range []int{partsReadyBefore, partsReadyBeforeToo} {
		storeResults(t, rig, "removed", "pass", partsHead(n))
	}
	testserver.SettleOwed(t, rig)
}

func changeTheSet(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1 and head_sha = $2 and check_block_id = 'a01'`,
		rig.Issue, partsHead(partsBacklog))
	rig.Exec(t, `update check_state_sets set verification_serial = null where issue_key = $1 and head_sha = $2`,
		rig.Issue, partsHead(partsReadyBeforeToo))

	rig.Upload(t, rig.Issue, partsBlocks(append([]string{"a01"}, numberedChecks(20)...)...))
	storeResults(t, rig, "n%", "fail", partsHead(partsFailed))
	for _, n := range []int{partsMadeReady, partsReadyBefore, partsReadyBeforeToo} {
		storeResults(t, rig, "n%", "pass", partsHead(n))
	}
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+partsLeft, partsHead(partsLeft), "closed", rig.Issue)
}

func startedSettler(t *testing.T, rig *testserver.CheckStatesRig, caller string) *delivery.CheckStatesSettlerForTest {
	t.Helper()
	settler := rig.NewSettler(t, caller)
	if err := delivery.CheckStatesSettlerReadBacklogForTest(settler, poolguard.WithTransactionTracking(t.Context())); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	return settler
}

func addATask(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	rig.Exec(t, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default', 'default')`, rig.Issue)
}

func partsRecord(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	const eventSerial = `(select e.payload->>'serial' from events e
		where e.issue_key = held.issue_key and e.seq = held.event_seq and e.type = 'check.state_changed')`
	var record []string
	for _, read := range []string{
		`select concat_ws(' ', 'event', payload->>'serial', ltrim(payload->>'head', '0'), coalesce(payload->>'check', '(set)'),
			payload->>'check_version', payload->>'state', payload->>'reason', payload->>'ci_case', payload->'roles', payload->'checks',
			payload->'pull_requests', jsonb_array_length(payload->'results'), 'quiet', coalesce(payload->>'quiet', 'false'))
		from events where issue_key = $1 and type = 'check.state_changed' order by id`,
		`select concat_ws(' ', 'state', ltrim(head_sha, '0'), check_block_id, check_version, state, reason, roles, ci_case,
			'serial', ` + eventSerial + `)
		from check_states held where issue_key = $1 order by head_sha, check_block_id`,
		`select concat_ws(' ', 'set', ltrim(head_sha, '0'), checks, pull_requests, 'serial', ` + eventSerial + `,
			'stamp', coalesce(verification_serial::text, 'none'))
		from check_state_sets held where issue_key = $1 order by head_sha`,
		`select concat_ws(' ', 'issue', 'serial', serial, 'stamp', coalesce(verification_serial::text, 'none'),
			'basis owed', basis_owed is not null, 'parent basis owed', parent_verification_owed is not null)
		from check_state_serials where issue_key = $1`,
		`select concat_ws(' ', 'mark', failures, 'due', due_at <= now()) from check_states_owed where issue_key = $1 order by id`,
		`select concat_ws(' ', 'report', summary, task_decision) from workflow_run_reports where issue_key = $1 order by seq`,
		`select 'notices ' || count(*) from events where issue_key = $1 and type = 'message.created'`,
	} {
		rows, err := database.Pool.Query(testwait.Context(t), read, issue)
		if err != nil {
			t.Fatalf("read the record of the settle: %v", err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the record of the settle: %v", err)
		}
		record = append(record, lines...)
	}
	return record
}

func wantSameRecord(t *testing.T, what string, got, want []string) {
	t.Helper()
	missing := slices.DeleteFunc(slices.Clone(want), func(line string) bool { return slices.Contains(got, line) })
	more := slices.DeleteFunc(slices.Clone(got), func(line string) bool { return slices.Contains(want, line) })
	if slices.Equal(got, want) {
		return
	}
	t.Errorf("%s: the settle left %d lines, want the %d of a settle that did not stop\nmissing %d:\n%s\nmore %d:\n%s", what, len(got), len(want),
		len(missing), strings.Join(missing[:min(len(missing), 6)], "\n"), len(more), strings.Join(more[:min(len(more), 6)], "\n"))
}

func mostEventsOfATransaction(t *testing.T, database *store.Store, after int64) int {
	t.Helper()
	var most int
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(max(written), 0) from (
			select count(*) as written from events where id > $1 group by xmin
		) transactions`, after).Scan(&most); err != nil {
		t.Fatalf("read the most events that one transaction wrote: %v", err)
	}
	return most
}

func TestALargeSettleLetsOtherEventsPassBetweenItsParts(t *testing.T) {
	t.Parallel()
	const heads, checks, tested = 25, 20, 2
	for _, row := range []struct {
		name string
		rig  func(t *testing.T) *testserver.CheckStatesRig
		want []string
	}{
		{"without a task", func(t *testing.T) *testserver.CheckStatesRig { return newManyHeadsRig(t, heads, checks) }, []string{"notices 0"}},
		{"with a test that stands and an agent that uses it", func(t *testing.T) *testserver.CheckStatesRig {
			rig, runTasksAt := newTasksRig(t, partsBlocks(numberedChecks(checks)...))
			openManyHeads(t, rig, heads)
			testserver.SettleOwed(t, rig)
			runTasksAt(tested)
			for n := 1; n <= heads; n++ {
				storeResults(t, rig, "n%", "pass", partsHead(n))
			}
			return rig
		}, []string{"report test is done pass", "notices 0"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := row.rig(t)
			hold := newHoldOnce(t)
			(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = hold.Hook
			after := apitest.LastEventID(t, rig.Database)
			settled := make(chan [3]bool, 1)
			go func() {
				ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue)
				settled <- [3]bool{ran, failed, owed}
			}()
			results := func() string {
				return apitest.DispatchRequest(t, rig.Handler, "GET", "/api/v1/issues/"+rig.Issue+"/results", nil, "alice").Body.String()
			}

			var outcome [3]bool
			var between string
			select {
			case outcome = <-settled:
				t.Error("the settle ended before an event of another issue could pass the safe horizon")
			case <-hold.reached:
				apitest.CreateIssue(t, rig.Handler, map[string]any{
					"project": core.LegionProjectOfForTest(rig.Issue), "title": "Another issue", "spec": "A spec\n", "force": true,
				}, "alice")
				other := apitest.LastEventID(t, rig.Database)
				if safe, err := events.NewHorizon(rig.Database.Pool).Await(testwait.Context(t)); err != nil || safe < other {
					t.Errorf("the safe horizon between two parts is %d, %v; want at least %d, the other issue's event", safe, err, other)
				}
				if written := len(apitest.CheckStateEventsAfter(t, rig.Database, after)); written >= heads*checks {
					t.Errorf("the settle had written %d of its %d events when the other issue's event passed, want fewer", written, heads*checks)
				}
				between = results()
				hold.Release()
				outcome = testwait.Receive(t, "the settle to end", settled)
			}
			if outcome != [3]bool{true, false, false} {
				t.Fatalf("the settle answered ran, failed, owed = %v, want one that ran and left nothing", outcome)
			}
			if most := mostEventsOfATransaction(t, rig.Database, after); most > 50 {
				t.Errorf("one transaction of the settle wrote %d events, want at most 50", most)
			}
			if written := len(apitest.CheckStateEventsAfter(t, rig.Database, after)); written != heads*checks {
				t.Errorf("the settle published %d events, want %d", written, heads*checks)
			}
			if ended := results(); between != "" && between != ended {
				t.Errorf("the results of %s between two parts are\n%s\nwant those after the settle\n%s", rig.Issue, between, ended)
			}
			told := slices.DeleteFunc(partsRecord(t, rig.Database, rig.Issue), func(line string) bool {
				return !strings.HasPrefix(line, "report ") && !strings.HasPrefix(line, "notices ")
			})
			if !slices.Equal(told, row.want) {
				t.Errorf("the settle left the reports and notices %q, want %q", told, row.want)
			}
		})
	}
}

func TestASettleThatStopsBetweenPartsEndsAsOneThatDidNot(t *testing.T) {
	t.Parallel()
	prepared := func(t *testing.T, onlyBasisOwed, withTasks bool) *testserver.CheckStatesRig {
		t.Helper()
		newRig := newChangedSetRig
		if withTasks {
			newRig = newChangedSetRigWithTasks
		}
		rig := newRig(t)
		if onlyBasisOwed {
			leaveOnlyBasisOwed(t, rig)
		}
		return rig
	}
	whole := prepared(t, false, false)
	after := apitest.LastEventID(t, whole.Database)
	delivery.CheckStatesSettlerPassForTest(startedSettler(t, whole, "a settler that does not stop"), poolguard.WithTransactionTracking(t.Context()))
	changed := apitest.CheckStateEventsAfter(t, whole.Database, after)
	if len(changed) != partsChangedStates {
		t.Fatalf("the settle that did not stop published %d events, want %d", len(changed), partsChangedStates)
	}
	for _, at := range []struct {
		head  int
		quiet bool
	}{{partsFailed, false}, {partsMadeReady, false}, {partsReadyBefore, true}, {partsReadyBeforeToo, true}, {partsBacklog, true}} {
		for _, event := range eventsAt(changed, apitest.CiJobRepository, partsHead(at.head)) {
			wantQuiet(t, fmt.Sprintf("head %d", at.head), []apitest.CheckStatesEvent{event}, at.quiet)
		}
	}
	setNumbers := fmt.Sprintf("set %d ", partsMadeReady)
	recordOf := func(rig *testserver.CheckStatesRig) []string {
		record := partsRecord(t, rig.Database, rig.Issue)
		for index, line := range record {
			if strings.HasPrefix(line, setNumbers) {
				before, serial, _ := strings.Cut(line, " serial ")
				_, stamp, _ := strings.Cut(serial, " ")
				record[index] = before + " " + stamp
			}
		}
		return record
	}
	wholeRecord := func(onlyBasisOwed, withTasks bool) []string {
		rig := prepared(t, onlyBasisOwed, withTasks)
		delivery.CheckStatesSettlerPassForTest(startedSettler(t, rig, "a settler that does not stop"), poolguard.WithTransactionTracking(t.Context()))
		return recordOf(rig)
	}
	basisAlone, withTasks := wholeRecord(true, false), wholeRecord(false, true)

	for _, row := range []struct {
		name                     string
		parts, events            int
		onlyBasisOwed, withTasks bool
		want                     []string
	}{
		{"inside a head", 1, 50, false, false, recordOf(whole)},
		{"after a head's last state", 2, 100, false, false, recordOf(whole)},
		{"in a settle that only basis_owed owes", 1, 50, true, false, basisAlone},
		{"before the head where a test stands", 1, 40, false, true, withTasks},
		{"after the head where a test stands", 2, 80, false, true, withTasks},
		{"in a settle with tasks that only basis_owed owes", 1, 40, true, true, wholeRecord(true, true)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := prepared(t, row.onlyBasisOwed, row.withTasks)
			owed := func() string {
				t.Helper()
				var basis string
				if err := rig.Database.Pool.QueryRow(testwait.Context(t), `
					select coalesce(basis_owed::text, '') from check_state_serials where issue_key = $1`, rig.Issue).Scan(&basis); err != nil {
					t.Fatalf("read what %s owes: %v", rig.Issue, err)
				}
				return fmt.Sprintf("marks %v, basis_owed %q", markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue)), basis)
			}
			owedBefore := owed()
			if written := len(settleParts(t, rig, startedSettler(t, rig, "a settler that stops"), row.parts)); written != row.events {
				t.Fatalf("the settle that stopped after %d parts published %d events, want %d", row.parts, written, row.events)
			}
			if left := owed(); left != owedBefore {
				t.Errorf("the settle that stopped left %s, want what was owed before it: %s", left, owedBefore)
			}
			for _, gone := range []struct {
				head     int
				check    string
				wantHeld bool
			}{{partsLeft, "a01", !row.withTasks}, {partsLeft, "removed", !row.withTasks}, {partsReadyBeforeToo, "removed", true}} {
				if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, partsHead(gone.head), gone.check); held != gone.wantHeld {
					t.Errorf("the row of %s at head %d is held = %v after the stop, want %v", gone.check, gone.head, held, gone.wantHeld)
				}
			}
			if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, partsHead(partsStillEmpty), "removed"); held {
				t.Errorf("the row of the check that left head %d stayed after the list that does not name it was stored", partsStillEmpty)
			}
			if held := holdsPublishedSet(t, rig.Database, rig.Issue, apitest.CiJobRepository, partsHead(partsLeft)); held == row.withTasks {
				t.Errorf("the set of the head that left is held = %v after the stop, want %v", held, !row.withTasks)
			}

			delivery.CheckStatesSettlerPassForTest(startedSettler(t, rig, "a settler that starts again"), poolguard.WithTransactionTracking(t.Context()))
			wantSameRecord(t, "once it ran again", recordOf(rig), row.want)
		})
	}
}

func removeOwedMarks(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	rig.Exec(t, `delete from check_states_owed where issue_key = $1`, rig.Issue)
	rig.Exec(t, `delete from check_state_pull_scope_owed where issue_key = $1`, rig.Issue)
}

func leaveNothingOwed(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	removeOwedMarks(t, rig)
	rig.Exec(t, `update check_states set event_seq = 1 where issue_key = $1 and event_seq = 0`, rig.Issue)
	rig.Exec(t, `update check_state_sets set verification_serial = 1 where issue_key = $1 and verification_serial is null`, rig.Issue)
	rig.Exec(t, `update check_state_serials set verification_serial = null, basis_owed = null, parent_verification_owed = null where issue_key = $1`, rig.Issue)
	wantOwed(t, rig, "with every cause removed", false)
}

func leaveOnlyBasisOwed(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	leaveNothingOwed(t, rig)
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 2)
	removeOwedMarks(t, rig)
	wantOwed(t, rig, "once version 2 is approved", true)
}

func wantOwed(t *testing.T, rig *testserver.CheckStatesRig, when string, want bool) {
	t.Helper()
	if owed, err := delivery.HoldsCheckStatesToPublishForTest(t.Context(), rig.Database.Pool, rig.Issue); err != nil || owed != want {
		t.Fatalf("%s: a settle of %s is owed = %v, %v; want %v", when, rig.Issue, owed, err, want)
	}
}

func settleParts(t *testing.T, rig *testserver.CheckStatesRig, settler *delivery.CheckStatesSettlerForTest, parts int) []apitest.CheckStatesEvent {
	t.Helper()
	ctx, stop := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
	defer stop()
	(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(settler))) = func(string) {
		if parts--; parts == 0 {
			stop()
		}
	}
	defer func() {
		(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(settler))) = nil
	}()
	before := apitest.LastEventID(t, rig.Database)
	delivery.CheckStatesSettlerSettleForTest(settler, ctx, rig.Issue)
	return apitest.CheckStateEventsAfter(t, rig.Database, before)
}

func settleOnePart(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	written := settleParts(t, rig, startedSettler(t, rig, "a settler that stops after one part"), 1)
	if len(written) != 50 || len(eventsAt(written, apitest.CiJobRepository, partsHead(partsMadeReady))) != 10 {
		t.Fatalf("precondition: the settle that stopped published %v, want 50 events, the last 10 at head %d", apitest.EventLines(written), partsMadeReady)
	}
}

func TestChecksThatChangeBackAfterASettleStoppedInsideAHeadAreSentAgain(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	settleOnePart(t, rig)
	stopped := apitest.LastEventID(t, rig.Database)
	rig.Upload(t, rig.Issue, partsBlocks("a01", "removed"))
	delivery.CheckStatesSettlerPassForTest(startedSettler(t, rig, "the next settler"), poolguard.WithTransactionTracking(t.Context()))
	sent := eventsAt(apitest.CheckStateEventsAfter(t, rig.Database, stopped), apitest.CiJobRepository, partsHead(partsMadeReady))
	if len(sent) == 0 {
		t.Fatalf("the next settle sent nothing at head %d, whose readers hold the list that changed back", partsMadeReady)
	}
	if list := sent[len(sent)-1].Payload.Checks; !delivery.SameStringSetForTest(list, []string{"a01", "removed"}) {
		t.Errorf("the next settle's last event at head %d names the checks %v, want a01 and removed", partsMadeReady, list)
	}
}

func TestAFailingCheckThatComesBackAfterASettleStoppedIsSentAgain(t *testing.T) {
	t.Parallel()
	const inside, finished = 2, 1
	rig := testserver.NewCheckStatesRig(t, partsBlocks("gone", "n01", "n02", "n03"))
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))) = 6
	for head := finished; head <= 3; head++ {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+head, partsHead(head), "open", rig.Issue)
		storeResults(t, rig, "gone", "fail", partsHead(head))
	}
	testserver.SettleOwed(t, rig)

	four := []string{"n01", "n02", "n03", "n04"}
	rig.Upload(t, rig.Issue, partsBlocks(four...))
	for head := finished; head <= 3; head++ {
		storeResults(t, rig, "n%", "pass", partsHead(head))
	}
	first := settleParts(t, rig, rig.Settler, 1)
	if len(eventsAt(first, apitest.CiJobRepository, partsHead(finished))) != 4 || len(eventsAt(first, apitest.CiJobRepository, partsHead(inside))) != 2 {
		t.Fatalf("precondition: the settle that stopped published %v, want head %d whole and 2 states of head %d", apitest.EventLines(first), finished, inside)
	}

	rig.Upload(t, rig.Issue, partsBlocks(append(four, "gone")...))
	published := testserver.SettleOwed(t, rig)
	for _, head := range []int{finished, inside} {
		sent := apitest.EventsOfCheck(published, "gone", partsHead(head))
		apitest.WantEvents(t, fmt.Sprintf("the check that came back at head %d", head), sent, apitest.StateWant{Check: "gone", Head: partsHead(head), State: "no", Reason: "fail"})
		wantQuiet(t, fmt.Sprintf("its failure at head %d", head), sent, false)
	}
}

func TestANewHeadsShorterListIsSentWhileCICannotBeRead(t *testing.T) {
	t.Parallel()
	ci := apitest.CheckStatesBlock("c1", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI runs the unit tests.") + "\n"
	rig := testserver.NewCheckStatesRig(t, ci+partsBlocks("n01", "n02", "n03", "n04"))
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))) = 3
	(*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = unreadCI{Reader: (*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler))}
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 101, partsHead(1), "open", rig.Issue)
	if sent := settleParts(t, rig, rig.Settler, 1); len(sent) != 3 {
		t.Fatalf("precondition: the settle that stopped inside the new head published %v, want 3 states", apitest.EventLines(sent))
	}

	rig.Upload(t, rig.Issue, ci+partsBlocks("n01", "n02", "n03"))
	published := testserver.SettleOwed(t, rig)
	if len(published) == 0 || !delivery.SameStringSetForTest(published[len(published)-1].Payload.Checks, []string{"c1", "n01", "n02", "n03"}) {
		t.Errorf("while CI cannot be read the next settle published %v, want the list without n04", apitest.EventLines(published))
	}
}

func TestAHeadThatBecomesReadyAcrossAStoppedSettleWakesItsFollowers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, partsBlocks("failing", "reworded"))
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))) = 1
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 101, partsHead(1), "open", rig.Issue)
	storeResults(t, rig, "failing", "fail", partsHead(1))
	storeResults(t, rig, "reworded", "pass", partsHead(1))
	testserver.SettleOwed(t, rig)

	added := partsBlocks("added")
	rig.Upload(t, rig.Issue, added+apitest.CheckStatesBlock("reworded", apitest.CiCheckOrdinary, "The server keeps another rule."))
	storeResults(t, rig, "added", "pass", partsHead(1))
	sent := settleParts(t, rig, rig.Settler, 1)
	apitest.WantEvents(t, "the settle that stopped before the reworded check", sent, apitest.StateWant{Check: "added", Head: partsHead(1), State: "yes", Reason: ""})
	rig.Upload(t, rig.Issue, added)
	sent = append(sent, testserver.SettleOwed(t, rig)...)
	if list := sent[len(sent)-1].Payload.Checks; !slices.Equal(list, []string{"added"}) {
		t.Fatalf("precondition: the last event names the checks %v, want the one that passes", list)
	}
	if !slices.ContainsFunc(sent, func(event apitest.CheckStatesEvent) bool { return !event.Payload.Quiet }) {
		t.Errorf("the head became ready, and each of its events is quiet: %v", apitest.EventLines(sent))
	}
}

func TestAListThatNoEventCarriedGoesOutOnceAcrossAStoppedSettle(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, partsBlocks("n01", "n02"))
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))) = 1
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 101, partsHead(1), "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	rig.Exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.Issue)

	storeResults(t, rig, "n%", "pass", partsHead(1))
	apitest.WantEvents(t, "the settle that stopped before n02", settleParts(t, rig, rig.Settler, 1), apitest.StateWant{Check: "n01", Head: partsHead(1), State: "yes", Reason: ""})
	rig.Exec(t, `delete from check_results where check_issue_key = $1 and check_block_id = 'n02'`, rig.Issue)
	rig.Owe(t, rig.Issue)
	if again := testserver.SettleOwed(t, rig); len(again) != 0 {
		t.Errorf("with n02's result taken back, the next settle published %v, want nothing", apitest.EventLines(again))
	}
}

func TestASetWithNoStampThatASettleStoppedInsideOfIsStillOwed(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	after := apitest.LastEventID(t, rig.Database)
	leaveNothingOwed(t, rig)
	rig.Exec(t, `update check_state_sets set verification_serial = null where issue_key = $1 and head_sha = $2`, rig.Issue, partsHead(partsMadeReady))
	settleOnePart(t, rig)
	wantOwed(t, rig, "after a stop inside the head whose set has no stamp", true)
	delivery.CheckStatesSettlerPassForTest(startedSettler(t, rig, "the next settler"), poolguard.WithTransactionTracking(t.Context()))
	wantEachStateOnce(t, rig, after, partsChangedStates-1)
	wantOwed(t, rig, "after the next settle", false)
}

func TestTheRestOfAStoppedSettleIsOwedWhereTheIssueHasNoStamp(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	after := apitest.LastEventID(t, rig.Database)
	leaveNothingOwed(t, rig)
	rig.Exec(t, `update check_state_serials set verification_serial = null where issue_key = $1`, rig.Issue)
	rig.Exec(t, `update check_state_sets set verification_serial = null where issue_key = $1 and head_sha = $2`, rig.Issue, partsHead(partsMadeReady))
	settleParts(t, rig, startedSettler(t, rig, "a settler that stops"), 2)
	wantOwed(t, rig, "after a stop behind the head whose set has no stamp", true)
	delivery.CheckStatesSettlerPassForTest(startedSettler(t, rig, "the next settler"), poolguard.WithTransactionTracking(t.Context()))
	wantEachStateOnce(t, rig, after, partsChangedStates-1)
	wantOwed(t, rig, "after the next settle", false)
}

func wantEachStateOnce(t *testing.T, rig *testserver.CheckStatesRig, after int64, want int) {
	t.Helper()
	times := map[string]int{}
	for _, event := range apitest.CheckStateEventsAfter(t, rig.Database, after) {
		times[event.Check()+"@"+event.Payload.Head]++
	}
	if len(times) != want {
		t.Errorf("after the next settle %d states are published, want %d", len(times), want)
	}
	for state, published := range times {
		if published != 1 {
			t.Errorf("%s was published %d times, want once", state, published)
		}
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Errorf("the next settle left %d marks, want none", left)
	}
}

func TestTheRetryOfASettleThatWaitedCountsFromTheEndOfItsWait(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("c1", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI runs the unit tests."))
	(*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = unreadCI{Reader: (*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler))}
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 101, partsHead(1), "open", rig.Issue)
	ctx := context.Background()
	release := storetest.HoldInTurn(t, rig.Database, store.IssueOwner(rig.Issue))
	settled := make(chan bool, 1)
	go func() {
		ran, failed, _ := delivery.CheckStatesSettlerSettleForTest(rig.Settler, poolguard.WithTransactionTracking(ctx), rig.Issue)
		settled <- ran && !failed
	}()
	if _, early := storetest.AwaitWriterInMemory(t, rig.Database, "the settle", settled); early {
		t.Fatal("the settle ended while a write held the issue")
	}
	freed := testserver.DatabaseNow(t, rig.Database.Pool)
	release()
	if !testwait.Receive(t, "the settle to end once the issue is free", settled) {
		t.Error("the settle did not run to its end")
	}
	apitest.WantRetryDuring(t, apitest.MarksHeld(t, rig.Database, rig.Issue), freed, testserver.DatabaseNow(t, rig.Database.Pool),
		(*core.CheckStatesScheduleRetryForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))))
}

func TestEachPartOfASettleWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	const states = 6
	owned := func(t *testing.T) (*testserver.CheckStatesRig, func(ctx context.Context) error, *delivery.CheckStatesSettlerForTest) {
		rig := newManyHeadsRig(t, 2, 3)
		settler := startedSettler(t, rig, "a settler that waits")
		(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(settler))) = 2
		return rig, func(ctx context.Context) error {
			if ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(settler, poolguard.WithTransactionTracking(ctx), rig.Issue); !ran || failed || owed {
				return fmt.Errorf("the settle answered ran=%v failed=%v owed=%v", ran, failed, owed)
			}
			return nil
		}, settler
	}
	requireOnce := func(t *testing.T, rig *testserver.CheckStatesRig, after int64, published <-chan model.Event) {
		t.Helper()
		wantEachStateOnce(t, rig, after, states)
		if sent := len(published); sent != states {
			t.Errorf("the broker's subscriber holds %d events, want each of the %d states once", sent, states)
		}
	}
	t.Run("the first", func(t *testing.T) {
		t.Parallel()
		rig, settle, _ := owned(t)
		published, unsubscribe := rig.Served.Deps.Events.Subscribe()
		defer unsubscribe()
		after := apitest.LastEventID(t, rig.Database)
		storetest.RequireWaitWithoutConnection(t, rig.Database, store.IssueOwner(rig.Issue), "the settle", settle)
		requireOnce(t, rig, after, published)
	})
	t.Run("a later one", func(t *testing.T) {
		t.Parallel()
		rig, settle, settler := owned(t)
		published, unsubscribe := rig.Served.Deps.Events.Subscribe()
		defer unsubscribe()
		after := apitest.LastEventID(t, rig.Database)
		stored, busy := make(chan struct{}), make(chan struct{})
		parts := 0
		(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(settler))) = func(string) {
			if parts++; parts == 1 {
				close(stored)
				<-busy
			}
		}
		settled := make(chan error, 1)
		go func() { settled <- settle(context.Background()) }()
		testwait.Receive(t, "the settle to store its first part", stored)
		release := storetest.HoldInTurn(t, rig.Database, store.IssueOwner(rig.Issue))
		close(busy)
		testwait.Until(t, "the second part to wait in memory with no connection", func() (string, bool) {
			waiting, connections := rig.Database.Pool.WritersInMemoryForTest(), rig.Database.Pool.Stat().AcquiredConns()
			return fmt.Sprintf("%d writers wait in memory, and the holder and others use %d connections", waiting, connections),
				waiting == 1 && connections == 1
		})
		if sent := len(published); sent != (*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(settler))) {
			t.Errorf("the settle published %d events before its second part, want the %d of the first", sent, (*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(settler))))
		}
		release()
		if err := testwait.Receive(t, "the settle to end once the issue is free", settled); err != nil {
			t.Fatal(err)
		}
		requireOnce(t, rig, after, published)
	})
}

func TestOnlyTheFirstRoundOfASettleLetsWritesGoFirst(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, partsBlocks("a01"))
	requireWritesGoFirstOnce(t, rig, rig.FileIssue(t, "Another issue"), 3, 3)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestASettleThatAnInstallRepeatsLetsWritesGoFirstOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewCheckStatesRig(t, partsBlocks("a01"))
	another := rig.FileIssue(t, "Another issue")
	testserver.AwaitSettledDocuments(t, rig.Database)
	apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	requireWritesGoFirstOnce(t, rig, another, 1, 2)
}

func requireWritesGoFirstOnce(t *testing.T, rig *testserver.CheckStatesRig, another string, rounds, runs int) {
	t.Helper()
	settler := startedSettler(t, rig, "a settler whose issue is never free")
	(*core.CheckStatesScheduleRoundsForTest(delivery.CheckStatesSettlerScheduleForTest(settler))) = rounds
	ctx := poolguard.WithTransactionTracking(t.Context())
	computed, publish := make(chan struct{}), make(chan struct{})
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(settler))) = func(issue string) {
		if issue != rig.Issue {
			return
		}
		select {
		case computed <- struct{}{}:
		case <-ctx.Done():
		}
		select {
		case <-publish:
		case <-ctx.Done():
		}
	}
	rig.Owe(t, rig.Issue)
	rig.Owe(t, another)
	awaitInMemory := func(what string, want int) {
		t.Helper()
		testwait.Until(t, what, func() (int, bool) {
			waiting := rig.Database.Pool.WritersInMemoryForTest()
			return waiting, waiting == want
		})
	}
	passed := make(chan time.Time, 1)
	go func() { passed <- delivery.CheckStatesSettlerPassForTest(settler, ctx) }()
	var letGoFirst []int
	for run := 1; run <= runs; run++ {
		testwait.Receive(t, fmt.Sprintf("run %d to compute", run), computed)
		release := storetest.HoldInTurn(t, rig.Database, store.IssueOwner(rig.Issue))
		rig.Owe(t, rig.Issue)
		publish <- struct{}{}
		awaitInMemory(fmt.Sprintf("run %d to wait for its issue", run), 1)
		found := make(chan int, 1)
		go func() {
			var marks int
			write := poolguard.WithTransactionTracking(testwait.Context(t))
			tx, err := rig.Database.Pool.BeginInTurn(store.WithTurnRequest(write), func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwnerAndRead(ctx, tx, store.IssueOwner(rig.Issue), `select count(*) from check_states_owed where issue_key = $1`, []any{rig.Issue}, &marks)
			})
			if err == nil {
				err = tx.Rollback(write)
			}
			if err != nil {
				t.Errorf("the later write of run %d: %v", run, err)
			}
			found <- marks
		}()
		awaitInMemory(fmt.Sprintf("the later write of run %d", run), 2)
		release()
		if marks := testwait.Receive(t, fmt.Sprintf("the later write of run %d", run), found); marks > 1 {
			letGoFirst = append(letGoFirst, run)
		}
	}
	testwait.Receive(t, "the pass to end", passed)
	if !slices.Equal(letGoFirst, []int{1}) {
		t.Errorf("the settle let a later write go first in the runs %v, want in the first alone", letGoFirst)
	}
	if left := apitest.MarksHeld(t, rig.Database, rig.Issue); len(left) != 1 {
		t.Errorf("%d marks of the busy issue are left after its %d runs, want the last one alone", len(left), runs)
	}
	if left := apitest.MarksHeld(t, rig.Database, another); len(left) != 0 {
		t.Errorf("%d marks of the other issue are left after the pass, want none", len(left))
	}
}

// TestASettleStopsOnceItLostItsLeaseOrItsSerialMoved: a settle that is disturbed between two parts stops with
// its first part published, and the next one publishes each state that is left once. Where the issue got its
// first task, the next settle also sends a quiet event with no state for each head that the first part told,
// since the tasks have not seen those heads under their new scope. Only a settler writes the serial, and one
// that lost its lease is refused before the serial is read, so the serial's row is for a server of a release
// whose settler does not fence its writes, which runs beside this one during a deploy.
func TestASettleStopsOnceItLostItsLeaseOrItsSerialMoved(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		hasATask    bool
		part        int
		scopeEvents int
		disturb     func(t *testing.T, rig *testserver.CheckStatesRig)
	}{
		{"another process took its lease", false, 50, 0, func(t *testing.T, rig *testserver.CheckStatesRig) {
			lease := delivery.CheckStatesLeasePrefixForTest + rig.Issue
			dutytest.LoseLease(t, rig.Database.Pool, lease)
			if !duty.ExclusiveFenced(t.Context(), nil, delivery.CheckStatesSettlerLeasesForTest(rig.NewSettler(t, "the lease's next holder")), lease, time.Time{}, 0, func(context.Context) {}) {
				t.Fatalf("no other process could take the lease of %s", rig.Issue)
			}
		}},
		{"another settle moved the serial", false, 50, 0, func(t *testing.T, rig *testserver.CheckStatesRig) {
			rig.Exec(t, `update check_state_serials set serial = serial + 1 where issue_key = $1`, rig.Issue)
		}},
		{"the issue's first task was added", false, 50, 3, addATask},
		{"the issue's last task was removed", true, 40, 0, func(t *testing.T, rig *testserver.CheckStatesRig) {
			rig.Exec(t, `delete from workflow_task_slots where issue_key = $1`, rig.Issue)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChangedSetRig(t)
			if row.hasATask {
				addATask(t, rig)
			}
			settler := startedSettler(t, rig, "a settler that is disturbed")
			parts := 0
			(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(settler))) = func(string) {
				if parts++; parts == 1 {
					row.disturb(t, rig)
				}
			}
			published, unsubscribe := api.ServerDepsForTest(rig.Served).Events.Subscribe()
			defer unsubscribe()
			marks, after := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue)), apitest.LastEventID(t, rig.Database)
			if _, failed, _ := delivery.CheckStatesSettlerSettleForTest(settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue); !failed {
				t.Error("the disturbed settle answered no failure, want one that says that it stopped")
			}
			if written := len(apitest.CheckStateEventsAfter(t, rig.Database, after)); written != row.part {
				t.Errorf("the disturbed settle published %d events, want the %d of its first part", written, row.part)
			}
			if sent := len(published); sent != row.part {
				t.Errorf("the broker's subscriber holds %d events, want the %d of the part that committed", sent, row.part)
			}
			if left := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue)); !slices.Equal(left, marks) {
				t.Errorf("the disturbed settle left the marks %v, want %v", left, marks)
			}

			delivery.CheckStatesSettlerPassForTest(startedSettler(t, rig, "the next settler"), poolguard.WithTransactionTracking(t.Context()))
			wantEachStateOnce(t, rig, after, partsChangedStates+row.scopeEvents)
		})
	}
}

func TestHeadsWhoseScopeAloneChangesAreToldInParts(t *testing.T) {
	t.Parallel()
	const heads, part = 10, 4
	rig := newManyHeadsRig(t, heads, 1)
	testserver.SettleOwed(t, rig)
	addATask(t, rig)
	rig.Exec(t, `select check_scope_owe_issue($1)`, rig.Issue)
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))) = part
	after := apitest.LastEventID(t, rig.Database)
	settleBy(t, rig, rig.Settler)
	if most := mostEventsOfATransaction(t, rig.Database, after); most > part {
		t.Errorf("one transaction of the settle wrote %d events, want at most %d", most, part)
	}
	wantEachStateOnce(t, rig, after, heads)
}

func TestAWriteBetweenTwoPartsIsPublishedInTheNextRound(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	head := partsHead(partsReadyBeforeToo)
	parts := 0
	(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) {
		if parts++; parts == 1 {
			testserver.EachHeadResult(t, rig.Handler, rig.Issue, "n05", "tester", "fail", head)
		}
	}
	published := apitest.EventsOfCheck(settleBy(t, rig, rig.Settler), "n05", head)
	apitest.WantEvents(t, "n05, whose fail came after the settle computed its pass", published,
		apitest.StateWant{Check: "n05", Head: head, State: "yes", Reason: ""}, apitest.StateWant{Check: "n05", Head: head, State: "unknown", Reason: "pass_and_fail"})
	wantPublishedIsComputed(t, "after the next round", rig, "n05", head)
}

func TestARowRefusedForGoodInALaterPartLeavesThePartsBeforeItPublished(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	rig.Exec(t, `
		create function refuse_check_state() returns trigger language plpgsql as $$
		begin
			raise exception 'refused by the test' using errcode = 'check_violation';
		end $$`)
	rig.Exec(t, fmt.Sprintf(`create trigger refuse_check_state before insert on check_states
		for each row when (new.check_block_id = 'n05' and new.head_sha = '%s') execute function refuse_check_state()`, partsHead(partsReadyBefore)))
	tracked := poolguard.WithTransactionTracking(t.Context())
	started := func(caller string) (*delivery.CheckStatesSettlerForTest, *int) {
		settler, computed := startedSettler(t, rig, caller), new(int)
		(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(settler))) = func(string) { *computed++ }
		return settler, computed
	}
	after := apitest.LastEventID(t, rig.Database)
	wantFirstPartAlone := func(when string) {
		t.Helper()
		if written := len(apitest.CheckStateEventsAfter(t, rig.Database, after)); written != 50 {
			t.Fatalf("%s: %d events are published, want the 50 of the part before the refused row's", when, written)
		}
		if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
			t.Fatalf("%s: %d marks are left, want none", when, left)
		}
	}

	first, firstComputed := started("a settler that is refused")
	if ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(first, tracked, rig.Issue); !ran || failed || owed {
		t.Fatalf("the refused settle answered ran=%v failed=%v owed=%v, want ran, no failure and nothing owed", ran, failed, owed)
	}
	wantFirstPartAlone("after the refused settle")
	second, secondComputed := started("a settler that starts later")
	for range 2 {
		delivery.CheckStatesSettlerPassForTest(first, tracked)
		delivery.CheckStatesSettlerPassForTest(second, tracked)
	}
	wantFirstPartAlone("after two passes of each settler")
	if *firstComputed != 1 || *secondComputed != 1 {
		t.Errorf("the refused issue was settled %d times by the first settler and %d by the second, want once by each", *firstComputed, *secondComputed)
	}

	rig.Exec(t, `drop trigger refuse_check_state on check_states`)
	rig.Owe(t, rig.Issue)
	delivery.CheckStatesSettlerPassForTest(first, tracked)
	wantEachStateOnce(t, rig, after, partsChangedStates)
	if owed, err := delivery.HoldsCheckStatesToPublishForTest(t.Context(), rig.Database.Pool, rig.Issue); err != nil || owed {
		t.Errorf("once Postgres takes the row the issue still has states to publish = %v, %v; want none", owed, err)
	}
}

func TestASettleInPartsKeepsTheStatesOfAHeadWhoseCIReadFailed(t *testing.T) {
	t.Parallel()
	const heads, checks, readRerun, unread = 4, 20, 2, 3
	jobs := []struct{ check, job string }{{"c1", apitest.CheckStatesJob}, {"c2", "acme-lint"}}
	var ciBlocks strings.Builder
	for _, ci := range jobs {
		ciBlocks.WriteString(apitest.CheckStatesBlock(ci.check, apitest.CiCheckOrdinary+` ci_check="`+ci.job+`"`, "CI runs "+ci.job+".") + "\n")
	}
	rig := testserver.NewCheckStatesRig(t, ciBlocks.String())
	for n := 1; n <= heads; n++ {
		for index, ci := range jobs {
			rig.Ci.Webhook(apitest.CiJobRepository, partsHead(n), ci.job, int64(900+10*n+index), "completed", "success", apitest.CiRunCompletedAt)
		}
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+n, partsHead(n), "open", rig.Issue)
	}
	if baseline := testserver.SettleOwed(t, rig); len(baseline) != heads*len(jobs) {
		t.Fatalf("the settle before the change published %v, want the success of %d jobs at %d heads", apitest.EventLines(baseline), len(jobs), heads)
	}
	keptBefore := storedSeqs(t, rig, partsHead(unread))

	rig.Upload(t, rig.Issue, ciBlocks.String()+partsBlocks(numberedChecks(checks)...))
	var changed []apitest.StateWant
	for n := 1; n <= heads; n++ {
		storeResults(t, rig, "n%", "fail", partsHead(n))
		for _, check := range numberedChecks(checks) {
			changed = append(changed, apitest.StateWant{Check: check, Head: partsHead(n), State: "no", Reason: "fail"})
		}
	}
	rerunAt := apitest.CiTime(t, apitest.CiRunCompletedAt).Add(5 * time.Minute).Format(time.RFC3339)
	for _, n := range []int{readRerun, unread} {
		rig.Ci.Webhook(apitest.CiJobRepository, partsHead(n), apitest.CheckStatesJob, int64(1900+n), "completed", "failure", rerunAt)
	}
	changed = append(changed, apitest.StateWant{Check: "c1", Head: partsHead(readRerun), State: "no", Reason: "fail"})

	evidence := (*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler))
	(*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = unreadCI{Reader: evidence, head: partsHead(unread)}
	marks, after := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue)), apitest.LastEventID(t, rig.Database)
	parts := 0
	(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) {
		parts++
		if held := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue)); !slices.Equal(held, marks) {
			t.Errorf("before the last part the marks are %v, want %v and no retry mark", held, marks)
		}
	}
	began := testserver.DatabaseNow(t, rig.Database.Pool)
	published := testserver.SettleOwed(t, rig)
	ended := testserver.DatabaseNow(t, rig.Database.Pool)
	(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = nil
	wantEventSet(t, "while one head's CI is not read", published, changed...)
	if most := mostEventsOfATransaction(t, rig.Database, after); parts != 1 || most != 50 {
		t.Errorf("the settle committed %d parts before its last and at most %d events in one, want 1 and 50", parts, most)
	}
	keptAfter := storedSeqs(t, rig, partsHead(unread))
	for _, ci := range jobs {
		row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, partsHead(unread), ci.check)
		if !held || row.State != "yes" || keptAfter[ci.check] != keptBefore[ci.check] {
			t.Errorf("%s at the head whose CI was not read is %+v (held %v) from event %d, want its pass from event %d",
				ci.check, row, held, keptAfter[ci.check], keptBefore[ci.check])
		}
	}
	retry := apitest.MarksHeld(t, rig.Database, rig.Issue)
	apitest.WantRetryDuring(t, retry, began, ended, (*core.CheckStatesScheduleRetryForTest(delivery.CheckStatesSettlerScheduleForTest(rig.Settler))))

	(*delivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = evidence
	rig.Exec(t, `update check_states_owed set due_at = now() where id = $1`, retry[0].Id)
	apitest.WantEvents(t, "once the head's CI is read", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "c1", Head: partsHead(unread), State: "no", Reason: "fail"})
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Errorf("the settle after the recovery left %d marks, want none", left)
	}
}

func TestTheRowsOfWhatLeftAnIssueGoInOneStatementOfEachTable(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	for n := 1; n <= 4; n++ {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+n, partsHead(n), "open", rig.Issue)
	}
	testserver.SettleOwed(t, rig)
	for n := 2; n <= 4; n++ {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+n, partsHead(n), "closed", rig.Issue)
	}
	settler, statements := rig.CountedSettler(t, "a counted settle")
	since := statements.Mark()
	if events := settleBy(t, rig, settler); len(events) != 0 {
		t.Fatalf("three heads that left published %v, want nothing", apitest.EventLines(events))
	}
	if heads := apitest.PublishedHeads(t, rig.Database, rig.Issue); !slices.Equal(heads, []string{apitest.CiJobRepository + "@" + partsHead(1)}) {
		t.Errorf("the published heads are %v, want the one that stayed", heads)
	}
	for n := 2; n <= 4; n++ {
		wantNoStateAt(t, "a head that left", rig.Database, rig.Issue, apitest.CiJobRepository, partsHead(n), "k1", "k2")
	}
	for _, table := range []string{"check_states", "check_state_sets"} {
		if sent := statements.Count(since, "delete from "+table+" ", rig.Issue); sent != 1 {
			t.Errorf("the settle sent %d deletes of %s, want one for all three heads", sent, table)
		}
	}
}

//nolint:paralleltest // logtest.SetDefault changes the process's default logger
func TestASettleLogsHowLongItHeldTheLogAndWhyItsCIReadFailed(t *testing.T) {
	var lines logtest.Recorder
	logtest.SetDefault(t, &lines)
	const heads = 26
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	for n := 1; n <= heads; n++ {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+n, partsHead(n), "open", rig.Issue)
	}
	api.ServerDepsForTest(rig.Served).CIEvidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
	published := settleBy(t, rig, rig.NewSettler(t, "a settler with no CI record"))

	attrsOf := func(message string) map[string]slog.Value {
		attrs := map[string]slog.Value{}
		for _, record := range lines.Records() {
			if record.Message == message {
				record.Attrs(func(attr slog.Attr) bool {
					attrs[attr.Key] = attr.Value
					return true
				})
			}
		}
		return attrs
	}
	settled, unread := attrsOf("dispatch: check states settled"), attrsOf("dispatch: check states CI read failed")
	for _, want := range []struct {
		field string
		value int64
	}{{"events", int64(len(published))}, {"heads", heads}, {"parts", 2}} {
		if got, held := settled[want.field]; !held || got.Int64() != want.value {
			t.Errorf("the settle's line says %s=%v, want %d", want.field, got, want.value)
		}
	}
	longest := settled["longest_transaction"]
	if longest.Kind() != slog.KindDuration || longest.Duration() <= 0 || longest.Duration() > time.Hour {
		t.Errorf("the settle's line says longest_transaction=%v, want how long its longest transaction took", longest)
	}
	t.Logf("the longest transaction of a settle of %d events took %v", len(published), longest)
	if failure := unread["error"].String(); !strings.Contains(failure, "the CI record's tables do not answer") {
		t.Errorf("the settle's warning says error=%q, want the error of the failed read", failure)
	}
}
