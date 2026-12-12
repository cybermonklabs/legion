package graphcensus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inboxwrite"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// The tests of the writes a build before this one makes that change no row this release marks
// (backfill_inbox_events.go) and of the people the text of a comment or an issue message that
// build wrote names (writeCommentPointers, writeMessages). Each writes rows and events as that
// build writes them - its events on a connection with no marker writer setting, which the trigger
// of migration 20261122100123 queues - and reads that the store ends holding what this release's
// writer of the same write states (the spec's R2, R4, R5 and R9), that the queue is empty, and that
// the census of user_threads, which holds every participation to a row or to the arm or the
// mention that explains it, reads no difference.

// writeAsTheReleaseBefore commits rows and the event they answer as writes.write commits them, in
// a transaction whose connection does not carry this build's marker writer setting
// (store.StoreMarkerWriterSetting), as a build of the release before this one writes.
func writeAsTheReleaseBefore(t *testing.T, writes addressingWrites, rows func(ctx context.Context, tx pgx.Tx) (model.Event, error)) model.Event {
	t.Helper()
	return writes.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if _, err := tx.Exec(ctx, `select set_config($1, 'off', true)`, store.StoreMarkerWriterSetting); err != nil {
			return model.Event{}, err
		}
		return rows(ctx, tx)
	})
}

// newestOf is whether the newest tuple of the relation (fromKind/fromID -kind-> toKind/toID)
// asserts it, and the event it was stated under; false and the sentinel where the store holds none.
func newestOf(t *testing.T, database *store.Store, fromKind, fromID, kind, toKind, toID string) (bool, int64) {
	t.Helper()
	var asserted bool
	var event int64
	err := database.Pool.QueryRow(context.Background(), `
		select asserted, source_event from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5
		order by seq desc limit 1
	`, fromKind, fromID, kind, toKind, toID).Scan(&asserted, &event)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, graphstore.NoEvent
	}
	if err != nil {
		t.Fatalf("read %s/%s %s %s/%s: %v", fromKind, fromID, kind, toKind, toID, err)
	}
	return asserted, event
}

// requireStands fails unless the newest tuple of the relation asserts it under event.
func requireStands(t *testing.T, database *store.Store, what string, event int64, fromKind, fromID, kind, toKind, toID string) {
	t.Helper()
	if asserted, under := newestOf(t, database, fromKind, fromID, kind, toKind, toID); !asserted || under != event {
		t.Errorf("%s: the newest %s/%s -%s-> %s/%s asserts %t under event %d, want it asserted under %d",
			what, fromKind, fromID, kind, toKind, toID, asserted, under, event)
	}
}

// requireEnded fails unless no tuple of the relation stands.
func requireEnded(t *testing.T, database *store.Store, what, fromKind, fromID, kind, toKind, toID string) {
	t.Helper()
	if asserted, under := newestOf(t, database, fromKind, fromID, kind, toKind, toID); asserted {
		t.Errorf("%s: %s/%s -%s-> %s/%s still stands, under event %d", what, fromKind, fromID, kind, toKind, toID, under)
	}
}

// requireRetracted fails unless the newest tuple of the relation retracts it under event.
func requireRetracted(t *testing.T, database *store.Store, what string, event int64, fromKind, fromID, kind, toKind, toID string) {
	t.Helper()
	if asserted, under := newestOf(t, database, fromKind, fromID, kind, toKind, toID); asserted || under != event {
		t.Errorf("%s: the newest %s/%s -%s-> %s/%s asserts %t under event %d, want it retracted under %d",
			what, fromKind, fromID, kind, toKind, toID, asserted, under, event)
	}
}

// requireCurrent fails unless the newest tuple of the relation asserts it, under whichever event.
func requireCurrent(t *testing.T, database *store.Store, what, fromKind, fromID, kind, toKind, toID string) {
	t.Helper()
	if asserted, under := newestOf(t, database, fromKind, fromID, kind, toKind, toID); !asserted {
		t.Errorf("%s: %s/%s -%s-> %s/%s does not stand (its newest tuple is under event %d), want it standing",
			what, fromKind, fromID, kind, toKind, toID, under)
	}
}

