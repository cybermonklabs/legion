package store_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireRoleCommentSends(t *testing.T, ctx context.Context, tx pgx.Tx, event int64, role string, proposed, want []contracts.DispatchCommentSend) {
	t.Helper()
	got, err := store.LoadOrStoreRoleCommentSends(ctx, tx, event, role, proposed)
	if err != nil {
		t.Fatalf("load or store the sends of event %d's copy to %s: %v", event, role, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the sends of event %d's copy to %s = %+v, want %+v", event, role, got, want)
	}
}

func commitRoleCommentSends(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the send list's transaction: %v", err)
	}
}

func TestLoadOrStoreRoleCommentSendsKeepsTheFirstCommittedList(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := deliverySendRecordsDatabase(t, ctx)
	another := storetest.SecondProcess(t, database)
	first := []contracts.DispatchCommentSend{
		{Attempt: 2, Mode: "steer", CommentID: enterPostAttemptTestB, Target: "role:reviewer", EventKey: "dispatch-41",
			Retry: true, RetryKey: "dispatch-retry:v1:first", RetryNumber: new(3)},
		{Attempt: 1, Mode: "aside", CommentID: enterPostAttemptTestA, Target: "session:reviewer-1"},
	}
	later := []contracts.DispatchCommentSend{{Attempt: 3, Mode: "btw", CommentID: enterPostAttemptTestC, Target: "role:reviewer"}}
	for _, call := range []struct {
		process  *store.Store
		proposed []contracts.DispatchCommentSend
	}{
		{database, first},
		{another, later},
		{another, nil},
		{database, later},
	} {
		tx := enterPostAttemptBegin(t, ctx, call.process)
		requireRoleCommentSends(t, ctx, tx, 41, "reviewer", call.proposed, first)
		commitRoleCommentSends(t, ctx, tx)
	}
}

func TestLoadOrStoreRoleCommentSendsKeepsEachEventAndRoleApart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := enterPostAttemptBegin(t, ctx, deliverySendRecordsDatabase(t, ctx))
	enterPostAttemptExec(t, ctx, tx, `set local search_path = ''`)
	copies := []struct {
		event int64
		role  string
		sends []contracts.DispatchCommentSend
	}{
		{41, "reviewer", []contracts.DispatchCommentSend{{Attempt: 1, Mode: "steer", CommentID: enterPostAttemptTestA, Target: "role:reviewer"}}},
		{41, "tester", []contracts.DispatchCommentSend{{Attempt: 2, Mode: "aside", CommentID: enterPostAttemptTestA, Target: "role:tester"}}},
		{42, "reviewer", []contracts.DispatchCommentSend{{Attempt: 3, Mode: "btw", CommentID: enterPostAttemptTestB, Target: "role:reviewer"}}},
	}
	for _, c := range copies {
		requireRoleCommentSends(t, ctx, tx, c.event, c.role, c.sends, c.sends)
	}
	for _, c := range copies {
		requireRoleCommentSends(t, ctx, tx, c.event, c.role, nil, c.sends)
	}
}

func TestLoadOrStoreRoleCommentSendsKeepsAnEmptyList(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := enterPostAttemptBegin(t, ctx, deliverySendRecordsDatabase(t, ctx))
	empty := []contracts.DispatchCommentSend{}
	later := []contracts.DispatchCommentSend{{Attempt: 1, Mode: "steer", CommentID: enterPostAttemptTestA, Target: "role:reviewer"}}
	for _, row := range []struct {
		name     string
		event    int64
		proposed []contracts.DispatchCommentSend
	}{
		{"nil", 41, nil},
		{"empty", 42, empty},
	} {
		requireRoleCommentSends(t, ctx, tx, row.event, "reviewer", row.proposed, empty)
		var stored string
		if err := tx.QueryRow(ctx, `select comment_sends::text from public.outbox_role_comment_sends
			where event_id = $1 and role = 'reviewer'`, row.event).Scan(&stored); err != nil {
			t.Fatalf("read the stored %s list: %v", row.name, err)
		}
		if stored != "[]" {
			t.Fatalf("the stored %s list = %s, want []", row.name, stored)
		}
		requireRoleCommentSends(t, ctx, tx, row.event, "reviewer", later, empty)
	}
}

func TestLoadOrStoreRoleCommentSendsWaitsForAnUncommittedList(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := deliverySendRecordsDatabase(t, ctx)
	earlier := []contracts.DispatchCommentSend{{Attempt: 1, Mode: "steer", CommentID: enterPostAttemptTestA, Target: "role:reviewer"}}
	waiting := []contracts.DispatchCommentSend{{Attempt: 2, Mode: "aside", CommentID: enterPostAttemptTestB, Target: "role:reviewer"}}
	for _, row := range []struct {
		name  string
		event int64
		end   func(pgx.Tx) error
		want  []contracts.DispatchCommentSend
	}{
		{"committed", 41, func(tx pgx.Tx) error { return tx.Commit(ctx) }, earlier},
		{"rolled_back", 42, func(tx pgx.Tx) error { return tx.Rollback(ctx) }, waiting},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder := enterPostAttemptBegin(t, ctx, database)
			requireRoleCommentSends(t, ctx, holder, row.event, "reviewer", earlier, earlier)
			waiter := enterPostAttemptBegin(t, ctx, database)
			var got []contracts.DispatchCommentSend
			answered := enterPostAttemptAsync(t, ctx, func(ctx context.Context) enterPostAttemptAnswer {
				var err error
				got, err = store.LoadOrStoreRoleCommentSends(ctx, waiter, row.event, "reviewer", waiting)
				return enterPostAttemptAnswer{Err: err}
			})
			if answer, early := storetest.WaitForQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered); early {
				t.Fatalf("the second list answered %v before the first list's transaction ended", answer.Err)
			}
			if err := row.end(holder); err != nil {
				t.Fatalf("end the first list's transaction: %v", err)
			}
			if answer := testwait.Receive(t, "the second list to answer once the first transaction ended", answered); answer.Err != nil {
				t.Fatalf("load or store the second list: %v", answer.Err)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("the waiting call answered %+v, want %+v", got, row.want)
			}
			commitRoleCommentSends(t, ctx, waiter)
			reader := enterPostAttemptBegin(t, ctx, database)
			requireRoleCommentSends(t, ctx, reader, row.event, "reviewer", nil, row.want)
		})
	}
}

func TestLoadOrStoreRoleCommentSendsReturnsDatabaseErrors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := enterPostAttemptBegin(t, ctx, enterPostAttemptDatabase(t))
	got, err := store.LoadOrStoreRoleCommentSends(ctx, tx, 41, "reviewer",
		[]contracts.DispatchCommentSend{{Attempt: 1, Mode: "steer", CommentID: enterPostAttemptTestA, Target: "role:reviewer"}})
	enterPostAttemptRequirePgError(t, err, "42P01")
	if got != nil {
		t.Fatalf("the failed call answered %+v, want no list to send", got)
	}
}
