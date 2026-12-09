package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seedCatchUpAsk writes project, its issue <project>-1 and an open ask on that issue as the release
// before writes them (seedUnmarkedAsk), then runs the boot step's backfill
// (graphcensus.BackfillAsks), which writes the ask's node and marks its row, as it marks every row
// that release wrote. It answers the ask's id and its issue.
func seedCatchUpAsk(t *testing.T, database *store.Store, project string) (string, string) {
	t.Helper()
	ask, issue := seedUnmarkedAsk(t, database, project)
	if _, err := graphcensus.BackfillAsks(context.Background(), database); err != nil {
		t.Fatalf("state the ask of %s on its node: %v", issue, err)
	}
	if !askMarked(t, database, ask) {
		t.Fatalf("the ask of %s names no node, want the backfill to have marked it", issue)
	}
	return ask, issue
}

// asThePreviousBuild runs write as a write of the release before on issue's ask: under the
// issue's owner lock, with the event write answers appended through the broker, which takes the
// issue's row in that append, and nothing stated on the store, which that release's writers do not
// know. It answers the event's id.
func asThePreviousBuild(t *testing.T, database *store.Store, issue string, write func(ctx context.Context, tx pgx.Tx) (model.Event, error)) int64 {
	t.Helper()
	return commitAsThePreviousBuild(t, beginAsThePreviousBuild(t, database, issue), issue, write)
}

// beginAsThePreviousBuild opens a write of the release before on issue and takes the issue's
// owner lock, as that release's writers of an ask take it first (store.LockOwner: the release
// before serialises an owner's writers on that lock and takes the issue's row only in its event's
// append); commitAsThePreviousBuild writes in it and commits.
func beginAsThePreviousBuild(t *testing.T, database *store.Store, issue string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the previous build's write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		t.Fatalf("take issue %s's owner lock: %v", issue, err)
	}
	return tx
}

// commitAsThePreviousBuild runs write in tx, a write beginAsThePreviousBuild opened on issue,
// appends the event write answers through the broker and commits, and answers the event's id.
func commitAsThePreviousBuild(t *testing.T, tx pgx.Tx, issue string, write func(ctx context.Context, tx pgx.Tx) (model.Event, error)) int64 {
	t.Helper()
	ctx := context.Background()
	event, err := write(ctx, tx)
	if err != nil {
		t.Fatalf("write as the previous build: %v", err)
	}
	event.IssueKey = &issue
	appended, err := events.NewBroker().Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append the previous build's %s: %v", event.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the previous build's write: %v", err)
	}
	return appended.ID
}

// answerAsThePreviousBuild answers ask on issue as the answer route of the release before does:
// the asks row and its ask.answered, and nothing on the node.
func answerAsThePreviousBuild(t *testing.T, database *store.Store, issue, ask, selected string) int64 {
	t.Helper()
	return asThePreviousBuild(t, database, issue, previousBuildAnswer(ask, selected))
}

// previousBuildAnswer is the write of the release before's answer route that answers ask with
// selected, a first answer or a change to the one it holds.
func previousBuildAnswer(ask, selected string) func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
	return func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		answer, err := json.Marshal(model.AskAnswer{User: catchUpAlice.ID, Selected: []string{selected}, At: time.Now().UTC()})
		if err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `update asks set state = 'answered', answer = $2 where id = $1::uuid`, ask, answer); err != nil {
			return model.Event{}, err
		}
		answered, err := ScanAsk(tx.QueryRow(ctx, `select `+AskColumns+` from asks a where a.id = $1::uuid`, ask))
		if err != nil {
			return model.Event{}, err
		}
		return model.Event{Type: "ask.answered", Actor: catchUpAlice, Payload: model.AskAnsweredEventPayload{
			AskEventPayload: model.NewAskEventPayload(answered, model.ReferenceChanges{}, ""),
		}}, nil
	}
}