// requireMadeBy fails unless the newest tuple of the relation was made by want.
func requireMadeBy(t *testing.T, database *store.Store, what string, want model.Actor, fromKind, fromID, kind, toKind, toID string) {
	t.Helper()
	var who []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select who from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5
		order by seq desc limit 1
	`, fromKind, fromID, kind, toKind, toID).Scan(&who); err != nil {
		t.Fatalf("%s: read who made the newest %s/%s -%s-> %s/%s: %v", what, fromKind, fromID, kind, toKind, toID, err)
	}
	var made model.Actor
	if err := json.Unmarshal(who, &made); err != nil {
		t.Fatalf("%s: read who made the newest %s/%s -%s-> %s/%s: %v", what, fromKind, fromID, kind, toKind, toID, err)
	}
	if !reflect.DeepEqual(made, want) {
		t.Errorf("%s: the newest %s/%s -%s-> %s/%s was made by %s, want %s",
			what, fromKind, fromID, kind, toKind, toID, who, actorJSON(t, want))
	}
}

// requireTheThreadsAgree fails unless the census of user_threads and of its version read no
// difference in either direction.
func requireTheThreadsAgree(t *testing.T, database *store.Store, what string) {
	t.Helper()
	report := storeCensusOf(t, database)
	for _, name := range []string{"user_threads", "user_threads_version"} {
		kind := censusKind(t, report, name)
		for _, difference := range append(append([]Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("%s: the census of %s reads a difference at %s: %s", what, name, difference.At, difference.Cause)
		}
		if kind.RowDifferences+kind.NodeDifferences != 0 {
			t.Errorf("%s: the census of %s reads %d row and %d node difference(s), want none", what, name, kind.RowDifferences, kind.NodeDifferences)
		}
	}
}

// catchUpTheTick runs the block-index tick's catch-up (CatchUpOwedRows) until it reads no full
// batch, failing the test, under what, on its error or on a hundredth full batch.
func catchUpTheTick(t *testing.T, database *store.Store, what string) {
	t.Helper()
	for round := 1; ; round++ {
		caught, err := CatchUpOwedRows(context.Background(), database)
		if err != nil {
			t.Fatalf("%s: catch the inbox's rows up: %v", what, err)
		}
		if !caught.More {
			return
		}
		if round == 100 {
			t.Fatalf("%s: the catch-up still reads a full batch after %d rounds, want it done", what, round)
		}
	}
}

// R9 of a mark this release states and a build of the release before deletes the row of: that
// build's unsnooze, its restore of an Agent thread and its prune of a reply read, each its own
// delete on a connection without this build's marker writer setting, state nothing in the store.
// The trigger of migration 20261212230738 queues the delete with the seq of the mark it ended, and
// the block-index tick's catch-up retracts that mark (catchUpReadStateDeletes): the relation stands
// no more and the census of each table agrees. A snooze this release writes again after the
// delete, to the very moment the deleted one held, is a mark of its own, which the catch-up leaves
// standing and the census holds to its row.
func TestTheTickCatchesUpMarkedReadStateDeletedByTheReleaseBefore(t *testing.T) {
	t.Parallel()
	for _, mark := range []struct {
		table, relation, toKind string
		resnooze                bool
	}{
		{"user_ask_snooze", graphstore.TupleSnoozed, graphstore.KindAsk, false},
		{"user_agent_thread_dismissed", graphstore.TupleDismissed, graphstore.KindMessage, false},
		{"user_agent_reply_read", graphstore.TupleReplyRead, graphstore.KindMessage, false},
		{"user_ask_snooze", graphstore.TupleSnoozed, graphstore.KindAsk, true},
	} {
		name := mark.table
		if mark.resnooze {
			name += "_resnoozed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newInboxCensus(t)
			ctx := context.Background()
			var target olderWrite
			var insert, remove string
			var removeArgs []any
			event := model.Event{
				Type: "user_agent_state.updated", Actor: alice,
				Payload: model.UserAgentStateEventPayload{Login: "alice", SessionID: "s1"},
			}
			switch mark.table {
			case "user_ask_snooze":
				target = writeAsAnOlderBuild(t, f.writes, "ask.opened", bob, `
					insert into asks (issue_key, author, question) values ('CENS-1', $1, 'Ready?')
					returning id::text, created_at`, actorJSON(t, bob))
				insert = `
					insert into user_ask_snooze (login, ask_id, snoozed_until, tuples_stored_at)
					values ($1, $2::uuid, $3, $3)`
				// api.deleteAskSnooze, packages/envoy/internal/dispatch/api/ask_snooze.go, 99e9da45abf1.
				remove = `
					delete from user_ask_snooze where login = $1 and ask_id = $2
				`
				removeArgs = []any{"alice", target.id}
				event = model.Event{
					ProjectKey: new("CENS"), Type: "user_state.updated", Actor: alice,
					Payload: map[string]any{"login": "alice", "changed": []string{"snoozed"}},
				}
			case "user_agent_thread_dismissed", "user_agent_reply_read":
				target = writeAsAnOlderBuild(t, f.writes, "message.created", alice, `
					insert into messages (author, body, target) values ($1, 'Can you look?', 'session:s1')
					returning id::text, created_at`, actorJSON(t, alice))
				if mark.table == "user_agent_thread_dismissed" {
					insert = `
						insert into user_agent_thread_dismissed (login, message_id, dismissed_at, tuples_stored_at)
						values ($1, $2::uuid, $3, $3)`
					// api.dismissInboxAgentThreads, packages/envoy/internal/dispatch/api/inbox_dismiss.go, 99e9da45abf1.
					remove = `
						delete from user_agent_thread_dismissed
						where login = $1 and message_id = any($2::uuid[])
						returning message_id::text`
					removeArgs = []any{"alice", []string{target.id}}
				} else {
					target = writeAsAnOlderBuild(t, f.writes, "message.answered", model.Actor{Kind: "session", ID: "s1"}, `
						insert into messages (author, body, in_reply_to, target)
						values ('{"kind":"session","id":"s1"}', 'Looking.', $1::uuid, 'session:s1')
						returning id::text, created_at`, target.id)
					insert = `
						insert into user_agent_reply_read (login, session_id, reply_id, tuples_stored_at)
						values ($1, 's1', $2::uuid, $3)`
					// api.putUserAgentState, packages/envoy/internal/dispatch/api/state.go, 99e9da45abf1.
					remove = `
						with locked as materialized (
							select user_agent_reply_read.reply_id
							from user_agent_reply_read, messages, user_agent_read
							where user_agent_reply_read.login = $1 and user_agent_reply_read.session_id = any($2::text[])
							  and user_agent_read.login = $1 and user_agent_read.session_id = user_agent_reply_read.session_id
							  and messages.id = user_agent_reply_read.reply_id
							  and messages.created_at <= user_agent_read.read_through
							order by user_agent_reply_read.reply_id
							for no key update of user_agent_reply_read
						)
						delete from user_agent_reply_read
						using locked
						where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = locked.reply_id`
					removeArgs = []any{"alice", []string{"s1"}}
				}
			}
			backfillInboxOnce(t, f.writes.database)
			var snoozedUntil time.Time
			writeMark := func() {
				t.Helper()
				if err := f.writes.database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&f.clock); err != nil {
					t.Fatalf("read the mark's time: %v", err)
				}
				at := f.clock
				if mark.relation == graphstore.TupleSnoozed {
					if snoozedUntil.IsZero() {
						snoozedUntil = at.Add(24 * time.Hour)
					}
					at = snoozedUntil
				}
				written := f.writes.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
					_, err := tx.Exec(ctx, insert, "alice", target.id, at)
					return event, err
				})
				f.state(t, nil, []graphstore.Tuple{
					tuple(graphstore.KindPerson, "alice", mark.relation, mark.toKind, target.id, at, written.ID),
				})
			}
			current := func() bool {
				t.Helper()
				var asserted bool
				statement := graphstore.CurrentRelationRead("$1", "$2", "$3", "$4", "$5", "t.asserted", "true")
				err := f.writes.database.Pool.QueryRow(ctx, `
					select exists (select 1 from (`+statement+`) newest where asserted)
				`, graphstore.KindPerson, "alice", mark.relation, mark.toKind, target.id).Scan(&asserted)
				if err != nil {
					t.Fatalf("read the current %s relation: %v", mark.table, err)
				}
				return asserted
			}
			writeMark()
			if !current() {
				t.Fatalf("%s: this release's mark is not asserted before the older delete", mark.table)
			}
			requireKindAgrees(t, storeCensusOf(t, f.writes.database), mark.table, 0, 1)

			writeAsTheReleaseBefore(t, f.writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
				if mark.table == "user_agent_reply_read" {
					if _, err := tx.Exec(ctx, `
						insert into user_agent_read (login, session_id, read_through)
						values ($1, $2, least($3::timestamptz, now()))
						on conflict (login, session_id) do update set
							read_through = greatest(user_agent_read.read_through, excluded.read_through)
					`, "alice", "s1", target.at); err != nil {
						return model.Event{}, err
					}
				}
				deleted, err := tx.Exec(ctx, remove, removeArgs...)
				if err != nil {
					return model.Event{}, err
				}
				if deleted.RowsAffected() != 1 {
					return model.Event{}, fmt.Errorf("the older build deleted %d %s rows, want one", deleted.RowsAffected(), mark.table)
				}
				return event, nil
			})
			if mark.resnooze {
				writeMark()
			}
			catchUpTheTick(t, f.writes.database, "after the older build deleted "+mark.table)

			if asserted := current(); asserted != mark.resnooze {
				t.Errorf("%s after the older delete and catch-up: current relation asserted=%t, want %t",
					mark.table, asserted, mark.resnooze)
			}
			kind := censusKind(t, storeCensusOf(t, f.writes.database), mark.table)
			if kind.RowDifferences != 0 || kind.NodeDifferences != 0 {
				t.Errorf("%s after catch-up has %d row and %d node differences, want zero",
					mark.table, kind.RowDifferences, kind.NodeDifferences)
			}
			report := &StoreReport{Kinds: []KindReport{kind}}
			if report.Refused() {
				t.Errorf("%s census refuses after catch-up, want agreement", mark.table)
			}
			if mark.resnooze {
				requireKindAgrees(t, report, mark.table, 0, 1)
			}
		})
	}
}

// R2: an issue's reopen restores the asks its close withdrew, and each restored ask "reaches
// whoever it waits on as it is restored" (inboxwrite.Restored): this release's reopen moves its
// delivered_to and its participates_in from whom it waited on before the close to whom it waits on
// now. R9: what a build before this one writes takes its tuples once, from the backfill or the
// block-index tick's catch-up.
//
// alice asks on CENS-1, which bob holds, and the backfill states the ask reaching bob. A build of
// the release before then closes the issue, handing it to dave as it closes it - its close
// withdraws the ask and moves nothing - and reopens it, which restores the ask with an ask.opened.
// The trigger queues that event, which makes the tick owe its catch-up; the catch-up moves the ask
// to dave under the restore's event and by its actor, carol: dave holds the delivered_to and takes
// part, and bob, who took no other part in the ask, holds neither. The queue empties and the census
// of user_threads reads no difference. Its control is the queue's pass taken out of the passes
// (inboxPasses): the ask stays bob's.
func TestTheTickMovesAnAskAnOlderBuildsReopenRestoresToWhoeverItWaitsOn(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	if _, err := writes.database.Pool.Exec(ctx, `update issues set assignee = 'bob' where key = 'CENS-1'`); err != nil {
		t.Fatalf("give CENS-1 to bob: %v", err)
	}
	asked := writeAsAnOlderBuild(t, writes, "ask.opened", alice, `
		insert into asks (issue_key, author, question) values ('CENS-1', $1, 'Ready?')
		returning id::text, created_at`, actorJSON(t, alice))
	backfillInboxOnce(t, writes.database)
	if asserted, _ := newestOf(t, writes.database, graphstore.KindAsk, asked.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, "bob"); !asserted {
		t.Fatalf("after the backfill alice's ask holds no delivered_to to bob, who holds its issue: this test proves nothing")
	}

	writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if _, err := tx.Exec(ctx, `update issues set assignee = 'dave', status = 'done', closed_at = now() where key = 'CENS-1'`); err != nil {
			return model.Event{}, err
		}
		_, err := tx.Exec(ctx, `update asks set state = 'resolved', resolution = '{"kind": "withdrawn"}' where id = $1::uuid`, asked.id)
		return model.Event{IssueKey: new("CENS-1"), Type: "issue.closed", Actor: carol, Payload: model.IssueEventPayload{
			Issue: model.Issue{Key: "CENS-1", Status: "done"}, Changed: []string{"status", "assignee", "closed_at"},
		}}, err
	})
	after := newestEventID(t, writes.database)
	reopened := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if _, err := tx.Exec(ctx, `update issues set status = 'todo', closed_at = null where key = 'CENS-1'`); err != nil {
			return model.Event{}, err
		}
		_, err := tx.Exec(ctx, `update asks set state = 'open', resolution = null where id = $1::uuid`, asked.id)
		return model.Event{IssueKey: new("CENS-1"), Type: "ask.opened", Actor: carol,
			Payload: model.AskEventPayload{Ask: model.Ask{ID: asked.id, IssueKey: new("CENS-1"), Author: alice, CreatedAt: asked.at}}}, err
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != reopened.ID {
		t.Fatalf("the queue holds %v after the older build's close and reopen, want the restore's ask.opened %d alone", queued, reopened.ID)
	}
	if !eventsOwe(t, writes.database, after, reopened.ID) {
		t.Errorf("the older build's restore of an ask owes the tick's catch-up nothing, want it owed")
	}

	catchUpTheTick(t, writes.database, "the restore's move")
	requireStands(t, writes.database, "the restore's move", reopened.ID,
		graphstore.KindAsk, asked.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, "dave")
	requireStands(t, writes.database, "the restore's move", reopened.ID,
		graphstore.KindPerson, "dave", graphstore.TupleParticipatesIn, graphstore.KindAsk, asked.id)
	requireEnded(t, writes.database, "the restore's move", graphstore.KindAsk, asked.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, "bob")
	requireEnded(t, writes.database, "the restore's move", graphstore.KindPerson, "bob", graphstore.TupleParticipatesIn, graphstore.KindAsk, asked.id)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the tick's catch-up, want none", queued)
	}
	if eventsOwe(t, writes.database, after, reopened.ID) {
		t.Errorf("the restore still owes the tick's catch-up once the queue is empty, want nothing owed")
	}
	requireTheThreadsAgree(t, writes.database, "after the tick's catch-up of the restore")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R2: "the list follows the assignment" - each move of an ask states its arm under its own event,
// made by its own writer, and a person who moves an ask onto themselves takes part in it and draws
// no delivery (inboxwrite.OwnMove). A build of the release before moves alice's ask twice before
// any pass reads either move: dave gives CENS-1 to carol, then bob gives it to dave. The ask waits
// on dave, moved there by bob, so this release's writer would have stated dave's delivered_to and
// participates_in under bob's move. The pass reads who each ask waits on as it runs, after both
// moves, so it states the ask's arm by the later move alone (laterMoveOf): dave holds the
// delivered_to under bob's event, and bob, whom the ask waited on before, holds neither tuple. Its
// control is the later moves left out of the test (laterMoveOf answering the stored marker alone):
// the first move, dave's, states dave's participation as his own move onto himself, with no
// delivery, and the second appends nothing.
func TestTheLastOfAnOlderBuildsMovesOfAnAskStatesItsArm(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	if _, err := writes.database.Pool.Exec(ctx, `update issues set assignee = 'bob' where key = 'CENS-1'`); err != nil {
		t.Fatalf("give CENS-1 to bob: %v", err)
	}
	asked := writeAsAnOlderBuild(t, writes, "ask.opened", alice, `
		insert into asks (issue_key, author, question) values ('CENS-1', $1, 'Ready?')
		returning id::text, created_at`, actorJSON(t, alice))
	backfillInboxOnce(t, writes.database)

	reassign := func(to string, by model.Actor) model.Event {
		return writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
			_, err := tx.Exec(ctx, `update issues set assignee = $1 where key = 'CENS-1'`, to)
			return model.Event{IssueKey: new("CENS-1"), Type: "issue.updated", Actor: by, Payload: model.IssueEventPayload{
				Issue: model.Issue{Key: "CENS-1", Status: "triage"}, Changed: []string{"assignee"},
			}}, err
		})
	}
	first := reassign("carol", dave)
	second := reassign("dave", bob)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 2 || queued[0] != first.ID || queued[1] != second.ID {
		t.Fatalf("the queue holds %v after the older build's two changes of CENS-1's assignee, want %d and %d", queued, first.ID, second.ID)
	}

	backfillInboxOnce(t, writes.database)
	requireStands(t, writes.database, "the later move", second.ID,
		graphstore.KindAsk, asked.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, "dave")
	requireStands(t, writes.database, "the later move", second.ID,
		graphstore.KindPerson, "dave", graphstore.TupleParticipatesIn, graphstore.KindAsk, asked.id)
	requireEnded(t, writes.database, "the later move", graphstore.KindAsk, asked.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, "bob")
	requireEnded(t, writes.database, "the later move", graphstore.KindPerson, "bob", graphstore.TupleParticipatesIn, graphstore.KindAsk, asked.id)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the backfill, want none", queued)
	}
	requireTheThreadsAgree(t, writes.database, "after the backfill of the two moves")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R2: each move of an ask states its arm "made by its own writer" (inboxwrite.QueueMoveWaiting's
// Move.who). A build of the release before hands two of alice's asks on before any pass reads
// either hand-on: bob, proven by his browser's cookie and writing from his laptop, hands the first
// to carol, and then bob, under a credential that proves nobody and names no origin, hands the
// second to dave. One batch of the queue reads both events (writeQueuedInboxEvents), and each
// hand-on's tuples carry its own event's actor as their maker: carol's delivered_to and
// participates_in the proven bob from his laptop, and dave's the bare bob, with neither the mark
// nor the origin of the event the batch read before it.
func TestEachOfAnOlderBuildsMovesInOneBatchIsMadeByItsOwnActor(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	if _, err := writes.database.Pool.Exec(ctx, `update issues set assignee = 'bob' where key = 'CENS-1'`); err != nil {
		t.Fatalf("give CENS-1 to bob: %v", err)
	}
	ask := func(question string) olderWrite {
		return writeAsAnOlderBuild(t, writes, "ask.opened", alice, `
			insert into asks (issue_key, author, question) values ('CENS-1', $1, $2)
			returning id::text, created_at`, actorJSON(t, alice), question)
	}
	first, second := ask("Ready?"), ask("Shipped?")
	backfillInboxOnce(t, writes.database)

	handOn := func(asked olderWrite, to string, by model.Actor) model.Event {
		return writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
			var at time.Time
			err := tx.QueryRow(ctx, `
				update asks set asked_of = $2, asked_of_by = $3, asked_of_at = now() where id = $1::uuid
				returning asked_of_at`, asked.id, to, by.ID).Scan(&at)
			return model.Event{IssueKey: new("CENS-1"), Type: "ask.asked_of", Actor: by, Payload: model.AskEventPayload{Ask: model.Ask{
				ID: asked.id, IssueKey: new("CENS-1"), Author: alice, CreatedAt: asked.at, AskedOf: &to, AskedOfBy: &by.ID, AskedOfAt: &at,
			}}}, err
		})
	}
	fromLaptop := model.Actor{Kind: "user", ID: "bob", Origin: &model.ActorOrigin{Host: "laptop"}, Proven: true}
	toCarol := handOn(first, "carol", fromLaptop)
	toDave := handOn(second, "dave", bob)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 2 || queued[0] != toCarol.ID || queued[1] != toDave.ID {
		t.Fatalf("the queue holds %v after the older build's two hand-ons, want %d and %d", queued, toCarol.ID, toDave.ID)
	}

	backfillInboxOnce(t, writes.database)
	for _, moved := range []struct {
		ask, to string
		event   int64
		by      model.Actor
	}{{first.id, "carol", toCarol.ID, fromLaptop}, {second.id, "dave", toDave.ID, bob}} {
		what := "the hand-on to " + moved.to
		requireStands(t, writes.database, what, moved.event,
			graphstore.KindAsk, moved.ask, graphstore.TupleDeliveredTo, graphstore.KindPerson, moved.to)
		requireMadeBy(t, writes.database, what, moved.by,
			graphstore.KindAsk, moved.ask, graphstore.TupleDeliveredTo, graphstore.KindPerson, moved.to)
		requireStands(t, writes.database, what, moved.event,
			graphstore.KindPerson, moved.to, graphstore.TupleParticipatesIn, graphstore.KindAsk, moved.ask)
		requireMadeBy(t, writes.database, what, moved.by,
			graphstore.KindPerson, moved.to, graphstore.TupleParticipatesIn, graphstore.KindAsk, moved.ask)
	}
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the backfill, want none", queued)
	}
	requireTheThreadsAgree(t, writes.database, "after the backfill of the two hand-ons")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R5: a mention "runs from the comment, issue message or document block that holds it to the
// identity it points at", and R4: participation "holds every thread they were mentioned or
// addressed in without writing in it". This release's edit of a comment states the mentions tuple
// to each identity its new text names and each newly named person's participates_in in the
// comment's thread, under the edit's event, and delivers nothing (api's editComment).
//
// alice's comment is stated by the backfill. A build of the release before then edits it to name
// dave and an agent's session; that build states no mention of either and stores no row of dave's,
// and the comment's marker marks its pointers, which no edit moves, so only the edit's event, which
// the trigger queues, tells the backfill. The backfill states the comment's mentions tuples to dave
// and to the session and dave's participation in the comment's thread under the edit's event, no
// delivered_to to either, and no participation of alice's from the edit, who wrote it. A second run
// appends nothing. Its control is the queue's edits left out (writeQueuedInboxEvents): the comment
// names nobody.
func TestTheBackfillStatesThePeopleAnOlderBuildsEditOfACommentNames(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	thread := writeAsAnOlderBuild(t, writes, "comment.created", alice, `
		insert into comments (issue_key, author, body) values ('CENS-1', $1, 'Is the copy final?')
		returning id::text, created_at`, actorJSON(t, alice))
	backfillInboxOnce(t, writes.database)

	const body = "Is the copy final? Over to dispatch://person/" + daveAddress + " for it, with dispatch://agent/" + mentionedSession + "."
	edited := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		_, err := tx.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1::uuid`, thread.id, body)
		return model.Event{IssueKey: new("CENS-1"), Type: "comment.edited", Actor: alice,
			Payload: map[string]any{"id": thread.id, "body": body}}, err
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != edited.ID {
		t.Fatalf("the queue holds %v after the older build's edit, want its comment.edited %d alone", queued, edited.ID)
	}

	backfillInboxOnce(t, writes.database)
	for _, named := range []struct{ kind, id string }{{graphstore.KindPerson, daveAddress}, {graphstore.KindSession, mentionedSession}} {
		requireStands(t, writes.database, "the edit's mention", edited.ID,
			graphstore.KindComment, thread.id, graphstore.TupleMentions, named.kind, named.id)
		if asserted, under := newestOf(t, writes.database, graphstore.KindComment, thread.id, graphstore.TupleDeliveredTo, named.kind, named.id); asserted {
			t.Errorf("the edit delivered comment %s to %s %s under event %d, want no delivery: an edit delivers nothing", thread.id, named.kind, named.id, under)
		}
	}
	requireStands(t, writes.database, "the edit's mention", edited.ID,
		graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindComment, thread.id)
	var aliceUnderEdit int
	if err := writes.database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples
		where from_kind = $1 and from_id = 'alice' and kind = $2 and source_event = $3
	`, graphstore.KindPerson, graphstore.TupleParticipatesIn, edited.ID).Scan(&aliceUnderEdit); err != nil {
		t.Fatalf("read alice's participation under the edit: %v", err)
	}
	if aliceUnderEdit != 0 {
		t.Errorf("the edit stated %d participates_in of alice, who wrote it, want none", aliceUnderEdit)
	}
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the backfill, want none", queued)
	}
	requireTheThreadsAgree(t, writes.database, "after the backfill of the edit")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R4: participation "holds every thread they were mentioned or addressed in without writing in
// it", whichever pass states the mention first. A re-index of a comment's text at the sentinel -
// the scope re-index a text that writes a `#id` owes when its document's question blocks move
// (refs.ReindexScopeSource) - states the mention of each person the text names that the store
// holds none of, and no participation, since no event records it.
//
// alice's comment is stated by the backfill. A build of the release before then edits it to name
// dave and to write a `#id`; the trigger queues the edit's event. The scope re-index of the comment
// runs before any pass reads that event and states dave's mention at the sentinel. The backfill's
// pass over the queue then finds dave's mention standing and dave taking no part in the comment's
// thread, and states his participation in it under the edit's event, beside his mention under that
// event, which explains it to the census of user_threads (mentioned_alone). That census reads no
// difference, the queue empties, and a second run appends nothing. Its control is the pass
// deciding on the standing mention alone (writeOlderEdit): it states nothing of dave, who never
// takes part.
func TestAPersonAnOlderBuildsEditNamesTakesPartThoughAReindexStatedTheMentionFirst(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	thread := writeAsAnOlderBuild(t, writes, "comment.created", alice, `
		insert into comments (issue_key, author, body) values ('CENS-1', $1, 'Is the copy final?')
		returning id::text, created_at`, actorJSON(t, alice))
	backfillInboxOnce(t, writes.database)

	const body = "Is the copy final? Over to dispatch://person/" + daveAddress + " for it, as #q1 asks."
	edited := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		_, err := tx.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1::uuid`, thread.id, body)
		return model.Event{IssueKey: new("CENS-1"), Type: "comment.edited", Actor: alice,
			Payload: map[string]any{"id": thread.id, "body": body}}, err
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != edited.ID {
		t.Fatalf("the queue holds %v after the older build's edit, want its comment.edited %d alone", queued, edited.ID)
	}
	if indexed, err := refs.ReindexScopeSource(ctx, writes.database.Pool, graphstore.KindComment, thread.id, writersSizingOrigins); err != nil || !indexed {
		t.Fatalf("the scope re-index of the edited comment = %v (%v), want it re-indexed", indexed, err)
	}
	requireStands(t, writes.database, "the scope re-index", graphstore.NoEvent,
		graphstore.KindComment, thread.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
	if asserted, under := newestOf(t, writes.database, graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindComment, thread.id); asserted {
		t.Fatalf("dave takes part in the comment's thread under event %d before the backfill reads the edit: this test proves nothing", under)
	}

	backfillInboxOnce(t, writes.database)
	requireStands(t, writes.database, "the edit's participation", edited.ID,
		graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindComment, thread.id)
	requireStands(t, writes.database, "the edit's mention", edited.ID,
		graphstore.KindComment, thread.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the backfill, want none", queued)
	}
	requireTheThreadsAgree(t, writes.database, "after the scope re-index and the backfill of the edit")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R5 and R4 of an issue message, as of a comment: this release's edit of an issue message states
// the mentions tuple to each identity its new text names and each newly named person's
// participates_in in the message's thread, under the edit's event, and delivers nothing (api's
// editMessage, editMentionParticipation).
//
// alice's issue message and bob's reply to it, written as a build of the release before writes
// them, are stated by the backfill, which names each one's node on its row (writeMessages): the
// message's marker, which no edit moves. That build then edits bob's reply to name dave and an
// agent's session, and states no mention of either; only the edit's event, which the trigger
// queues, tells the backfill. The backfill states the reply's mentions tuples to dave and to the
// session under the edit's event, dave's participation in the reply's thread, whose root is
// alice's message, and in no thread whose root is the reply, and no delivered_to to either. The
// queue empties, the census of user_threads reads no difference, and a second run appends nothing.
// Its control is the queue's message edits left out of the pass (olderEditedItems holding
// comment.edited alone): the reply names nobody and dave takes part in nothing.
func TestTheBackfillStatesThePeopleAnOlderBuildsEditOfAnIssueMessageNames(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	root := writeAsAnOlderBuild(t, writes, "message.created", alice, `
		insert into messages (issue_key, author, body) values ('CENS-1', $1, 'Is the copy final?')
		returning id::text, created_at`, actorJSON(t, alice))
	reply := writeAsAnOlderBuild(t, writes, "message.answered", bob, `
		insert into messages (issue_key, author, body, in_reply_to) values ('CENS-1', $1, 'Nearly.', $2::uuid)
		returning id::text, created_at`, actorJSON(t, bob), root.id)
	backfillInboxOnce(t, writes.database)
	var named bool
	if err := writes.database.Pool.QueryRow(ctx, `select exists (select 1 from message_nodes where message_id = $1::uuid and node_kind is not null)`, reply.id).Scan(&named); err != nil || !named {
		t.Fatalf("after the backfill bob's reply %s names its node %t (%v), want it named: this test proves nothing", reply.id, named, err)
	}

	const body = "Nearly. Over to dispatch://person/" + daveAddress + " for it, with dispatch://agent/" + mentionedSession + "."
	edited := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		_, err := tx.Exec(ctx, `update messages set body = $2, edited_at = now() where id = $1::uuid`, reply.id, body)
		return model.Event{IssueKey: new("CENS-1"), Type: "message.edited", Actor: bob,
			Payload: map[string]any{"id": reply.id, "body": body}}, err
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != edited.ID {
		t.Fatalf("the queue holds %v after the older build's edit, want its message.edited %d alone", queued, edited.ID)
	}

	backfillInboxOnce(t, writes.database)
	for _, mentioned := range []struct{ kind, id string }{{graphstore.KindPerson, daveAddress}, {graphstore.KindSession, mentionedSession}} {
		requireStands(t, writes.database, "the edit's mention", edited.ID,
			graphstore.KindMessage, reply.id, graphstore.TupleMentions, mentioned.kind, mentioned.id)
		if asserted, under := newestOf(t, writes.database, graphstore.KindMessage, reply.id, graphstore.TupleDeliveredTo, mentioned.kind, mentioned.id); asserted {
			t.Errorf("the edit delivered message %s to %s %s under event %d, want no delivery: an edit delivers nothing", reply.id, mentioned.kind, mentioned.id, under)
		}
	}
	requireStands(t, writes.database, "the edit's participation", edited.ID,
		graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindMessage, root.id)
	requireEnded(t, writes.database, "the edit's participation", graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindMessage, reply.id)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the backfill, want none", queued)
	}
	requireTheThreadsAgree(t, writes.database, "after the backfill of the message's edit")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R5: a mention follows the text that holds it, and R4: participation outlives the mention that
// brought it. This release's edit of a comment retracts the mention of each identity its new text
// no longer names, and its delete, which leaves the comment no text, the mention of each identity
// its text named, each under the write's own event; neither retracts the mention of a delivery
// route of the comment (its comment_mentions rows), delivers anything, or ends anybody's part in
// the thread (api's editComment and deleteComment, refs' unnamedMentions).
//
// alice's comment, written as a build of the release before writes it, names dave and the reviewer
// role and routes its delivery to an agent's session; the backfill states the three mentions, and
// dave's delivery and part in the comment's thread, under the comment's event. That build then
// edits the comment to name dave alone, and then deletes it, each event carrying the comment as the
// write left it - the delete's with an empty body - and the trigger queues each. Once the edit is
// caught up, the newest mention of the role is a retraction under the edit's event, and dave's and
// the session's stand; once the delete is, the newest mention of dave is a retraction under the
// delete's event, the session's route still stands, and dave keeps the comment's delivery and his
// part in its thread. The queue empties, the census of user_threads reads no difference, and a
// second run appends nothing. Its control is writeOlderEdit appending no retraction (its
// refs.ItemUnnamedMentions left out): the role's mention stays current after the edit, and dave's
// after the delete.
func TestTheCatchUpRetractsWhatAnOlderBuildsEditAndDeleteOfACommentTakeOut(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	const named = "Over to dispatch://person/" + daveAddress + " and dispatch://role/reviewer for the copy."
	routes := []model.Mention{{Target: "session:" + routedSession, Delivery: "btw"}}
	var comment olderWrite
	created := writes.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if err := tx.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ('CENS-1', $1, $2)
			returning id::text, created_at`, actorJSON(t, alice), named).Scan(&comment.id, &comment.at); err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, $2, $3)
		`, comment.id, routes[0].Target, routes[0].Delivery); err != nil {
			return model.Event{}, err
		}
		return model.Event{IssueKey: new("CENS-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: comment.id, IssueKey: new("CENS-1"), Author: alice, Body: named, CreatedAt: comment.at, Mentions: routes,
		}}}, nil
	})
	comment.event = created.ID
	backfillInboxOnce(t, writes.database)
	for _, identity := range []struct{ kind, id string }{{graphstore.KindPerson, daveAddress}, {graphstore.KindRole, "reviewer"}} {
		requireStands(t, writes.database, "the backfill of the comment", comment.event,
			graphstore.KindComment, comment.id, graphstore.TupleMentions, identity.kind, identity.id)
	}
	requireCurrent(t, writes.database, "the backfill of the comment's route",
		graphstore.KindComment, comment.id, graphstore.TupleMentions, graphstore.KindSession, routedSession)

	const kept = "Over to dispatch://person/" + daveAddress + " for the copy."
	edited := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		var editedAt time.Time
		if err := tx.QueryRow(ctx, `
			update comments set body = $2, edited_at = now() where id = $1::uuid returning edited_at
		`, comment.id, kept).Scan(&editedAt); err != nil {
			return model.Event{}, err
		}
		stamp := editedAt.UTC().Format(time.RFC3339Nano)
		return model.Event{IssueKey: new("CENS-1"), Type: "comment.edited", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: comment.id, IssueKey: new("CENS-1"), Author: alice, Body: kept, EditedAt: &stamp, CreatedAt: comment.at, Mentions: routes,
		}}}, nil
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != edited.ID {
		t.Fatalf("the queue holds %v after the older build's edit, want its comment.edited %d alone", queued, edited.ID)
	}
	backfillInboxOnce(t, writes.database)
	requireRetracted(t, writes.database, "the edit's retraction", edited.ID,
		graphstore.KindComment, comment.id, graphstore.TupleMentions, graphstore.KindRole, "reviewer")
	requireStands(t, writes.database, "the edit, which names dave still", comment.event,
		graphstore.KindComment, comment.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
	requireCurrent(t, writes.database, "the comment's route after the edit",
		graphstore.KindComment, comment.id, graphstore.TupleMentions, graphstore.KindSession, routedSession)

	deleted := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		var deletedAt time.Time
		if err := tx.QueryRow(ctx, `
			update comments set body = '', deleted_at = now(), deleted_by = $2 where id = $1::uuid returning deleted_at
		`, comment.id, actorJSON(t, alice)).Scan(&deletedAt); err != nil {
			return model.Event{}, err
		}
		deletedBy := alice
		return model.Event{IssueKey: new("CENS-1"), Type: "comment.deleted", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: comment.id, IssueKey: new("CENS-1"), Author: alice, CreatedAt: comment.at, DeletedAt: &deletedAt, DeletedBy: &deletedBy, Mentions: routes,
		}}}, nil
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != deleted.ID {
		t.Fatalf("the queue holds %v after the older build's delete, want its comment.deleted %d alone", queued, deleted.ID)
	}
	backfillInboxOnce(t, writes.database)
	requireRetracted(t, writes.database, "the delete's retraction", deleted.ID,
		graphstore.KindComment, comment.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
	requireRetracted(t, writes.database, "the edit's retraction, which the delete leaves", edited.ID,
		graphstore.KindComment, comment.id, graphstore.TupleMentions, graphstore.KindRole, "reviewer")
	requireCurrent(t, writes.database, "the comment's route after the delete",
		graphstore.KindComment, comment.id, graphstore.TupleMentions, graphstore.KindSession, routedSession)
	requireStands(t, writes.database, "dave's delivery after the delete", comment.event,
		graphstore.KindComment, comment.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, daveAddress)
	requireStands(t, writes.database, "dave's part in the thread after the delete", comment.event,
		graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindComment, comment.id)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the backfill, want none", queued)
	}
	requireTheThreadsAgree(t, writes.database, "after the backfill of the edit and the delete")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R5 and R4 of an issue message, as of a comment: this release's edit of an issue message retracts
// the mention of each identity its new text no longer names, and its delete, which leaves the
// message no text, the mention of each identity its text named, each under the write's own event,
// with no delivery and no participation ended (api's editMessage and deleteMessage).
//
// bob's issue message, written as a build of the release before writes it, names dave and an
// agent's session; the backfill states both mentions, and dave's delivery and part in the message's
// thread, under the message's event. That build then edits the message to name dave alone, and then
// deletes it, each event carrying the message as the write left it - the delete's with an empty body
// - and the trigger queues each. Once the edit is caught up, the newest mention of the session is a
// retraction under the edit's event and dave's stands; once the delete is, the newest mention of
// dave is a retraction under the delete's event, and dave keeps the message's delivery and his part
// in its thread. The queue empties, the census of user_threads reads no difference, and a second run
// appends nothing. Its control is writeOlderEdit appending no retraction (its
// refs.ItemUnnamedMentions left out): the session's mention stays current after the edit, and
// dave's after the delete.
func TestTheCatchUpRetractsWhatAnOlderBuildsEditAndDeleteOfAnIssueMessageTakeOut(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	const named = "For dispatch://person/" + daveAddress + " to read, with dispatch://agent/" + mentionedSession + "."
	message := writeAsAnOlderBuild(t, writes, "message.created", bob, `
		insert into messages (issue_key, author, body) values ('CENS-1', $1, $2)
		returning id::text, created_at`, actorJSON(t, bob), named)
	backfillInboxOnce(t, writes.database)
	for _, identity := range []struct{ kind, id string }{{graphstore.KindPerson, daveAddress}, {graphstore.KindSession, mentionedSession}} {
		requireStands(t, writes.database, "the backfill of the message", message.event,
			graphstore.KindMessage, message.id, graphstore.TupleMentions, identity.kind, identity.id)
	}

	const kept = "For dispatch://person/" + daveAddress + " to read."
	edited := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		var editedAt time.Time
		if err := tx.QueryRow(ctx, `
			update messages set body = $2, edited_at = now() where id = $1::uuid returning edited_at
		`, message.id, kept).Scan(&editedAt); err != nil {
			return model.Event{}, err
		}
		return model.Event{IssueKey: new("CENS-1"), Type: "message.edited", Actor: bob, Payload: model.MessageEventPayload{Message: model.Message{
			ID: message.id, IssueKey: new("CENS-1"), Author: bob, Body: kept, CreatedAt: message.at, EditedAt: &editedAt,
		}}}, nil
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != edited.ID {
		t.Fatalf("the queue holds %v after the older build's edit, want its message.edited %d alone", queued, edited.ID)
	}
	backfillInboxOnce(t, writes.database)
	requireRetracted(t, writes.database, "the edit's retraction", edited.ID,
		graphstore.KindMessage, message.id, graphstore.TupleMentions, graphstore.KindSession, mentionedSession)
	requireStands(t, writes.database, "the edit, which names dave still", message.event,
		graphstore.KindMessage, message.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)

	deleted := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		var deletedAt time.Time
		if err := tx.QueryRow(ctx, `
			update messages set body = '', deleted_at = now(), deleted_by = $2 where id = $1::uuid returning deleted_at
		`, message.id, actorJSON(t, bob)).Scan(&deletedAt); err != nil {
			return model.Event{}, err
		}
		deletedBy := bob
		return model.Event{IssueKey: new("CENS-1"), Type: "message.deleted", Actor: bob, Payload: model.MessageEventPayload{Message: model.Message{
			ID: message.id, IssueKey: new("CENS-1"), Author: bob, CreatedAt: message.at, DeletedAt: &deletedAt, DeletedBy: &deletedBy,
		}}}, nil
	})
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != deleted.ID {
		t.Fatalf("the queue holds %v after the older build's delete, want its message.deleted %d alone", queued, deleted.ID)
	}
	backfillInboxOnce(t, writes.database)
	requireRetracted(t, writes.database, "the delete's retraction", deleted.ID,
		graphstore.KindMessage, message.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
	requireRetracted(t, writes.database, "the edit's retraction, which the delete leaves", edited.ID,
		graphstore.KindMessage, message.id, graphstore.TupleMentions, graphstore.KindSession, mentionedSession)
	requireStands(t, writes.database, "dave's delivery after the delete", message.event,
		graphstore.KindMessage, message.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, daveAddress)
	requireStands(t, writes.database, "dave's part in the thread after the delete", message.event,
		graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindMessage, message.id)
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("the queue holds %v after the backfill, want none", queued)
	}
	requireTheThreadsAgree(t, writes.database, "after the backfill of the message's edit and delete")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R4: a person a thread's text names takes part in it, and R2: an ask that falls through to its
// project's default reaches whoever that default is. This release's edit of a comment in the thread
// of such an ask takes the project's owner lock shared before it reads who takes part in the thread
// (api's editMentionParticipation, inboxwrite.HoldAskDefault), and a move of the default takes it
// exclusive before it reads anything (putProjectDefaultAssignee): so the move reads the
// participation the edit states, or the edit runs once the move has committed. The catch-up of an
// older build's edit of such a comment takes the same lock, before any asks row
// (writeQueuedInboxEvents' step 2).
//
// carol's question on CENS-1, which nobody holds, falls through to project CENS's default, dave, and
// bob writes a comment in its thread, both as a build of the release before writes them, and the
// backfill states them; that build then edits bob's comment to name dave, and the trigger queues the
// edit. The catch-up of the edit and this release's move of the default to erin race, the
// interleaving forced rather than hoped for, as api's
// TestAMoveOfTheDefaultTakesTurnsWithEveryWriteThatDecidesWhoAnAskWaitsOn forces its own: each runs on
// a connection of its own, so the backend it runs on is known; a transaction holds what the first
// write needs after it has read what it decides on and before it commits, and the second is then
// started and has to queue behind the first. Either way round, dave, whom the edit names, takes part
// in the ask's thread from the edit, and the ask stands delivered to erin and not to dave. A catch-up
// that took no hold on the project lets the second write answer while the first had not committed,
// and the test fails there: the move, run in the catch-up's middle, would end dave's part in the
// thread with a retraction newer than the edit's participation, which it could not read yet.
func TestAMoveOfTheDefaultTakesTurnsWithTheCatchUpOfAnOlderBuildsEditInItsAsksThread(t *testing.T) {
	ctx := context.Background()
	const erinAddress = "erin@example.com"
	type raced struct {
		writes       addressingWrites
		ask, comment olderWrite
		edited       model.Event
	}
	// fallingThrough writes, on a database of its own, carol's question and bob's comment in its
	// thread, backfills them, and writes that build's edit of the comment naming dave.
	fallingThrough := func(t *testing.T) raced {
		t.Helper()
		race := raced{writes: newAddressingWrites(t)}
		if _, err := race.writes.database.Pool.Exec(ctx, `update projects set default_assignee = $1 where key = 'CENS'`, daveAddress); err != nil {
			t.Fatalf("make dave project CENS's default: %v", err)
		}
		race.writes.createIssue(t, "CENS-1", 1, "U", alice)
		race.ask = writeAsAnOlderBuild(t, race.writes, "ask.opened", carol, `
			insert into asks (issue_key, author, question) values ('CENS-1', $1, 'Is the copy final?')
			returning id::text, created_at`, actorJSON(t, carol))
		race.comment = writeAsAnOlderBuild(t, race.writes, "comment.created", bob, `
			insert into comments (issue_key, author, body, ask_id) values ('CENS-1', $1, 'Checking.', $2::uuid)
			returning id::text, created_at`, actorJSON(t, bob), race.ask.id)
		backfillInboxOnce(t, race.writes.database)
		requireStands(t, race.writes.database, "the backfill of carol's question", race.ask.event,
			graphstore.KindAsk, race.ask.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, daveAddress)
		const body = "Checking with dispatch://person/" + daveAddress + "."
		race.edited = writeAsTheReleaseBefore(t, race.writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
			var editedAt time.Time
			if err := tx.QueryRow(ctx, `
				update comments set body = $2, edited_at = now() where id = $1::uuid returning edited_at
			`, race.comment.id, body).Scan(&editedAt); err != nil {
				return model.Event{}, err
			}
			stamp := editedAt.UTC().Format(time.RFC3339Nano)
			return model.Event{IssueKey: new("CENS-1"), Type: "comment.edited", Actor: bob, Payload: model.CommentEventPayload{Comment: model.Comment{
				ID: race.comment.id, IssueKey: new("CENS-1"), AskID: new(race.ask.id), Author: bob, Body: body, EditedAt: &stamp,
				CreatedAt: race.comment.at,
			}}}, nil
		})
		if queued := queuedEvents(t, race.writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != race.edited.ID {
			t.Fatalf("the queue holds %v after the older build's edit, want its comment.edited %d alone", queued, race.edited.ID)
		}
		return race
	}
	// catchUp starts the pass over the queue alone on a connection of its own (startRun), and
	// answers its backend and the error it ends with.
	catchUp := func(t *testing.T, database *store.Store) func() (uint32, <-chan error) {
		pass := inboxPassOf(t, inboxEventsKind)
		return func() (uint32, <-chan error) {
			pid, answered := startRun(t, database, func(ctx context.Context, database *store.Store) (BackfillReport, error) {
				done, err := runInboxPass(ctx, database, pass, &storeGrowth{})
				return BackfillReport{Kinds: []KindBackfill{done}}, err
			})
			ended := make(chan error, 1)
			go func() { ended <- (<-answered).err }()
			return pid, ended
		}
	}
	// moveToErin starts this release's move of project CENS's default to erin on a connection of its
	// own (moveTheDefault), and answers its backend and the error it ends with.
	moveToErin := func(t *testing.T, writes addressingWrites) func() (uint32, <-chan error) {
		return func() (uint32, <-chan error) {
			mover := storetest.SingleConnection(t, writes.database)
			var pid uint32
			if err := mover.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the move's backend: %v", err)
			}
			ended := make(chan error, 1)
			go func() { ended <- moveTheDefault(context.Background(), mover, writes.broker, erinAddress, alice) }()
			return pid, ended
		}
	}
	// takeTurns starts first, waits for it to queue behind holder, starts second, waits for that to
	// queue too - behind holder, or behind first, which holds what second must take turns at - lets
	// holder go, and waits for both to end. early says what second answering before holder went
	// means. holder goes however takeTurns ends, so a write still queued behind it when a check fails
	// finishes before its connection's cleanup closes it.
	takeTurns := func(t *testing.T, holder pgx.Tx, first, second func() (uint32, <-chan error), early string) {
		t.Helper()
		defer func() { _ = holder.Rollback(context.Background()) }()
		firstPid, firstEnded := first()
		if answer, answered := storetest.WaitForQueuedBehind(t, holder, firstPid, firstEnded); answered {
			t.Fatalf("the first write answered (%v) before it reached the hold", answer)
		}
		secondPid, secondEnded := second()
		if answer, answered := storetest.WaitForQueuedBehind(t, holder, secondPid, secondEnded); answered {
			t.Fatalf("%s answered (%v)", early, answer)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let the first write go: %v", err)
		}
		for index, ended := range []<-chan error{firstEnded, secondEnded} {
			select {
			case err := <-ended:
				if err != nil {
					t.Fatalf("write %d failed: %v", index+1, err)
				}
			case <-time.After(lockstep.Wait):
				t.Fatalf("write %d did not answer within %s of the hold going", index+1, lockstep.Wait)
			}
		}
	}
	begin := func(t *testing.T, database *store.Store) pgx.Tx {
		t.Helper()
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder: %v", err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		return holder
	}
	// requireTheEditsPartStands fails unless dave takes part in the ask's thread from the edit,
	// whose mention of him stands, and the ask stands delivered to erin, whom the move made its
	// default, and not to dave.
	requireTheEditsPartStands := func(t *testing.T, race raced) {
		t.Helper()
		database := race.writes.database
		requireStands(t, database, "the edit's mention", race.edited.ID,
			graphstore.KindComment, race.comment.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
		requireStands(t, database, "dave's part in the ask's thread, which the edit states", race.edited.ID,
			graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindAsk, race.ask.id)
		var moved int64
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(max(id), 0) from events where type = 'settings.project_default_assignee.updated'
		`).Scan(&moved); err != nil || moved == 0 {
			t.Fatalf("read the move's event: %d (%v)", moved, err)
		}
		requireStands(t, database, "the move's delivery", moved,
			graphstore.KindAsk, race.ask.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, erinAddress)
		requireEnded(t, database, "the move's delivery", graphstore.KindAsk, race.ask.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, daveAddress)
		if queued := queuedEvents(t, database, "events_inbox_owed"); len(queued) != 0 {
			t.Errorf("the queue holds %v after the catch-up, want none", queued)
		}
	}

	// The catch-up stops at its last statement, the delete of the queue rows it took, after it
	// stated dave's mention and his part in the ask's thread: the holder takes the queue in a mode
	// that admits the batch's `for no key update` of its rows and not their delete.
	t.Run("the catch-up of the edit, then a move of the default", func(t *testing.T) {
		race := fallingThrough(t)
		holder := begin(t, race.writes.database)
		if _, err := holder.Exec(ctx, `lock table events_inbox_owed in share mode`); err != nil {
			t.Fatalf("hold the deletes of the queue: %v", err)
		}
		takeTurns(t, holder, catchUp(t, race.writes.database), moveToErin(t, race.writes),
			"the move of the default, sent while the catch-up of the edit, which stated dave's part in the ask's thread, had not committed,")
		requireTheEditsPartStands(t, race)
	})

	// The move stops at the ask's row, which it locks once it holds the project's lock exclusive and
	// before it reads who takes part in the ask's thread (inboxwrite.QueueMoveWaiting); the catch-up
	// then waits for it at that lock, before it reads who takes part, and states dave's part once the
	// move has ended the part the default gave him.
	t.Run("a move of the default, then the catch-up of the edit", func(t *testing.T) {
		race := fallingThrough(t)
		holder := begin(t, race.writes.database)
		if _, err := holder.Exec(ctx, `select 1 from asks where id = $1::uuid for no key update`, race.ask.id); err != nil {
			t.Fatalf("hold the ask's row: %v", err)
		}
		takeTurns(t, holder, moveToErin(t, race.writes), catchUp(t, race.writes.database),
			"the catch-up of the edit, sent while the move of the default its ask falls through to had not committed,")
		requireTheEditsPartStands(t, race)
	})
}

