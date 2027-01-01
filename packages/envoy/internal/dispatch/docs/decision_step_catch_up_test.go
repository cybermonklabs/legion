package docs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func seedCatchUpAsk(t *testing.T, database *store.Store, project string) (string, string) {
	t.Helper()
	ctx := context.Background()
	issue := project + "-1"
	if _, err := database.Pool.Exec(ctx, `
		with project as (
			insert into projects (key, name, default_assignee) values ($1, $1, 'alice')
		)
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($2, $1, 1, 'One', '{"kind":"user","id":"alice"}', 'U')
	`, project, issue); err != nil {
		t.Fatalf("seed issue %s: %v", issue, err)
	}
	return openIssueAsk(t, database, issue, asks.New{Author: catchUpAlice, Kind: "question", Question: "Ship it?", Urgency: "med"}), issue
}

func openIssueAsk(t *testing.T, database *store.Store, issue string, new asks.New) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the ask of %s: %v", issue, err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := queueWrites(ctx, tx)
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issue))
	if err != nil {
		t.Fatalf("take issue %s's owner lock: %v", issue, err)
	}
	new.IssueKey = &issue
	ask, opened, err := asks.Open(joined, ledger.Asks, lock, new)
	if err != nil {
		t.Fatalf("open the ask of %s: %v", issue, err)
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return opened.Append(b, events.NewBroker(), func(model.Event) {})
	}); err != nil {
		t.Fatalf("queue the event of the ask of %s: %v", issue, err)
	}
	if err := ledger.Commit(joined); err != nil {
		t.Fatalf("commit the ask of %s: %v", issue, err)
	}
	return ask.ID
}

func asThePreviousBuild(t *testing.T, database *store.Store, issue string, write func(ctx context.Context, tx pgx.Tx) (model.Event, error)) int64 {
	t.Helper()
	return commitAsThePreviousBuild(t, beginAsThePreviousBuild(t, database, issue), issue, write)
}

func beginAsThePreviousBuild(t *testing.T, database *store.Store, issue string) pgx.Tx {
	t.Helper()
	facts.LetRowsDiffer(t, database.Pool)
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

func answerAsThePreviousBuild(t *testing.T, database *store.Store, issue, ask, selected string) int64 {
	t.Helper()
	return asThePreviousBuild(t, database, issue, previousBuildAnswer(ask, selected))
}

func previousBuildAnswer(ask, selected string) func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
	return func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		answer := model.AskAnswer{User: catchUpAlice.ID, Selected: []string{selected}, At: time.Now().UTC()}
		answered, err := settleAsThePreviousBuild(ctx, tx, `update asks set state = 'answered', answer = $2 where id = $1::uuid`, ask, answer)
		return model.Event{Type: "ask.answered", Actor: catchUpAlice, Payload: model.AskAnsweredEventPayload{AskEventPayload: answered}}, err
	}
}

func retractAsThePreviousBuild(t *testing.T, database *store.Store, issue, ask string) int64 {
	t.Helper()
	return asThePreviousBuild(t, database, issue, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		resolution := model.AskResolution{Kind: "retracted", Reason: "Asked twice", Actor: catchUpAlice, At: time.Now().UTC()}
		retracted, err := settleAsThePreviousBuild(ctx, tx, `update asks set state = 'resolved', resolution = $2 where id = $1::uuid`, ask, resolution)
		return model.Event{Type: "ask.resolved", Actor: catchUpAlice, Payload: retracted}, err
	})
}

func settleAsThePreviousBuild(ctx context.Context, tx pgx.Tx, update, ask string, outcome any) (model.AskEventPayload, error) {
	stored, err := json.Marshal(outcome)
	if err != nil {
		return model.AskEventPayload{}, err
	}
	if _, err := tx.Exec(ctx, update, ask, stored); err != nil {
		return model.AskEventPayload{}, err
	}
	settled, err := asks.Scan(tx.QueryRow(ctx, `select `+asks.Columns+` from asks a where a.id = $1::uuid`, ask))
	return model.NewAskEventPayload(settled.Wire(), model.ReferenceChanges{}, ""), err
}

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
	resolution := model.AskResolution{Kind: "retracted", Reason: asks.SettlementRetractionReason + " 2", Actor: SettlementActor, At: time.Now().UTC()}
	var held graphstore.Uncaused
	change := asks.Recorded(asks.StateResolved, nil, &resolution)
	change.Who, change.At, change.Held = SettlementActor, resolution.At, &held
	if _, err := asks.SettleAtOnce(ctx, tx, ask, change); err != nil {
		t.Fatalf("retract ask %s: %v", ask, err)
	}
	retracted, err := asks.Scan(tx.QueryRow(ctx, `select `+asks.Columns+` from asks a where a.id = $1::uuid`, ask))
	if err != nil {
		t.Fatalf("read the retracted ask: %v", err)
	}
	appended, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &issue, Type: "ask.resolved", Actor: SettlementActor,
		Payload: model.NewAskEventPayload(retracted.Wire(), model.ReferenceChanges{}, ""),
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