// followAsThePreviousBuild puts catchUpSession on ask as the follow route of the release before
// does: the follower row and its ask.follower_added, and nothing on the node.
func followAsThePreviousBuild(t *testing.T, database *store.Store, issue, ask string) int64 {
	t.Helper()
	return asThePreviousBuild(t, database, issue, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if _, err := tx.Exec(ctx, `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, ask, catchUpSession); err != nil {
			return model.Event{}, err
		}
		return model.Event{Type: "ask.follower_added", Actor: catchUpAlice, Payload: model.AskFollowerEventPayload{
			AskID: ask, SessionID: catchUpSession, By: catchUpAlice,
		}}, nil
	})
}

// retractAsThisBuild retracts ask on issue as this build's settlement retracts an ask whose block
// left its document: through the one writer of an ask's answer state (asks.Settle), resolved with
// no answer, its facts stated under the ask.resolved that records it. It answers that event's id.
func retractAsThisBuild(t *testing.T, database *store.Store, issue, ask string) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin this build's retraction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from issues where key = $1 for no key update`, issue); err != nil {
		t.Fatalf("take issue %s's row: %v", issue, err)
	}
	resolution := model.AskResolution{Kind: "retracted", Reason: SettlementRetractionReason + " 2", Actor: SettlementActor, At: time.Now().UTC()}
	var held graphstore.Uncaused
	change := asks.Recorded(asks.StateResolved, nil, &resolution)
	change.Who, change.At, change.Held = SettlementActor, resolution.At, &held
	if _, err := asks.Settle(ctx, tx, ask, change); err != nil {
		t.Fatalf("retract ask %s: %v", ask, err)
	}
	retracted, err := ScanAsk(tx.QueryRow(ctx, `select `+AskColumns+` from asks a where a.id = $1::uuid`, ask))
	if err != nil {
		t.Fatalf("read the retracted ask: %v", err)
	}
	appended, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &issue, Type: "ask.resolved", Actor: SettlementActor,
		Payload: model.NewAskEventPayload(retracted, model.ReferenceChanges{}, ""),
	})
	if err != nil {
		t.Fatalf("append the ask.resolved: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, held, appended.ID); err != nil {
		t.Fatalf("state the retraction under its event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit this build's retraction: %v", err)
	}
	return appended.ID
}

// newestAnswerState is the newest answer_state value ask's node holds and the event it is stated
// under, empty and 0 where it holds none.
func newestAnswerState(t *testing.T, database *store.Store, ask string) (string, int64) {
	t.Helper()
	var state string
	var event int64
	err := database.Pool.QueryRow(context.Background(), `
		select to_id, source_event from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4
		order by seq desc limit 1
	`, graphstore.KindAsk, ask, graphstore.TupleAnswerState, graphstore.KindValue).Scan(&state, &event)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0
	}
	if err != nil {
		t.Fatalf("read the answer state of ask %s's node: %v", ask, err)
	}
	return state, event
}

// backendOf is the backend process id of a one-connection store's connection (storetest.
// SingleConnection), which every statement of a run on it goes through.
func backendOf(t *testing.T, runner *store.Store) uint32 {
	t.Helper()
	var pid uint32
	if err := runner.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the run's backend: %v", err)
	}
	return pid
}

// startCatchUp runs one pass of step's catch-up off the test's goroutine and answers the channel
// its answer arrives on: its error, or one naming the ask that failed.
func startCatchUp(step *DecisionStep) <-chan error {
	done := make(chan error, 1)
	go func() {
		failed, err := step.catchUp(context.Background())
		if err == nil && failed {
			err = errors.New("the catch-up failed on an ask")
		}
		done <- err
	}()
	return done
}

// The catch-up takes the store's lock order (api/inbox_read.go's markInboxReadThreads) over the ask
// it states an event on: the ask's owner lock, its issue's, before the ask's row, as every writer
// of an answer takes them, and then the nodes and tuples asks.Settle writes. A catch-up that locked
// the ask's row first could hold it while it waited for a node a settlement of the issue held, and
// that settlement, holding the issue, waits for the ask's row.
//
// The previous build answers an ask this build marked, and the issue's owner lock and the ask's row
// are each held in a transaction of its own while one pass of the real catch-up runs on a
// connection of its own (lockstep.Follow): the pass must queue behind the issue before the ask, and
// never behind the project's row, since it appends no event. The ask's node then holds the answer
// under that build's ask.answered, so the run followed is the one that committed.
func TestTheCatchUpTakesTheAsksOwnerRowBeforeItsRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ask, issue := seedCatchUpAsk(t, database, "CATCH")
	answered := answerAsThePreviousBuild(t, database, issue, ask, "Ship")
	runner := storetest.SingleConnection(t, database)
	step := NewDecisionStep(runner, catchUpCommit, nil)
	pid := backendOf(t, runner)

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue " + issue + "'s owner lock", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: issue,
		Statement: lockstep.OwnerLockStatement,
		Unlocked:  []string{"asks", "graph_nodes", "graph_tuples"},
	}, store.IssueOwner(issue))
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the ask's row", Step: lockstep.StepHeld, Taken: true,
		Statement: "select node_kind is not null, coalesce(issue_key, ''), coalesce(artifact_id::text, '') from asks",
		Unlocked:  []string{"graph_nodes", "graph_tuples"},
	}, `select 1 from asks where id = $1::uuid for update`, ask)
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CATCH's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for no key update`, "CATCH")

	lockstep.Follow(t, database, "the catch-up", pid, startCatchUp(step), []*lockstep.Hold{owner, row, project})

	if state, event := newestAnswerState(t, database, ask); state != asks.StateAnswered || event != answered {
		t.Errorf("the ask's node holds answer_state %q under event %d, want answered under the previous build's ask.answered %d: the run followed is not one that committed",
			state, event, answered)
	}
}