// moveTheDefault moves project CENS's default assignee to login, made by by, as this release's
// putProjectDefaultAssignee moves it, in one transaction on database: the project's owner lock,
// exclusive, and the default it moves from with the transaction's moment, read under it
// (store.LockOwnerAndRead); the row's update; the settings.project_default_assignee.updated that
// records it; and right after that event the move of who each open ask that falls through to the
// default waits on (inboxwrite.QueueMoveWaiting, inboxwrite.DefaultMoved). It answers the write's
// error rather than failing a test, so it runs off the test's goroutine.
func moveTheDefault(ctx context.Context, database *store.Store, broker *events.Broker, login string, by model.Actor) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the move of the default: %w", err)
	}
	defer tx.Rollback(ctx)
	var previous string
	var at time.Time
	if err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner("CENS"), `
		select default_assignee, now() from projects where key = $1
	`, []any{"CENS"}, &previous, &at); err != nil {
		return fmt.Errorf("read the default the move moves from: %w", err)
	}
	if _, err := tx.Exec(ctx, `update projects set default_assignee = $2 where key = $1`, "CENS", login); err != nil {
		return fmt.Errorf("move the default: %w", err)
	}
	moved, err := broker.Append(ctx, tx, model.Event{ProjectKey: new("CENS"), Type: "settings.project_default_assignee.updated", Actor: by,
		Payload: map[string]any{"project": "CENS", "assignee": login, "thread_logins": []string{previous, login}}})
	if err != nil {
		return fmt.Errorf("append the move of the default: %w", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return inboxwrite.QueueMoveWaiting(b, inboxwrite.DefaultMoved("CENS", at, by), moved.ID)
	}); err != nil {
		return fmt.Errorf("move who the asks that fall through to the default wait on: %w", err)
	}
	return tx.Commit(ctx)
}