const catchUpApplication = "catch-up-under-test"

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

func TestTheCatchUpTakesTheAsksOwnerRowBeforeItsRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ask, issue := seedCatchUpAsk(t, database, "CATCH")
	answered := answerAsThePreviousBuild(t, database, issue, ask, "Ship")
	runner := storetest.SingleConnectionNamed(t, database, catchUpApplication)
	step := NewDecisionStep(runner, catchUpCommit, nil)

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

	done := startCatchUp(step)
	pid := storetest.LockWaitingBackend(t, database, catchUpApplication, done)
	lockstep.Follow(t, database, "the catch-up", pid, done, []*lockstep.Hold{owner, row, project})

	if state, event := newestAnswerState(t, database, ask); state != asks.StateAnswered || event != answered {
		t.Errorf("the ask's node holds answer_state %q under event %d, want answered under the previous build's ask.answered %d: the run followed is not one that committed",
			state, event, answered)
	}
}

func TestTheCatchUpStatesAWriteCommittedBetweenItsReadAndItsLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	ask, issue := seedCatchUpAsk(t, database, "GAP")
	answerAsThePreviousBuild(t, database, issue, ask, "Ship")
	runner := storetest.SingleConnectionNamed(t, database, catchUpApplication)
	step := NewDecisionStep(runner, catchUpCommit, nil)

	change := beginAsThePreviousBuild(t, database, issue)
	done := startCatchUp(step)
	pid := storetest.LockWaitingBackend(t, database, catchUpApplication, done)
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

func TestACatchUpPassNeverReadsAgainAnEventAPassBeforeItRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	retracted, retractedIssue := seedCatchUpAsk(t, database, "SKIP")
	answerAsThePreviousBuild(t, database, retractedIssue, retracted, "Ship")
	retraction := retractAsThisBuild(t, database, retractedIssue, retracted)
	followed, followedIssue := seedCatchUpAsk(t, database, "FOLLOW")
	followAsThePreviousBuild(t, database, followedIssue, followed)
	step := NewDecisionStep(storetest.SingleConnectionNamed(t, database, catchUpApplication), catchUpCommit, nil)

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
	queuedBehind := testwait.Until(t, "the second pass to answer or to queue behind a row the test holds", func() (string, bool) {
		if len(done) > 0 {
			return "", true
		}
		for name, hold := range holds {
			queued, err := storetest.LockWaitersFrom(ctx, hold.Tx, catchUpApplication)
			if err != nil {
				t.Fatalf("read what the second pass waits on: %v", err)
			}
			if queued > 0 {
				return name, true
			}
		}
		return "", false
	})
	for _, hold := range holds {
		hold.Release()
	}
	err := <-done
	if queuedBehind != "" {
		t.Fatalf("the second pass queued behind %s: it read again an event the first pass had read", queuedBehind)
	}
	if err != nil {
		t.Fatalf("run the second pass: %v", err)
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
			retracted, retractedIssue := seedCatchUpAsk(t, database, "DONE")
			if err := NewDecisionStep(database, catchUpCommit, nil).Tick(ctx); err != nil {
				t.Fatalf("run this build's final pass before the rollback: %v", err)
			}
			announce(catchUpCommit)

			answered := answerAsThePreviousBuild(t, database, issue, ask, "Ship")
			resolved := retractAsThePreviousBuild(t, database, retractedIssue, retracted)
			announce(previousReleaseCommit)
			settled := []struct {
				ask, state string
				event      int64
			}{{ask, asks.StateAnswered, answered}, {retracted, asks.StateResolved, resolved}}
			for _, want := range settled {
				if _, event := newestAnswerState(t, database, want.ask); event == want.event {
					t.Fatalf("the ask's node holds the release before's event %d, which makes the ask %s, before the roll forward, want it stated by none", want.event, want.state)
				}
			}

			if err := NewDecisionStep(database, commit, nil).Tick(ctx); err != nil {
				t.Fatalf("run the first tick of the roll forward: %v", err)
			}
			for _, want := range settled {
				if state, event := newestAnswerState(t, database, want.ask); state != want.state || event != want.event {
					t.Errorf("the ask's node holds answer_state %q under event %d after the roll forward's first tick, want %s under the release before's event %d",
						state, event, want.state, want.event)
				}
			}
		})
	}
}