// A catch-up pass reads an ask's events before it takes any lock, so the previous build can commit
// a newer write on the ask in between: that write holds the ask's issue, which the pass waits for.
// The pass then states the newer write too, read under its locks, so the row it writes and the
// node it states are the newer write's, and never the older event's written over it.
//
// The previous build answers an ask this build marked, Ship. A transaction of the test's own then
// opens the previous build's change of that answer and takes the ask's issue, and one pass of the
// real catch-up runs on a connection of its own: it reads the window, Ship among it, and queues
// behind the issue. The previous build changes the answer to Hold under its own ask.answered and
// commits, and the pass goes on. The ask's row and its node then both hold Hold, the node's
// answer_state under that newer ask.answered.
func TestTheCatchUpStatesAWriteCommittedBetweenItsReadAndItsLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	ask, issue := seedCatchUpAsk(t, database, "GAP")
	answerAsThePreviousBuild(t, database, issue, ask, "Ship")
	runner := storetest.SingleConnection(t, database)
	step := NewDecisionStep(runner, catchUpCommit, nil)
	pid := backendOf(t, runner)

	change := beginAsThePreviousBuild(t, database, issue)
	done := startCatchUp(step)
	if failed, answered := storetest.WaitForQueuedBehind(t, change, pid, done); answered {
		t.Fatalf("the pass answered (%v) without waiting on the issue the previous build's change holds", failed)
	}
	changed := commitAsThePreviousBuild(t, change, issue, previousBuildAnswer(ask, "Hold"))
	if err := <-done; err != nil {
		t.Fatalf("run the pass: %v", err)
	}

	if state, event := newestAnswerState(t, database, ask); state != asks.StateAnswered || event != changed {
		t.Errorf("the ask's node holds answer_state %q under event %d, want answered under the previous build's newer ask.answered %d",
			state, event, changed)
	}
	var row, node string
	if err := database.Pool.QueryRow(ctx, `
		select k.answer->>'selected',
		       coalesce((select t.to_id from graph_tuples t
		                 where t.from_kind = $2 and t.from_id = k.id::text and t.kind = $3 and t.to_kind = $4
		                 order by t.seq desc limit 1), '')
		from asks k where k.id = $1::uuid
	`, ask, graphstore.KindAsk, graphstore.TupleSelected, graphstore.KindValue).Scan(&row, &node); err != nil {
		t.Fatalf("read the ask's selection on its row and its node: %v", err)
	}
	if want := asks.SelectedValue([]string{"Hold"}); row != want || node != want {
		t.Errorf("the ask's row selects %s and its node %s, want both the newer write's %s", row, node, want)
	}
}

// failFirstAskWrite is a trigger of the test's own that fails the first write of an asks row once
// it is installed and lets every later one through: a sequence moves whatever the transaction that
// draws from it does, so the failure does not come back when that transaction rolls back.
const failFirstAskWrite = `
	create sequence fail_first_ask_write;
	create function fail_first_ask_write() returns trigger language plpgsql as $$
	begin
		if nextval('fail_first_ask_write') = 1 then
			raise exception 'the first write of an asks row fails';
		end if;
		return new;
	end $$;
	create trigger fail_first_ask_write before update on asks
		for each row execute function fail_first_ask_write();`