// R9's tick catch-up is the backfill's for a row it reaches only once a run of this build's
// backfill has recorded its horizon (backfillRan): a build of rule 2 reads no cursor or horizon
// of rule 1. The release before this one is of the marking rule
// before this build's, and its backfill-graph-store records a horizon of that rule
// (graph_backfill_horizon) having walked none of the inbox's passes, so a database whose one
// horizon is of that rule has had no run of this backfill: what a build before this one left owed
// is still the backfill's, which takes the tables in one walk.
//
// A build of the release before edits alice's comment, and the trigger of migration 20261122100123
// queues the edit's event. With a horizon of the rule before alone, the edit owes the block-index
// tick nothing (EventsOweObjectPass) and the tick's catch-up (CatchUpOwedRows) marks nothing and
// leaves the queue as it was. Once a horizon of this build's rule is recorded, the same edit owes
// the tick its catch-up, which takes the event off the queue. Its control is backfillRan reading a
// horizon of any rule: the edit owes the tick at once, and the first catch-up takes it.
func TestAHorizonOfTheMarkingRuleBeforeIsNoRunOfThisBuildsBackfill(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	comment := writeAsAnOlderBuild(t, writes, "comment.created", alice, `
		insert into comments (issue_key, author, body) values ('CENS-1', $1, 'Is the copy final?')
		returning id::text, created_at`, actorJSON(t, alice))
	after := newestEventID(t, writes.database)
	const body = "Is the copy final? Over to dispatch://person/" + daveAddress + " for it."
	edited := writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		_, err := tx.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1::uuid`, comment.id, body)
		return model.Event{IssueKey: new("CENS-1"), Type: "comment.edited", Actor: alice,
			Payload: map[string]any{"id": comment.id, "body": body}}, err
	})
	recordHorizon := func(rule int) {
		t.Helper()
		if _, err := writes.database.Pool.Exec(ctx, `
			insert into graph_backfill_horizon (marking_rule, event_id) values ($1, $2)
			on conflict (marking_rule) do update set event_id = excluded.event_id, recorded_at = now()
		`, rule, edited.ID); err != nil {
			t.Fatalf("record a horizon of marking rule %d: %v", rule, err)
		}
	}

	recordHorizon(refs.BlockIndexMarkingRule - 1)
	if eventsOwe(t, writes.database, after, edited.ID) {
		t.Errorf("with a horizon of marking rule %d alone the older build's edit owes the tick's catch-up, want nothing owed before this build's backfill ran",
			refs.BlockIndexMarkingRule-1)
	}
	caught, err := CatchUpOwedRows(ctx, writes.database)
	if err != nil {
		t.Fatalf("catch the inbox's rows up over a horizon of the rule before: %v", err)
	}
	if caught.Rows != 0 || caught.More {
		t.Errorf("with a horizon of marking rule %d alone the tick's catch-up reports %#v, want nothing read", refs.BlockIndexMarkingRule-1, caught)
	}
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 1 || queued[0] != edited.ID {
		t.Errorf("with a horizon of marking rule %d alone the queue holds %v after the tick's catch-up, want the older build's edit %d still there",
			refs.BlockIndexMarkingRule-1, queued, edited.ID)
	}

	recordHorizon(refs.BlockIndexMarkingRule)
	if !eventsOwe(t, writes.database, after, edited.ID) {
		t.Errorf("with a horizon of this build's marking rule %d the older build's edit owes the tick's catch-up nothing, want it owed", refs.BlockIndexMarkingRule)
	}
	catchUpTheTick(t, writes.database, "over a horizon of this build's rule")
	if queued := queuedEvents(t, writes.database, "events_inbox_owed"); len(queued) != 0 {
		t.Errorf("with a horizon of this build's marking rule the queue holds %v after the tick's catch-up, want none", queued)
	}
}

// R5, R2 and R4 of a comment and an issue message a build before this one wrote before this
// release's schema reached the database, or before any backfill ran: such a build states no
// mention of an identity and stores no row of a person's (refs.TargetOf), so the item's text is
// the one record of whom it names, and the backfill reads it once, beside what each item owed its
// thread (writeCommentPointers, writeMessages), as this release's write of the same text states it.
//
// alice opens a thread, and bob replies naming dave; bob writes an issue message naming dave, an
// agent's session and a role; and carol writes a comment that names erin only in code, which names
// nobody. A person's address is an email address (text's personLoginPattern). The backfill states,
// under each item's own event: the mentions tuple to dave out of bob's reply, and to dave, the
// session and the role out of his message; the reply's delivered_to to dave, whom no row of the
// thread reached, and to alice, whom the old trigger reached; the message's delivered_to to dave;
// dave's participation in the thread's root and in the message; no delivered_to to the session or
// the role, which a mention reaches nothing of by itself in this release; and nothing to erin. A
// second run appends nothing, and the census of user_threads reads no difference: dave holds no
// row of either thread, and his participation is the mention's.
func TestTheBackfillStatesThePeopleAnOlderBuildsCommentsAndIssueMessagesName(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	thread := writeAsAnOlderBuild(t, writes, "comment.created", alice, `
		insert into comments (issue_key, author, body) values ('CENS-1', $1, 'Is the copy final?')
		returning id::text, created_at`, actorJSON(t, alice))
	reply := writeAsAnOlderBuild(t, writes, "comment.created", bob, `
		insert into comments (issue_key, author, body, reply_to)
		values ('CENS-1', $1, 'Nearly: over to dispatch://person/`+daveAddress+` to check.', $2)
		returning id::text, created_at`, actorJSON(t, bob), thread.id)
	message := writeAsAnOlderBuild(t, writes, "message.created", bob, `
		insert into messages (issue_key, author, body)
		values ('CENS-1', $1, 'For dispatch://person/`+daveAddress+` to read, with dispatch://agent/`+mentionedSession+` and dispatch://role/reviewer.')
		returning id::text, created_at`, actorJSON(t, bob))
	coded := writeAsAnOlderBuild(t, writes, "comment.created", carol, "insert into comments (issue_key, author, body) values ('CENS-1', $1, 'Spelled `dispatch://person/erin@example.com`.') returning id::text, created_at",
		actorJSON(t, carol))

	backfillInboxOnce(t, writes.database)
	requireStands(t, writes.database, "bob's reply", reply.event,
		graphstore.KindComment, reply.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
	for _, reached := range []string{daveAddress, "alice"} {
		requireStands(t, writes.database, "bob's reply", reply.event,
			graphstore.KindComment, reply.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, reached)
	}
	requireStands(t, writes.database, "bob's reply", reply.event,
		graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindComment, thread.id)
	requireStands(t, writes.database, "bob's message", message.event,
		graphstore.KindMessage, message.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
	requireStands(t, writes.database, "bob's message", message.event,
		graphstore.KindMessage, message.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, daveAddress)
	requireStands(t, writes.database, "bob's message", message.event,
		graphstore.KindPerson, daveAddress, graphstore.TupleParticipatesIn, graphstore.KindMessage, message.id)
	for _, identity := range []struct{ kind, id string }{{graphstore.KindSession, mentionedSession}, {graphstore.KindRole, "reviewer"}} {
		requireStands(t, writes.database, "bob's message", message.event,
			graphstore.KindMessage, message.id, graphstore.TupleMentions, identity.kind, identity.id)
		if asserted, under := newestOf(t, writes.database, graphstore.KindMessage, message.id, graphstore.TupleDeliveredTo, identity.kind, identity.id); asserted {
			t.Errorf("bob's message %s, which names %s %s, delivered to it under event %d, want no delivery a mention makes", message.id, identity.kind, identity.id, under)
		}
	}
	if asserted, _ := newestOf(t, writes.database, graphstore.KindComment, coded.id, graphstore.TupleMentions, graphstore.KindPerson, "erin@example.com"); asserted {
		t.Errorf("carol's comment %s, which spells erin's address only in code, mentions erin", coded.id)
	}
	requireTheThreadsAgree(t, writes.database, "after the backfill of the items naming people")
	requireASecondRunAppendsNothing(t, writes.database)
}

// R5's mention is made by the maker of the node that holds it (refs.ItemIdentityMentions), and
// what an item owed its thread by the person who wrote it (inboxwrite.Comment, inboxwrite.Message):
// the backfill reads the two off a comment's or an issue message's node and row
// (writeCommentPointers, writeMessages), each into an actor of its own. bob, proven by his
// browser's cookie and writing from his laptop, writes as a build of the release before a comment
// and an issue message that name dave, and each item's node is made by bob from his desk under a
// credential that proves nobody. No pass of the backfill makes a node whose maker differs from its
// row's author, so the test writes each node itself before the backfill runs, as a writer that
// wrote it meanwhile would, and the backfill keeps a node it finds as it finds it. Each item's
// mentions tuple to dave is made by its node's maker, with neither the author's mark nor his
// laptop, and its delivered_to to dave by its author, with his laptop and his mark.
func TestTheBackfillTellsTheMakerOfAnOlderBuildsItemsNodeFromItsAuthor(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	ctx := context.Background()
	fromLaptop := model.Actor{Kind: "user", ID: "bob", Origin: &model.ActorOrigin{Host: "laptop"}, Proven: true}
	fromDesk := model.Actor{Kind: "user", ID: "bob", Origin: &model.ActorOrigin{Host: "desk"}}
	comment := writeAsAnOlderBuild(t, writes, "comment.created", fromLaptop, `
		insert into comments (issue_key, author, body) values ('CENS-1', $1, 'Over to dispatch://person/`+daveAddress+` to check.')
		returning id::text, created_at`, actorJSON(t, fromLaptop))
	message := writeAsAnOlderBuild(t, writes, "message.created", fromLaptop, `
		insert into messages (issue_key, author, body) values ('CENS-1', $1, 'For dispatch://person/`+daveAddress+` to read.')
		returning id::text, created_at`, actorJSON(t, fromLaptop))
	commentNode, _ := graphstore.CommentFacts(nil, comment.id, fromDesk, comment.at, comment.event, "", "", "CENS", nil)
	messageNode := graphstore.MessageNode(message.id, "CENS", nil, fromDesk, message.at)
	if err := pgx.BeginFunc(ctx, writes.database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{commentNode, messageNode}, nil)
	}); err != nil {
		t.Fatalf("write the items' nodes, made by bob from his desk: %v", err)
	}

	backfillInboxOnce(t, writes.database)
	for _, item := range []struct {
		what, kind, id string
		event          int64
	}{{"bob's comment", graphstore.KindComment, comment.id, comment.event}, {"bob's message", graphstore.KindMessage, message.id, message.event}} {
		requireStands(t, writes.database, item.what, item.event,
			item.kind, item.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
		requireMadeBy(t, writes.database, item.what, fromDesk,
			item.kind, item.id, graphstore.TupleMentions, graphstore.KindPerson, daveAddress)
		requireStands(t, writes.database, item.what, item.event,
			item.kind, item.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, daveAddress)
		requireMadeBy(t, writes.database, item.what, fromLaptop,
			item.kind, item.id, graphstore.TupleDeliveredTo, graphstore.KindPerson, daveAddress)
	}
}

