package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestNoPostIsFilledWhileItsMessageWaits: the message cannot be written in any try of its step, as behind a lock. The stamp
// gives a post no keys before its message has some, so a walk over the comments would write the post again in each pass and
// never end. The test stops such a walk at the tenth row.
func TestNoPostIsFilledWhileItsMessageWaits(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := openDirectPostStore(t)
	fillClock(t, database)
	id := agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.storeAs(t, database.Pool, nil, "messages")
	storeWithoutKeys(t, database, `update messages set project_key = null, owner = null, parties = null, target_project_keys = null`)
	changeRow(t, database, copyAllMessagesForTest[0])
	changeRow(t, database, `delete from key_fills`)
	changeRow(t, database, `insert into key_fills (table_name) values ('comments'), ('direct_posts')`)
	if _, err := CopyMovedPostWriters(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	fill := func() error {
		bounded, stop := context.WithCancel(ctx)
		defer stop()
		fills := rowSecurityKeyFills()
		for index := range fills {
			fills[index].around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
				done, err := batch()
				if readKeyFill(t, database, "comments").filled >= 10 {
					stop()
				}
				return done, err
			}
		}
		return database.fillKeys(bounded, discardLog, RowSecurityClasses, fills)
	}

	changeRow(t, database, `create function refuse_row() returns trigger language plpgsql as $$
		begin
			raise exception 'canceling statement due to lock timeout' using errcode = 'lock_not_available';
		end $$;
		create trigger refuse_row after update on messages for each row execute function refuse_row()`)
	if err := fill(); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("beside a message that cannot be written the fill ends with %v, want the lock", err)
	}
	if record := readKeyFill(t, database, "comments"); record != (keyFillRecord{}) {
		t.Errorf("beside a message that cannot be written the step comments is %+v, want it not begun", record)
	}

	changeRow(t, database, `drop trigger refuse_row on messages`)
	if err := fill(); err != nil {
		t.Errorf("the fill after the lock is gone: %v", err)
	}
	if record := readKeyFill(t, database, "comments"); !record.done || record.filled != 1 {
		t.Errorf("after the lock is gone the step comments is %+v, want it done with the one post", record)
	}
	if got, want := keysHeldIn(t, database, "comments", "id = $1::uuid", id), keysHeldIn(t, database, "messages", "id = $1::uuid", id); got != want || !strings.Contains(got, directPrivate) {
		t.Errorf("after the fill the post holds %s, want its message's keys %s with the agent's project", got, want)
	}
}

func stepsOfTheReleaseBefore() []string {
	return slices.DeleteFunc(keyFillSteps(), func(step string) bool { return strings.HasPrefix(step, "direct_posts") })
}