// A catch-up whose apply fails on the final pass - the first tick that finds the fleet one build,
// after which no other build's write is left to catch up - is applied on the next tick: the failure
// keeps the pass owed, as every failure of a pass does, so the previous build's answer reaches the
// ask's node once the write that failed goes through.
//
// The previous build answers an ask this build marked. No process is registered, so the step's
// first tick is its final pass, and its one write of the asks row (asks.Settle) fails once. The
// node holds no answer state under that build's ask.answered after that tick, and holds the answer
// under it after the next.
func TestACatchUpWhoseApplyFailsOnTheFinalPassIsAppliedOnTheNextTick(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	ask, issue := seedCatchUpAsk(t, database, "FINAL")
	answered := answerAsThePreviousBuild(t, database, issue, ask, "Ship")
	if _, err := database.Pool.Exec(ctx, failFirstAskWrite); err != nil {
		t.Fatalf("install the trigger that fails the first write of an asks row: %v", err)
	}
	step := NewDecisionStep(database, catchUpCommit, nil)

	if err := step.Tick(ctx); err != nil {
		t.Fatalf("run the final pass: %v", err)
	}
	if state, event := newestAnswerState(t, database, ask); event == answered {
		t.Fatalf("the ask's node holds answer_state %q under the previous build's ask.answered %d after the tick whose write failed, want the failure to have rolled it back",
			state, answered)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("run the tick after the final pass: %v", err)
	}
	if state, event := newestAnswerState(t, database, ask); state != asks.StateAnswered || event != answered {
		t.Errorf("the ask's node holds answer_state %q under event %d after the next tick, want answered under the previous build's ask.answered %d",
			state, event, answered)
	}
}

// A catch-up pass never reads again an event a pass before it read, where no ask failed on that
// pass: an event that needs nothing states nothing, so no tuple ever names it, and a pass that read
// the window from where it opens would take its ask's row again on every tick. The step's
// high-water mark is what it read instead, and a later event is read all the same.
//
// Two events of the previous build need nothing: its answer of an ask this build's settlement
// retracted after it, which is older than the node's newest answer_state, and its follow of another
// ask, whose row the backfill already stated. The first pass reads both and states nothing. Each
// ask's row is then held in a transaction of its own, and the second pass must answer without
// queueing behind either. The previous build then answers the second ask, and the third pass
// states that answer.
func TestACatchUpPassNeverReadsAgainAnEventAPassBeforeItRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	retracted, retractedIssue := seedCatchUpAsk(t, database, "SKIP")
	answerAsThePreviousBuild(t, database, retractedIssue, retracted, "Ship")
	retraction := retractAsThisBuild(t, database, retractedIssue, retracted)
	followed, followedIssue := seedCatchUpAsk(t, database, "FOLLOW")
	followAsThePreviousBuild(t, database, followedIssue, followed)
	if _, err := graphcensus.BackfillAsks(ctx, database); err != nil {
		t.Fatalf("state the previous build's follower row: %v", err)
	}
	runner := storetest.SingleConnection(t, database)
	step := NewDecisionStep(runner, catchUpCommit, nil)
	pid := backendOf(t, runner)

	if err := <-startCatchUp(step); err != nil {
		t.Fatalf("run the first pass: %v", err)
	}
	if state, event := newestAnswerState(t, database, retracted); state != asks.StateResolved || event != retraction {
		t.Fatalf("the retracted ask's node holds answer_state %q under event %d after the first pass, want resolved under this build's ask.resolved %d: the older answer was put back",
			state, event, retraction)
	}

	holds := map[string]*lockstep.Hold{}
	for name, ask := range map[string]string{"the retracted ask's row": retracted, "the followed ask's row": followed} {
		holds[name] = lockstep.HoldRow(t, database, &lockstep.Hold{Name: name, Step: lockstep.StepHeld},
			`select 1 from asks where id = $1::uuid for update`, ask)
	}
	done := startCatchUp(step)
	deadline := time.Now().Add(lockstep.Wait)
	for answered := false; !answered; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("run the second pass: %v", err)
			}
			answered = true
			continue
		default:
		}
		for name, hold := range holds {
			queued, err := storetest.QueuedBehind(ctx, hold.Tx, pid)
			if err != nil {
				t.Fatalf("read what the second pass waits on: %v", err)
			}
			if queued {
				for _, release := range holds {
					release.Release()
				}
				<-done
				t.Fatalf("the second pass queued behind %s: it read again an event the first pass had read", name)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second pass did not answer within %s", lockstep.Wait)
		}
		time.Sleep(2 * time.Millisecond)
	}
	for _, hold := range holds {
		hold.Release()
	}

	late := answerAsThePreviousBuild(t, database, followedIssue, followed, "Ship")
	if err := <-startCatchUp(step); err != nil {
		t.Fatalf("run the third pass: %v", err)
	}
	if state, event := newestAnswerState(t, database, followed); state != asks.StateAnswered || event != late {
		t.Errorf("the followed ask's node holds answer_state %q under event %d after the third pass, want answered under the previous build's ask.answered %d, appended after the mark",
			state, event, late)
	}
}