// mentionedSession is the agent's session the texts of these tests name, routedSession the one a
// comment's delivery route names and its text does not, and daveAddress the address of the person
// they name.
const (
	mentionedSession = "019a1c0b-3333-7000-8000-000000000042"
	routedSession    = "019a1c0b-4444-7000-8000-000000000043"
	daveAddress      = "dave@example.com"
)

// --- the marks an older build deletes the rows of: identity, turns and debt -----------------------

// snoozedAsks is a database of the inbox census whose issue CENS-1 holds, for each person of a
// test, an ask an older build opened, backfilled so the store holds its node, and that person's
// snooze of it as this release writes one (snoozeAsThisRelease): each ask by its person, the
// moment every snooze runs to, and each snooze's event.
type snoozedAsks struct {
	f       *inboxCensus
	asks    map[string]string
	until   time.Time
	snoozed map[string]int64
}

// snoozedByThisRelease writes snoozedAsks for logins on a database of its own (snoozeAsks).
func snoozedByThisRelease(t *testing.T, logins ...string) snoozedAsks {
	t.Helper()
	return snoozeAsks(t, newInboxCensus(t), logins...)
}

// snoozeAsks writes snoozedAsks for logins on f, each snooze in logins' order.
func snoozeAsks(t *testing.T, f *inboxCensus, logins ...string) snoozedAsks {
	t.Helper()
	snoozed := snoozedAsks{f: f, asks: map[string]string{}, snoozed: map[string]int64{},
		until: time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)}
	for _, login := range logins {
		snoozed.asks[login] = writeAsAnOlderBuild(t, f.writes, "ask.opened", bob, `
			insert into asks (issue_key, author, question) values ('CENS-1', $1, 'Ready?')
			returning id::text, created_at`, actorJSON(t, bob)).id
	}
	backfillInboxOnce(t, f.writes.database)
	for _, login := range logins {
		event, err := snoozeAsThisRelease(context.Background(), f.writes.database, f.writes.broker, login, snoozed.asks[login], snoozed.until, false)
		if err != nil {
			t.Fatalf("snooze %s's ask as this release does: %v", login, err)
		}
		snoozed.snoozed[login] = event
	}
	return snoozed
}

