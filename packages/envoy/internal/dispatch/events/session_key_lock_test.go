package events

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAFileEventAndItsSessionsPlacementDoNotDeadlock: a transaction appending an event of a
// conversation file of ses_d takes the file's owner lock and row as Append does (lockEventOwner),
// and while it is open ses_d is placed in PP on a second connection; the transaction then appends
// the event and commits. The placement waits for the transaction, which holds the session's key
// lock shared from before the file's row, and then re-keys the file and the event: neither side
// fails, and the event and the file hold PP. It takes the row apart from the event's insert, so the
// placement starts between them: an Append taken whole holds the session lock from its event's key
// trigger (dispatch_lock_event_session) before any placement could start, so a test of a whole
// Append cannot fail without lockEventOwner's own step.
//
// Control: lockEventOwner without its dispatch_share_session_key step makes the placement take the
// session's lock exclusive and wait on the file's row, while the append's key trigger waits on the
// lock: one side fails with a deadlock (40P01).
func TestAFileEventAndItsSessionsPlacementDoNotDeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	var fileID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('ses_d', 'shot', 'shot.png', 'image', '{"kind":"session","id":"ses_d"}')
		returning id::text
	`).Scan(&fileID); err != nil {
		t.Fatalf("create ses_d's conversation file: %v", err)
	}
	broker := NewBroker()
	event := model.Event{
		ArtifactID: new(fileID), Type: "artifact.version", Actor: model.Actor{Kind: "session", ID: "ses_d"}, Payload: map[string]any{},
	}

	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the append: %v", err)
	}
	defer open.Rollback(context.Background())
	var openPID int
	if err := open.QueryRow(ctx, `select pg_backend_pid()`).Scan(&openPID); err != nil {
		t.Fatalf("read the append's backend: %v", err)
	}
	locked := event
	if err := store.RunWrite(ctx, open, func(batch *store.WriteBatch) error {
		lockEventOwner(batch, &locked)
		return nil
	}); err != nil {
		t.Fatalf("lock the file as the append does: %v", err)
	}

	placed := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(ctx, `insert into agent_sessions (id, project_key) values ('ses_d', 'PP')`)
		placed <- err
	}()
	var placement error
	ended := testwait.Until(t, "the placement waits on the append, or has ended", func() (bool, bool) {
		select {
		case placement = <-placed:
			return true, true
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, openPID).Scan(&waiting); err != nil {
			t.Fatalf("read the backends the append blocks: %v", err)
		}
		return false, waiting > 0
	})
	if _, err := broker.Append(ctx, open, event); err != nil {
		t.Fatalf("append the file's event while ses_d is placed: %v", err)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the append: %v", err)
	}
	if !ended {
		placement = <-placed
	}
	if placement != nil {
		t.Fatalf("place ses_d in PP while the append is open: %v", placement)
	}

	var eventKey, fileKey *string
	if err := database.Pool.QueryRow(ctx, `
		select (select subject_project from events where artifact_id = $1::uuid), (select subject_project from artifacts where id = $1::uuid)
	`, fileID).Scan(&eventKey, &fileKey); err != nil {
		t.Fatalf("read the event's and the file's keys: %v", err)
	}
	if eventKey == nil || *eventKey != "PP" || fileKey == nil || *fileKey != "PP" {
		t.Errorf("after the placement, the file's event holds project %v and the file %v, want PP for both", eventKey, fileKey)
	}
}