// The catch-up's reads reach every table through an index keyed on what they bind. The read of a
// pass (caughtUpRead) reads events through events_catch_up, the partial index of the ids of the
// events of caughtUpTypes, from the high-water mark on, each event's owner by its key, and each
// event's tuples through an index of graph_tuples keyed on the ask's node - its kind and its id.
// The read an ask's catch-up makes under its locks (caughtUpSince) reads its owner's events
// through the owner's unique (key, seq) index from the sequence the pass's read saw, and each
// one's tuples the same way. None is a read that no index condition narrows, nor one of every
// ask's tuples, which on a store of millions of events and tuples is all of them on every tick.
func TestTheCatchUpReadsItsWindowThroughIndexes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := explaintest.NewIndexKeys(database.Pool)
	const ask = "00000000-0000-4000-8000-0000000000c1"
	for _, read := range []struct {
		name, index string
		plan        func() json.RawMessage
	}{
		{"the catch-up's read of the window", catchUpIndex, func() json.RawMessage {
			return explainPlan(t, database, caughtUpRead, int64(1000), []int64{1001})
		}},
		{"the catch-up's read of an issue's ask under its locks", "events_issue_key_seq_key", func() json.RawMessage {
			return explainPlan(t, database, caughtUpSinceOnIssue, "CORE-1", int64(3), ask)
		}},
		{"the catch-up's read of a document's ask under its locks", "events_artifact_id_seq_key", func() json.RawMessage {
			return explainPlan(t, database, caughtUpSinceOnDocument, "00000000-0000-4000-8000-0000000000d1", int64(3), ask)
		}},
	} {
		plan := read.plan()
		if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
			t.Errorf("%s reads %v, which no index condition keys:\n%s", read.name, unkeyed, plan)
		}
		keys.RequireIndexKeyed(t, plan, read.index, read.name, explaintest.CondRequired)
		keys.RequireIndexKeyed(t, plan, explaintest.AnyIndex, read.name, explaintest.CondRequired)
		probed := false
		for _, scan := range explaintest.IndexScans(t, plan) {
			if strings.HasPrefix(scan.Index, "graph_tuples") {
				if !strings.Contains(scan.Cond, "from_id") {
					t.Errorf("%s reads %s on `%s`, which does not name the ask's node:\n%s", read.name, scan, scan.Cond, plan)
				}
				probed = true
			}
		}
		if !probed {
			t.Errorf("%s reads no graph_tuples index, want each event's tuples probed through one:\n%s", read.name, plan)
		}
	}
}

// catchUpPlanEvents and catchUpPlanAnswers size the seed of
// TestTheFirstCatchUpReadsItsEventsThroughTheirTypesIndex: catchUpPlanEvents issue.updated events
// of one issue, and then the ask.answered event of each of catchUpPlanAnswers asks, which no tuple
// states. So the read from event 0 answers the answers alone, and a read of every event has the
// others to drop, enough of them that reading them all costs the planner more than a probe of the
// partial index, as an event log of any deployment does.
const (
	catchUpPlanEvents  = 4000
	catchUpPlanAnswers = 20
)

// catchUpIndex is the partial index of the ids of the events of caughtUpTypes (migration
// 20261207024209), which caughtUpRead reads events through and the control drops.
const catchUpIndex = "events_catch_up"