// olderDeletedSnoozes is snoozedByThisRelease with each snooze then deleted by the release before
// (unsnoozeAsTheReleaseBefore) in logins' order, so the queue holds a delete of each, oldest first.
func olderDeletedSnoozes(t *testing.T, logins ...string) snoozedAsks {
	t.Helper()
	snoozed := snoozedByThisRelease(t, logins...)
	for _, login := range logins {
		unsnoozeAsTheReleaseBefore(t, snoozed.f.writes, login, snoozed.asks[login])
	}
	return snoozed
}

// snoozeIn snoozes login's ask until until in tx as this release's writers write a snooze:
// login's marks lock first where marks is set, as a mark write under /api/v2 takes it
// (writeMarksIn), and none where it is not, as PUT /api/v1/me/asks/{id}/snooze takes none; then
// the ask's project's owner lock, CENS, before the row (snoozeAskIn); the row, marked at the
// snooze's moment; the user_state.updated that announces it; and the snoozed tuple from login's
// node under that event (graphstore.FromPerson). It answers the event's id.
func snoozeIn(ctx context.Context, tx pgx.Tx, broker *events.Broker, login, ask string, until time.Time, marks bool) (int64, error) {
	if marks {
		if err := store.LockPersonMarks(ctx, tx, login, store.MarksAlone); err != nil {
			return 0, err
		}
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner("CENS")); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		insert into user_ask_snooze (login, ask_id, snoozed_until, tuples_stored_at) values ($1, $2::uuid, $3, $3)
		on conflict (login, ask_id) do update set snoozed_until = excluded.snoozed_until, tuples_stored_at = excluded.tuples_stored_at
	`, login, ask, until); err != nil {
		return 0, fmt.Errorf("write %s's snooze of ask %s: %w", login, ask, err)
	}
	by := model.Actor{Kind: "user", ID: login}
	appended, err := broker.Append(ctx, tx, model.Event{
		ProjectKey: new("CENS"), Type: "user_state.updated", Actor: by,
		Payload: map[string]any{"login": login, "changed": []string{"snoozed"}},
	})
	if err != nil {
		return 0, fmt.Errorf("append %s's snooze: %w", login, err)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return 0, fmt.Errorf("read the moment of %s's snooze: %w", login, err)
	}
	if err := graphstore.FromPerson(ctx, tx, now, []graphstore.Tuple{{
		FromKind: graphstore.KindPerson, FromID: login, Kind: graphstore.TupleSnoozed, ToKind: graphstore.KindAsk, ToID: ask,
		At: until, Who: by, SourceEvent: appended.ID, Asserted: true,
	}}); err != nil {
		return 0, fmt.Errorf("state %s's snooze: %w", login, err)
	}
	return appended.ID, nil
}

// snoozeAsThisRelease is snoozeIn in a transaction of its own on database, committed. It answers
// the write's error rather than failing a test, so it runs off the test's goroutine.
func snoozeAsThisRelease(ctx context.Context, database *store.Store, broker *events.Broker, login, ask string, until time.Time, marks bool) (int64, error) {
	var event int64
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		event, err = snoozeIn(ctx, tx, broker, login, ask, until, marks)
		return err
	})
	return event, err
}

// unsnoozeAsTheReleaseBefore deletes login's snooze of ask as the release before's DELETE
// /api/v1/me/asks/{id}/snooze deletes it (writeAsTheReleaseBefore): the row and its
// user_state.updated, and nothing of the store.
func unsnoozeAsTheReleaseBefore(t *testing.T, writes addressingWrites, login, ask string) {
	t.Helper()
	writeAsTheReleaseBefore(t, writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		deleted, err := tx.Exec(ctx, `delete from user_ask_snooze where login = $1 and ask_id = $2`, login, ask)
		if err != nil {
			return model.Event{}, err
		}
		if deleted.RowsAffected() != 1 {
			return model.Event{}, fmt.Errorf("the older unsnooze deleted %d of %s's snoozes of %s, want one", deleted.RowsAffected(), login, ask)
		}
		return model.Event{
			ProjectKey: new("CENS"), Type: "user_state.updated", Actor: model.Actor{Kind: "user", ID: login},
			Payload: map[string]any{"login": login, "changed": []string{"snoozed"}},
		}, nil
	})
}

// queuedMarks is the mark_seq of each delete read_state_deletes_owed holds, oldest queued first.
func queuedMarks(t *testing.T, database *store.Store) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select mark_seq from read_state_deletes_owed order by id`)
	if err != nil {
		t.Fatalf("read the queued deletes: %v", err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the queued deletes: %v", err)
	}
	return marks
}

// newestSnooze is the newest snoozed tuple from login's node into ask: its seq, whether it
// asserts, and its event; 0, false and the sentinel where the store holds none.
func newestSnooze(t *testing.T, database *store.Store, login, ask string) (int64, bool, int64) {
	t.Helper()
	var seq, event int64
	var asserted bool
	err := database.Pool.QueryRow(context.Background(), `
		select seq, asserted, source_event from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5
		order by seq desc limit 1
	`, graphstore.KindPerson, login, graphstore.TupleSnoozed, graphstore.KindAsk, ask).Scan(&seq, &asserted, &event)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, graphstore.NoEvent
	}
	if err != nil {
		t.Fatalf("read %s's newest snooze of %s: %v", login, ask, err)
	}
	return seq, asserted, event
}

// snoozeCensus is the census of user_ask_snooze over database, and whether it names a tuple no
// row projects of login's snooze of ask.
func snoozeCensus(t *testing.T, database *store.Store, login, ask string) (KindReport, bool) {
	t.Helper()
	kind := censusKind(t, storeCensusOf(t, database), "user_ask_snooze")
	for _, difference := range kind.ReportedNodes {
		if strings.HasPrefix(difference.At, "person:"+login+" ") && strings.Contains(difference.At, "ask:"+ask) {
			return kind, true
		}
	}
	return kind, false
}

// startCatchUp runs the block-index tick's catch-up (CatchUpOwedRows) on a pool of one connection
// of its own, off the test's goroutine (startRun), and answers that connection's backend and the
// channel its error arrives on.
func startCatchUp(t *testing.T, database *store.Store) (uint32, <-chan error) {
	t.Helper()
	pid, answered := startRun(t, database, func(ctx context.Context, database *store.Store) (BackfillReport, error) {
		_, err := CatchUpOwedRows(ctx, database)
		return BackfillReport{}, err
	})
	ended := make(chan error, 1)
	go func() { ended <- (<-answered).err }()
	return pid, ended
}

// snoozeAnswer is what a snooze run off the test's goroutine answers: its event and its error.
type snoozeAnswer struct {
	event int64
	err   error
}