// A process's first catch-up reads caughtUpRead from where the window opens, which is event 0 on a
// database a build of this release made (catchUpWindowOpens), so the read's bound bounds nothing:
// through events_pkey from event 0, or in a sequential scan of events, it reads every event of the
// log to answer the few of caughtUpTypes, 1,482,534 at production-10x in 0.885 s to 1.054 s. It
// reads events through events_catch_up instead, the partial index of the ids of the events of
// those types, and reads no event of another type.
//
// The database holds the seed the constants above describe, analyzed. The read from event 0 must
// answer the catchUpPlanAnswers answers, so the plans below are of a read that finds rows. Then,
// under each plan-cache mode, the read is explained with ANALYZE from event 0, as the first
// catch-up runs it (explaintest.ExplainAfter), and every node of its plan that reads events must
// read them through events_catch_up - an Index Scan of it, or a Bitmap Heap Scan whose bitmap is
// that index's alone (caughtUpEventReads) - and one of them must run. The control is the same read
// with events_catch_up dropped inside the explaining transaction, as the database stood before its
// migration: it must plan, run, and fail the check under both modes with a read of every event
// that ran.
func TestTheFirstCatchUpReadsItsEventsThroughTheirTypesIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{what: "store project CUP and its issue", sql: `
			insert into projects (key, name, default_assignee) values ('CUP', 'Catch-up plan', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('CUP-1', 'CUP', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`},
		{what: "append the issue's events of other types", sql: `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'CUP-1', g, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('n', g), false
			from generate_series(1, $1::int) g`, args: []any{catchUpPlanEvents}},
		{what: "append an answer of each ask, which no tuple states", sql: `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'CUP-1', $1::int + g, 'ask.answered', '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid()::text), false
			from generate_series(1, $2::int) g`, args: []any{catchUpPlanEvents, catchUpPlanAnswers}},
		{what: "analyze the tables the read plans over", sql: `analyze events, issues, artifacts, graph_tuples`},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.what, err)
		}
	}
	rows, err := database.Pool.Query(ctx, caughtUpRead, int64(0), []int64{})
	if err != nil {
		t.Fatalf("read the events no tuple states from event 0: %v", err)
	}
	unstated, err := pgx.CollectRows(rows, scanCaughtUpEvent)
	if err != nil {
		t.Fatalf("read the events no tuple states from event 0: %v", err)
	}
	if len(unstated) != catchUpPlanAnswers {
		t.Fatalf("the read from event 0 answered %d event(s), want the %d answers no tuple states, so the plans below would be of a read that finds other events",
			len(unstated), catchUpPlanAnswers)
	}

	statement := explaintest.Statement{SQL: caughtUpRead, Args: []any{int64(0), []int64{}}}
	dropped := []explaintest.Statement{{SQL: "drop index if exists " + catchUpIndex}}
	// Every transaction a plan is read in runs under the shared wait's bound: the control's drop
	// index waits for every lock on events, and one held for ever fails it there.
	ctx = testwait.Context(t)
	for _, mode := range explaintest.PlanCacheModes {
		reads := caughtUpEventReads(t, explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, "json"))
		switch {
		case len(reads.every) > 0:
			t.Errorf("caughtUpRead from event 0 under %s reads every event:\n  %s\nplan:\n%s", mode, strings.Join(reads.every, "\n  "),
				explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, "text"))
		case reads.throughLoops == 0:
			t.Errorf("caughtUpRead from event 0 under %s runs no read of events through %s, so the check holds of nothing:\n%s", mode, catchUpIndex,
				explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, "text"))
		default:
			t.Logf("caughtUpRead from event 0 under %s:\n  %s", mode, strings.Join(reads.through, "\n  "))
		}

		control := caughtUpEventReads(t, explaintest.ExplainAfter(t, ctx, database.Pool, dropped, statement, mode, "json"))
		if control.everyLoops == 0 {
			t.Errorf("caughtUpRead with %s dropped, the control, runs no read of every event under %s, so the check cannot tell a read of every event from a read of the events of caughtUpTypes:\n%s",
				catchUpIndex, mode, explaintest.ExplainAfter(t, ctx, database.Pool, dropped, statement, mode, "text"))
		} else {
			t.Logf("caughtUpRead with %s dropped under %s fails the check, as the control must:\n  %s", catchUpIndex, mode,
				strings.Join(control.every, "\n  "))
		}
	}
}

// catchUpEventReads is what caughtUpEventReads found of a plan's reads of events: each read through
// events_catch_up (through) and each other read (every), as a failure or a log names it, and how
// many times the reads of each ran in all.
type catchUpEventReads struct {
	through, every           []string
	throughLoops, everyLoops float64
}