// startSnooze runs login's snooze of its ask again (snoozeAsThisRelease, marks as snoozeIn reads
// it) on a pool of one connection of its own, off the test's goroutine, and answers that
// connection's backend and the channel its answer arrives on.
func startSnooze(t *testing.T, snoozed snoozedAsks, login string, marks bool) (uint32, <-chan snoozeAnswer) {
	t.Helper()
	writer := storetest.SingleConnection(t, snoozed.f.writes.database)
	var pid uint32
	if err := writer.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the snooze's backend: %v", err)
	}
	answered := make(chan snoozeAnswer, 1)
	go func() {
		event, err := snoozeAsThisRelease(context.Background(), writer, snoozed.f.writes.broker, login, snoozed.asks[login], snoozed.until, marks)
		answered <- snoozeAnswer{event, err}
	}()
	return pid, answered
}

// awaitAnswer answers what arrives on answered once the lock what queued on is let go, and fails
// the test where nothing arrives within lockstep.Wait.
func awaitAnswer[T any](t *testing.T, what string, answered <-chan T) T {
	t.Helper()
	select {
	case answer := <-answered:
		return answer
	case <-time.After(lockstep.Wait):
		t.Fatalf("%s did not answer within %s of the lock it waited on going", what, lockstep.Wait)
	}
	var none T
	return none
}

// beginHolder opens a transaction on database that a test holds a lock in, rolled back when the
// test ends if the test has not ended it.
func beginHolder(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	return holder
}

// R9's queue of the marks an older build deleted the rows of is the block-index tick's debt until
// it drains. alice's snooze, which this release marked, is deleted by the release before: the
// queue holds the seq of the very tuple that delete ended, the census counts that standing mark as
// the narrowing delete_owed and reads no difference, the catch-up owes a row (InboxRowsOwed), and
// the object pass is owed whatever the events are (EventsOweObjectPass over no event). While a
// second taker of the queue holds that row, the catch-up passes it by (`skip locked`), retracts
// nothing and answers More, so the debt stands; once it lets go, the catch-up retracts the mark,
// the queue is empty, nothing is owed and the census reads neither the class nor a difference.
func TestAnOlderDeleteOwesTheTickUntilItsRetractionDrains(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snoozed := olderDeletedSnoozes(t, "alice")
	database, ask := snoozed.f.writes.database, snoozed.asks["alice"]
	seq, asserted, _ := newestSnooze(t, database, "alice", ask)
	if queued := queuedMarks(t, database); !asserted || len(queued) != 1 || queued[0] != seq {
		t.Fatalf("after the older unsnooze the queue holds %v and alice's newest snooze is %d (asserted %t), want that one seq queued", queued, seq, asserted)
	}
	requireOwed := func(when string, want int64, owes bool) {
		t.Helper()
		owed, err := InboxRowsOwed(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if owed[readStateDeletesKind] != want {
			t.Errorf("%s the catch-up owes %d %s row(s), want %d", when, owed[readStateDeletesKind], readStateDeletesKind, want)
		}
		var last int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
			t.Fatalf("read the log's newest event: %v", err)
		}
		pass, err := EventsOweObjectPass(ctx, database.Pool, last, last)
		if err != nil {
			t.Fatal(err)
		}
		if pass != owes {
			t.Errorf("%s the tick owes the object pass %t over no event, want %t", when, pass, owes)
		}
	}
	kind, differs := snoozeCensus(t, database, "alice", ask)
	if differs || kind.RowDifferences != 0 || kind.NodeDifferences != 0 || narrowed(t, kind, "delete_owed") != 1 {
		t.Errorf("after the older unsnooze the snooze census reads %d/%d differences (%v) and %d of delete_owed, want none and alice's mark in the class",
			kind.RowDifferences, kind.NodeDifferences, kind.ReportedNodes, narrowed(t, kind, "delete_owed"))
	}
	requireOwed("after the older unsnooze", 1, true)

	holder := beginHolder(t, database)
	if _, err := holder.Exec(ctx, `select 1 from read_state_deletes_owed for update`); err != nil {
		t.Fatalf("hold the queued delete as a second taker: %v", err)
	}
	caught, err := CatchUpOwedRows(ctx, database)
	if err != nil {
		t.Fatalf("catch up while a second taker holds the queued delete: %v", err)
	}
	if !caught.More {
		t.Errorf("the catch-up answers no more owed while a second taker holds the queued delete")
	}
	if now, standing, _ := newestSnooze(t, database, "alice", ask); now != seq || !standing {
		t.Errorf("the catch-up passed by the held delete and still moved alice's snooze: newest %d (asserted %t), want %d standing", now, standing, seq)
	}
	requireOwed("while a second taker holds the queued delete", 1, true)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the queued delete go: %v", err)
	}

	catchUpTheTick(t, database, "once the second taker let the queued delete go")
	requireEnded(t, database, "alice's snooze the release before deleted", graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, ask)
	if queued := queuedMarks(t, database); len(queued) != 0 {
		t.Errorf("the queue holds %v after the catch-up, want none", queued)
	}
	requireOwed("after the catch-up", 0, false)
	kind, differs = snoozeCensus(t, database, "alice", ask)
	if differs || kind.RowDifferences != 0 || kind.NodeDifferences != 0 || narrowed(t, kind, "delete_owed") != 0 {
		t.Errorf("after the catch-up the snooze census reads %d/%d differences (%v) and %d of delete_owed, want none of either",
			kind.RowDifferences, kind.NodeDifferences, kind.ReportedNodes, narrowed(t, kind, "delete_owed"))
	}
}

// A queued delete names one mark, not its key. alice's snooze is deleted by the release before,
// and a newer snooze of the same ask then stands with no row behind it, a stray no write of either
// release leaves. The census counts the queued mark as delete_owed while it is the newest, and the
// stray, a seq no queued delete holds, as a difference that refuses; the catch-up finds the newest
// tuple is no longer the queued seq, retracts nothing and takes the delete off the queue; the stray
// stands, and the census still refuses it.
func TestAnOlderDeleteExcusesNoNewerMarkOfTheSameAsk(t *testing.T) {
	t.Parallel()
	snoozed := olderDeletedSnoozes(t, "alice")
	database, ask := snoozed.f.writes.database, snoozed.asks["alice"]
	kind, differs := snoozeCensus(t, database, "alice", ask)
	if differs || narrowed(t, kind, "delete_owed") != 1 {
		t.Fatalf("after the older unsnooze the snooze census reads a difference %t and %d of delete_owed, want the queued mark in the class alone", differs, narrowed(t, kind, "delete_owed"))
	}

	stray := snoozed.f.event(t, "user_state.updated", alice, map[string]any{"login": "alice", "changed": []string{"snoozed"}})
	snoozed.f.state(t, nil, []graphstore.Tuple{tuple(graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, ask, snoozed.until, stray)})
	kind, differs = snoozeCensus(t, database, "alice", ask)
	if !differs || kind.NodeDifferences != 1 || narrowed(t, kind, "delete_owed") != 0 {
		t.Errorf("with a newer stray snooze beside the queued delete the census reads %d tuple difference(s) (alice's %t) and %d of delete_owed, want the stray as the one difference and nothing in the class",
			kind.NodeDifferences, differs, narrowed(t, kind, "delete_owed"))
	}

	catchUpTheTick(t, database, "with a newer stray snooze beside the queued delete")
	requireStands(t, database, "the stray snooze newer than the queued delete", stray,
		graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, ask)
	if queued := queuedMarks(t, database); len(queued) != 0 {
		t.Errorf("the queue holds %v after the catch-up, want none", queued)
	}
	kind, differs = snoozeCensus(t, database, "alice", ask)
	report := &StoreReport{Kinds: []KindReport{kind}}
	if !differs || kind.NodeDifferences != 1 || !report.Refused() {
		t.Errorf("after the catch-up the census reads %d tuple difference(s) (alice's %t, refused %t), want the stray refused",
			kind.NodeDifferences, differs, report.Refused())
	}
}

// A re-mark that holds the locks the catch-up takes is waited for and kept. alice's snooze is
// deleted by the release before; she snoozes the ask again under /api/v2 to the same moment, a
// write that holds her marks lock and the project's, and has written the row and the new tuple but
// not committed, when the catch-up reaches the queued delete. The catch-up queues behind her marks
// lock, and once her write commits it finds the row standing again and retracts nothing: her new
// snooze stands under its own event, the queue is empty and the census agrees.
func TestACatchUpWaitsForAReMarkThatHoldsTheMarksLockAndKeepsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snoozed := olderDeletedSnoozes(t, "alice")
	database, ask := snoozed.f.writes.database, snoozed.asks["alice"]
	holder := beginHolder(t, database)
	remarked, err := snoozeIn(ctx, holder, snoozed.f.writes.broker, "alice", ask, snoozed.until, true)
	if err != nil {
		t.Fatalf("snooze alice's ask again, held open: %v", err)
	}
	pid, ended := startCatchUp(t, database)
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, ended); early {
		t.Fatalf("the catch-up answered (%v) before it queued behind alice's open re-mark", answer)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit alice's re-mark: %v", err)
	}
	if err := awaitAnswer(t, "the catch-up", ended); err != nil {
		t.Fatalf("the catch-up after alice's re-mark: %v", err)
	}
	requireStands(t, database, "alice's snooze again, written while the catch-up waited", remarked,
		graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, ask)
	if queued := queuedMarks(t, database); len(queued) != 0 {
		t.Errorf("the queue holds %v after the catch-up, want none", queued)
	}
	kind := requireKindAgrees(t, storeCensusOf(t, database), "user_ask_snooze", 0, 1)
	if owed := narrowed(t, kind, "delete_owed"); owed != 0 {
		t.Errorf("the snooze census reads %d of delete_owed after the catch-up, want none", owed)
	}
}

// A re-mark that comes while the catch-up holds the locks waits and lands after the retraction.
// alice's snooze is deleted by the release before, and the catch-up takes her marks lock and the
// project's, retracts the queued mark and is held at its delete of the queued row (the test holds
// the queue in a mode that admits the claim's `for update` and not the delete). alice then snoozes
// the ask again under /api/v1, which takes the project's lock alone and queues behind the
// catch-up. Let go, the catch-up commits its retraction and her snooze lands after it: the
// retraction is between the deleted mark and her new one, her new one stands, the queue is empty
// and the census agrees.
func TestAReMarkWaitsForACatchUpThatHoldsTheProjectAndStandsAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snoozed := olderDeletedSnoozes(t, "alice")
	database, ask := snoozed.f.writes.database, snoozed.asks["alice"]
	deleted, _, _ := newestSnooze(t, database, "alice", ask)
	holder := beginHolder(t, database)
	if _, err := holder.Exec(ctx, `lock table read_state_deletes_owed in share mode`); err != nil {
		t.Fatalf("hold the deletes of the queue: %v", err)
	}
	catchUpPid, caughtUp := startCatchUp(t, database)
	if answer, early := storetest.WaitForQueuedBehind(t, holder, catchUpPid, caughtUp); early {
		t.Fatalf("the catch-up answered (%v) before it reached the delete of the queued row", answer)
	}
	snoozePid, resnoozed := startSnooze(t, snoozed, "alice", false)
	if answer, early := storetest.WaitForQueuedBehind(t, holder, snoozePid, resnoozed); early {
		t.Fatalf("alice's snooze again answered (%v) while the catch-up held the project", answer)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the catch-up go: %v", err)
	}
	if err := awaitAnswer(t, "the catch-up", caughtUp); err != nil {
		t.Fatalf("the catch-up: %v", err)
	}
	again := awaitAnswer(t, "alice's snooze again", resnoozed)
	if again.err != nil {
		t.Fatalf("alice's snooze again: %v", again.err)
	}
	newest, _, _ := newestSnooze(t, database, "alice", ask)
	requireStands(t, database, "alice's snooze again, written after the catch-up", again.event,
		graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, ask)
	var retractions int64
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples
		where from_kind = $1 and from_id = 'alice' and kind = $2 and to_kind = $3 and to_id = $4
		  and not asserted and source_event = $5 and seq > $6 and seq < $7
	`, graphstore.KindPerson, graphstore.TupleSnoozed, graphstore.KindAsk, ask, graphstore.NoEvent, deleted, newest).Scan(&retractions); err != nil {
		t.Fatalf("read the catch-up's retraction: %v", err)
	}
	if retractions != 1 {
		t.Errorf("the log holds %d retraction(s) of alice's snooze between the deleted mark %d and her new one %d, want the catch-up's one", retractions, deleted, newest)
	}
	if queued := queuedMarks(t, database); len(queued) != 0 {
		t.Errorf("the queue holds %v after the catch-up, want none", queued)
	}
	requireKindAgrees(t, storeCensusOf(t, database), "user_ask_snooze", 0, 1)
}

// The catch-up holds one queued delete's locks at a time, so it takes turns with a live write of
// another person's marks in the same project. The release before deletes alice's snooze and then
// bob's, both of asks in project CENS. With the project's lock held, the catch-up takes alice's
// queued delete and her marks lock and queues at the project; bob then snoozes his ask again under
// /api/v2, which takes his marks lock and queues at the project behind it. Let go, both land: the
// catch-up commits alice's retraction and lets the project go before it takes bob's marks lock, so
// bob's write takes the project, and the catch-up then finds bob's row standing again and retracts
// nothing of his. A catch-up that held the project across both deletes would wait for bob's marks
// lock while bob waited for the project, and Postgres would fail one of the two.
func TestTheCatchUpOfOnePersonsDeleteTakesTurnsWithAnotherPersonsMarkInItsProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snoozed := olderDeletedSnoozes(t, "alice", "bob")
	database := snoozed.f.writes.database
	holder := beginHolder(t, database)
	if err := store.LockOwner(ctx, holder, store.ProjectOwner("CENS")); err != nil {
		t.Fatalf("hold project CENS: %v", err)
	}
	catchUpPid, caughtUp := startCatchUp(t, database)
	if answer, early := storetest.WaitForQueuedBehind(t, holder, catchUpPid, caughtUp); early {
		t.Fatalf("the catch-up answered (%v) before it queued at project CENS", answer)
	}
	bobPid, bobSnoozed := startSnooze(t, snoozed, "bob", true)
	if answer, early := storetest.WaitForQueuedBehind(t, holder, bobPid, bobSnoozed); early {
		t.Fatalf("bob's snooze again answered (%v) before it queued at project CENS", answer)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let project CENS go: %v", err)
	}
	if err := awaitAnswer(t, "the catch-up", caughtUp); err != nil {
		t.Fatalf("the catch-up beside bob's snooze: %v", err)
	}
	again := awaitAnswer(t, "bob's snooze again", bobSnoozed)
	if again.err != nil {
		t.Fatalf("bob's snooze again beside the catch-up: %v", again.err)
	}
	requireEnded(t, database, "alice's snooze the release before deleted", graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, snoozed.asks["alice"])
	requireStands(t, database, "bob's snooze again", again.event, graphstore.KindPerson, "bob", graphstore.TupleSnoozed, graphstore.KindAsk, snoozed.asks["bob"])
	if queued := queuedMarks(t, database); len(queued) != 0 {
		t.Errorf("the queue holds %v after the catch-up, want none", queued)
	}
	kind := requireKindAgrees(t, storeCensusOf(t, database), "user_ask_snooze", 0, 1)
	if owed := narrowed(t, kind, "delete_owed"); owed != 0 {
		t.Errorf("the snooze census reads %d of delete_owed after the catch-up, want none", owed)
	}
}

// A delete needs no marker on its row. The release before moves alice's snooze, which this release
// marked, to another moment - an update the trigger of migration 20261116170000 takes the marker
// off - and then deletes it. The queue holds the seq of the mark this release stated, which the
// row stopped saying at the update and the delete ended; the catch-up retracts it, and the census
// reads no difference.
func TestAnOlderDeleteAfterAnOlderUpdateClearedTheMarkerIsCaughtUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snoozed := snoozedByThisRelease(t, "alice")
	database, ask := snoozed.f.writes.database, snoozed.asks["alice"]
	marked, _, _ := newestSnooze(t, database, "alice", ask)
	writeAsTheReleaseBefore(t, snoozed.f.writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if _, err := tx.Exec(ctx, `update user_ask_snooze set snoozed_until = $3 where login = $1 and ask_id = $2`,
			"alice", ask, snoozed.until.Add(time.Hour)); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			ProjectKey: new("CENS"), Type: "user_state.updated", Actor: alice,
			Payload: map[string]any{"login": "alice", "changed": []string{"snoozed"}},
		}, nil
	})
	var stored *time.Time
	if err := database.Pool.QueryRow(ctx, `select tuples_stored_at from user_ask_snooze where login = 'alice' and ask_id = $1`, ask).Scan(&stored); err != nil {
		t.Fatalf("read alice's snooze after the older update: %v", err)
	}
	if stored != nil {
		t.Fatalf("alice's snooze keeps its marker %v after the older update, so the delete below proves nothing of an unmarked row", stored)
	}
	unsnoozeAsTheReleaseBefore(t, snoozed.f.writes, "alice", ask)
	if queued := queuedMarks(t, database); len(queued) != 1 || queued[0] != marked {
		t.Fatalf("after the older update and delete the queue holds %v, want the mark this release stated, %d", queued, marked)
	}
	catchUpTheTick(t, database, "after the older update and delete")
	requireEnded(t, database, "alice's snooze the release before moved and deleted", graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, ask)
	if queued := queuedMarks(t, database); len(queued) != 0 {
		t.Errorf("the queue holds %v after the catch-up, want none", queued)
	}
	kind, differs := snoozeCensus(t, database, "alice", ask)
	if differs || kind.RowDifferences != 0 || kind.NodeDifferences != 0 || kind.Unmarked != 0 {
		t.Errorf("after the catch-up the snooze census reads %d/%d differences (%v) and %d unmarked row(s), want none",
			kind.RowDifferences, kind.NodeDifferences, kind.ReportedNodes, kind.Unmarked)
	}
}

// stepRoot is the step of an Agent thread's root message, which a dismissal, a restore and a
// session's reply take before the thread's marks, after the person's marks lock.
const stepRoot = "the Agent thread's root message"

// markLockStatement is how store.LockPersonMarks' exclusive lock starts, as RequireStoppedAt reads
// a statement.
const markLockStatement = "select pg_advisory_xact_lock($1, hashtext($2::text))"

// The catch-up of a delete the release before made of a marked row takes the lock order the
// writers of the row take (retractDeletedMark): the queued row, then the person's marks lock, which
// every writer that takes it takes first and which the holds name as an owner's lock of kind
// "mark", then the lock of the row's class - a snoozed ask's project, an Agent thread's root - and
// only then reads the row and the store and appends. Each subtest has the release before delete
// one of alice's marks, holds each lock while the catch-up runs (lockstep.Follow), and holds bob's
// marks lock, and the project where the class takes none, for the whole run, which the catch-up
// must not queue behind.
func TestTheCatchUpOfAnOlderDeleteTakesTheMarkWritersLockOrder(t *testing.T) {
	t.Parallel()
	marksHold := func(t *testing.T, database *store.Store, login string, taken bool, unlocked ...string) *lockstep.Hold {
		t.Helper()
		hold := &lockstep.Hold{Name: login + "'s marks lock", Step: lockstep.StepOwner, Taken: taken, Kind: "mark", ID: login,
			Statement: markLockStatement, Unlocked: unlocked}
		lockstep.Begin(t, database, hold)
		if err := store.LockPersonMarks(context.Background(), hold.Tx, login, store.MarksAlone); err != nil {
			t.Fatalf("hold %s: %v", hold.Name, err)
		}
		return hold
	}
	projectHold := func(t *testing.T, database *store.Store, taken bool, unlocked ...string) *lockstep.Hold {
		t.Helper()
		return lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "project CENS's owner lock", Step: lockstep.StepOwner, Taken: taken,
			Kind: "project", ID: "CENS", Statement: lockstep.OwnerLockStatement, Unlocked: unlocked}, store.ProjectOwner("CENS"))
	}
	follow := func(t *testing.T, database *store.Store, run string, holds []*lockstep.Hold) {
		t.Helper()
		pid, ended := startCatchUp(t, database)
		lockstep.Follow(t, database, run, pid, ended, holds)
		if queued := queuedMarks(t, database); len(queued) != 0 {
			t.Errorf("%s left %v queued, want none", run, queued)
		}
	}

	t.Run("a snooze: alice's marks lock, then the ask's project", func(t *testing.T) {
		t.Parallel()
		snoozed := olderDeletedSnoozes(t, "alice")
		database := snoozed.f.writes.database
		later := []string{"user_ask_snooze", "graph_tuples", "graph_nodes"}
		follow(t, database, "the catch-up of alice's deleted snooze", []*lockstep.Hold{
			marksHold(t, database, "alice", true, append([]string{"asks"}, later...)...),
			marksHold(t, database, "bob", false),
			projectHold(t, database, true, later...),
		})
		requireEnded(t, database, "alice's deleted snooze", graphstore.KindPerson, "alice", graphstore.TupleSnoozed, graphstore.KindAsk, snoozed.asks["alice"])
	})

	// marked writes, as this release writes them, alice's mark of kind into a message of an Agent
	// thread and its marked row, and has the release before delete the row with remove, which names
	// the message as $1.
	marked := func(t *testing.T, f *inboxCensus, kind, message, insert, remove string) {
		t.Helper()
		var at time.Time
		if err := f.writes.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&at); err != nil {
			t.Fatalf("read the mark's moment: %v", err)
		}
		event := f.writes.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
			_, err := tx.Exec(ctx, insert, message, at)
			return model.Event{Type: "user_agent_state.updated", Actor: alice,
				Payload: model.UserAgentStateEventPayload{Login: "alice", SessionID: "s1"}}, err
		})
		f.state(t, nil, []graphstore.Tuple{tuple(graphstore.KindPerson, "alice", kind, graphstore.KindMessage, message, at, event.ID)})
		writeAsTheReleaseBefore(t, f.writes, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
			deleted, err := tx.Exec(ctx, remove, message)
			if err != nil {
				return model.Event{}, err
			}
			if deleted.RowsAffected() != 1 {
				return model.Event{}, fmt.Errorf("the older delete removed %d rows of alice's %s, want one", deleted.RowsAffected(), kind)
			}
			return model.Event{Type: "user_agent_state.updated", Actor: alice,
				Payload: model.UserAgentStateEventPayload{Login: "alice", SessionID: "s1"}}, nil
		})
	}
	agentThread := func(t *testing.T, f *inboxCensus) (root, reply olderWrite) {
		t.Helper()
		root = writeAsAnOlderBuild(t, f.writes, "message.created", alice, `
			insert into messages (author, body, target) values ($1, 'Can you look?', 'session:s1')
			returning id::text, created_at`, actorJSON(t, alice))
		reply = writeAsAnOlderBuild(t, f.writes, "message.answered", model.Actor{Kind: "session", ID: "s1"}, `
			insert into messages (author, body, in_reply_to, target)
			values ('{"kind":"session","id":"s1"}', 'Looking.', $1::uuid, 'session:s1')
			returning id::text, created_at`, root.id)
		backfillInboxOnce(t, f.writes.database)
		return root, reply
	}

	t.Run("an Agent dismissal: alice's marks lock, then the thread's root", func(t *testing.T) {
		t.Parallel()
		f := newInboxCensus(t)
		database := f.writes.database
		root, _ := agentThread(t, f)
		marked(t, f, graphstore.TupleDismissed, root.id, `
			insert into user_agent_thread_dismissed (login, message_id, dismissed_at, tuples_stored_at) values ('alice', $1::uuid, $2, $2)`, `
			delete from user_agent_thread_dismissed where login = 'alice' and message_id = $1::uuid`)
		later := []string{"user_agent_thread_dismissed", "graph_tuples", "graph_nodes"}
		rootHold := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the Agent thread's root", Step: stepRoot, Taken: true,
			Kind: graphstore.KindMessage, ID: root.id, Statement: "select 1 from messages where id = $1::uuid for no key update", Unlocked: later},
			`select 1 from messages where id = $1::uuid for no key update`, root.id)
		follow(t, database, "the catch-up of alice's deleted Agent dismissal", []*lockstep.Hold{
			marksHold(t, database, "alice", true, later...),
			marksHold(t, database, "bob", false),
			projectHold(t, database, false),
			rootHold,
		})
		requireEnded(t, database, "alice's deleted Agent dismissal", graphstore.KindPerson, "alice", graphstore.TupleDismissed, graphstore.KindMessage, root.id)
	})

	t.Run("a reply read: alice's marks lock alone", func(t *testing.T) {
		t.Parallel()
		f := newInboxCensus(t)
		database := f.writes.database
		_, reply := agentThread(t, f)
		marked(t, f, graphstore.TupleReplyRead, reply.id, `
			insert into user_agent_reply_read (login, session_id, reply_id, tuples_stored_at) values ('alice', 's1', $1::uuid, $2)`, `
			delete from user_agent_reply_read where login = 'alice' and reply_id = $1::uuid`)
		follow(t, database, "the catch-up of alice's deleted reply read", []*lockstep.Hold{
			marksHold(t, database, "alice", true, "user_agent_reply_read", "graph_tuples", "graph_nodes"),
			marksHold(t, database, "bob", false),
			projectHold(t, database, false),
		})
		requireEnded(t, database, "alice's deleted reply read", graphstore.KindPerson, "alice", graphstore.TupleReplyRead, graphstore.KindMessage, reply.id)
	})
}