// caughtUpEventReads judges every node of plan, one "Plan" node of EXPLAIN (ANALYZE, FORMAT JSON),
// that reads events: an Index Scan of events_catch_up, or a Bitmap Heap Scan whose bitmap is one
// Bitmap Index Scan of it, reads the events of caughtUpTypes alone; anything else - a Seq Scan, a
// scan of events_pkey from the read's bound on, a scan of another index of events - reads every
// event of the window and drops those of other types.
func caughtUpEventReads(t *testing.T, plan json.RawMessage) catchUpEventReads {
	t.Helper()
	var reads catchUpEventReads
	bitmaps := explaintest.BitmapHeapScans(t, plan, "events")
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "events" {
			continue
		}
		read := fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) and %.0f removed by its filter each", node, node.Loops, node.Rows, node.RowsRemovedByFilter)
		through := (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == catchUpIndex
		if node.Type == "Bitmap Heap Scan" {
			scan := bitmaps[0]
			bitmaps = bitmaps[1:]
			through = scan.Bitmap.Type == "Bitmap Index Scan" && len(scan.BitmapIndexScans) == 1 && scan.BitmapIndexScans[0].Index == catchUpIndex
			if len(scan.BitmapIndexScans) > 0 {
				read += " through " + scan.BitmapIndexScans[0].Index
			}
		}
		if !through {
			reads.every = append(reads.every, read+": caughtUpRead reads every event of its window, not through "+catchUpIndex)
			reads.everyLoops += node.Loops
			continue
		}
		reads.through = append(reads.through, read)
		reads.throughLoops += node.Loops
	}
	return reads
}

// catchUpWindowEvents is how many events TestTheCatchUpWindowReadsNoEventWithoutAnAnnouncement
// seeds, all after the announcement it dates before the migration, so a read of events that walks
// them has rows to drop.
const catchUpWindowEvents = 200

// The catch-up's window read (catchUpWindowOpens) reads no event where no build announcement
// precedes the migration that gives the asks rows their marker, as on a database a build of this
// release made: its bound is null, and it answers 0 with no read of events that runs. Where an
// announcement precedes the migration, it still answers the newest event created before that
// announcement.
//
// The database holds catchUpWindowEvents events of one issue and an announcement made after the
// migration, as every database a build of this release made holds. Under each plan-cache mode the
// read is explained with ANALYZE and BUFFERS, and every node of its plan that reads events must be
// one that never ran; the read must answer 0. Then the release before is announced an hour before
// the migration was applied, and one event is dated before that announcement and one after it,
// each appended after the rest: the read must answer the one dated before, which is the newest
// event created before the announcement and not the newest event.
//
// Its control is the read as main has it, which tests the null bound against each event: it walks
// events_pkey backward from the newest event, drops every one, and the row fails naming that read.
func TestTheCatchUpWindowReadsNoEventWithoutAnAnnouncement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{what: "store project CUW and its issue", sql: `
			insert into projects (key, name, default_assignee) values ('CUW', 'Catch-up window', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('CUW-1', 'CUW', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`},
		{what: "append the issue's events", sql: `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'CUW-1', g, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('n', g), false
			from generate_series(1, $1::int) g`, args: []any{catchUpWindowEvents}},
		{what: "announce this build after the migration", sql: `insert into server_build_announcements (commit) values ($1)`,
			args: []any{catchUpCommit}},
		{what: "analyze the tables the read plans over", sql: `analyze events, server_build_announcements, schema_migrations`},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.what, err)
		}
	}

	statement := explaintest.Statement{SQL: catchUpWindowOpens, Args: []any{askNodeMigration}}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
		var planned, ran []string
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation != "events" {
				continue
			}
			read := fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) and %.0f removed by its filter each, %.0f shared buffers hit and %.0f read",
				node, node.Loops, node.Rows, node.RowsRemovedByFilter, node.SharedHitBlocks, node.SharedReadBlocks)
			planned = append(planned, read)
			if node.Loops > 0 {
				ran = append(ran, read)
			}
		}
		if len(ran) > 0 {
			t.Errorf("the window's read under %s, with no announcement before migration %d, reads events:\n  %s\nplan:\n%s",
				mode, askNodeMigration, strings.Join(ran, "\n  "), explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "text"))
		} else {
			t.Logf("the window's read under %s, with no announcement before migration %d, plans %d read(s) of events and runs none:\n  %s",
				mode, askNodeMigration, len(planned), strings.Join(planned, "\n  "))
		}
	}
	var opens int64
	if err := database.Pool.QueryRow(ctx, catchUpWindowOpens, askNodeMigration).Scan(&opens); err != nil {
		t.Fatalf("read where the window opens: %v", err)
	}
	if opens != 0 {
		t.Errorf("the window opens at event %d with no announcement before migration %d, want 0", opens, askNodeMigration)
	}

	var before, after int64
	if err := database.Pool.QueryRow(ctx, `
		with announced as (
			insert into server_build_announcements (commit, announced_at)
			select $2, m.applied_at - interval '1 hour' from schema_migrations m where m.version = $1
			returning announced_at
		), earlier as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'CUW-1', $3::int + 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"dated":"before"}', false,
			       announced.announced_at - interval '1 minute'
			from announced
			returning id
		)
		select id from earlier
	`, askNodeMigration, previousReleaseCommit, catchUpWindowEvents).Scan(&before); err != nil {
		t.Fatalf("announce the release before ahead of migration %d with an event dated before it: %v", askNodeMigration, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'CUW-1', $1::int + 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"dated":"after"}', false,
		       a.announced_at + interval '1 minute'
		from server_build_announcements a where a.commit = $2
		returning id
	`, catchUpWindowEvents, previousReleaseCommit).Scan(&after); err != nil {
		t.Fatalf("append an event dated after the release before's announcement: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, catchUpWindowOpens, askNodeMigration).Scan(&opens); err != nil {
		t.Fatalf("read where the window opens after the announcement: %v", err)
	}
	if opens != before {
		t.Errorf("with the release before announced ahead of migration %d the window opens at event %d, want %d, the newest event dated before that announcement (event %d is newer and dated after it)",
			askNodeMigration, opens, before, after)
	}
}

// The catch-up's window opens where the fleet last stood whole on a build that marks no row
// before the migration that gives the asks rows their marker was applied, so a rollback to the
// release before and a second roll forward pass over no event that release appended on a row a
// build of this release marked. The release before announces its build again once the fleet
// stands whole on it after the rollback, later than an event it appended after this build's last
// pass, and the step's high-water mark is a process's own: a window opening at that announcement
// would leave the event out of every pass after it, and the backfill, which reads no marked row,
// would not state it either.
//
// The release before announces its build before the migration. This build marks an ask, runs its
// final catch-up pass, which finds nothing to state, and announces its build. The release before
// then serves alone: it answers the ask, which states nothing on the ask's node, and announces its
// build again. A process of this release then rolls forward again, of this commit and of another,
// and its first tick states the answer on the ask's node under the release before's ask.answered.
func TestTheCatchUpOfARollForwardAfterARollbackStatesWhatTheReleaseBeforeWroteInBetween(t *testing.T) {
	t.Parallel()
	for name, commit := range map[string]string{"this commit": catchUpCommit, "another commit of this release": catchUpFixCommit} {
		t.Run(name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			announce := func(commit string) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, `insert into server_build_announcements (commit) values ($1)`, commit); err != nil {
					t.Fatalf("announce %s: %v", commit, err)
				}
			}
			before, err := database.Pool.Exec(ctx, `
				insert into server_build_announcements (commit, announced_at)
				select $1, m.applied_at - interval '1 hour' from schema_migrations m where m.version = $2
			`, previousReleaseCommit, askNodeMigration)
			if err != nil || before.RowsAffected() != 1 {
				t.Fatalf("announce the release before ahead of migration %d: %d row(s) (%v), want one", askNodeMigration, before.RowsAffected(), err)
			}
			ask, issue := seedCatchUpAsk(t, database, "ROLL")
			if err := NewDecisionStep(database, catchUpCommit, nil).Tick(ctx); err != nil {
				t.Fatalf("run this build's final pass before the rollback: %v", err)
			}
			announce(catchUpCommit)

			answered := answerAsThePreviousBuild(t, database, issue, ask, "Ship")
			announce(previousReleaseCommit)
			if _, event := newestAnswerState(t, database, ask); event == answered {
				t.Fatalf("the ask's node holds the release before's ask.answered %d before the roll forward, want it stated by none", answered)
			}

			if err := NewDecisionStep(database, commit, nil).Tick(ctx); err != nil {
				t.Fatalf("run the first tick of the roll forward: %v", err)
			}
			if state, event := newestAnswerState(t, database, ask); state != asks.StateAnswered || event != answered {
				t.Errorf("the ask's node holds answer_state %q under event %d after the roll forward's first tick, want answered under the release before's ask.answered %d",
					state, event, answered)
			}
		})
	}
}
