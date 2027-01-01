//go:build testhooks

package store

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock"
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

var tableReadByStamp = regexp.MustCompile(`(?:from|join) public\.(\w+)`)

// readForNoKeys are the tables of which a stamp reads what their rows say and none of their keys: a commit's place on a
// branch, a repository's default branch, the pull requests whose head a commit is, a run's commit and the issue of a plan's task.
var readForNoKeys = []string{"branch_commits", "ci_workflow_runs", "delivery_runs", "merge_window_repositories", "pull_request_former_heads", "pull_request_heads", "workflow_tuples"}

// TestAStepPutAsideHoldsEachTableWhoseStampReadsIt: such a stamp gives a row no keys while the table that it reads has none.
func TestAStepPutAsideHoldsEachTableWhoseStampReadsIt(t *testing.T) {
	t.Parallel()
	asked := map[[2]string]bool{}
	for _, fill := range rowSecurityKeyFills() {
		if !fill.walksItsTable() || len(RowSecurityClasses[fill.table].CustomKeyColumns) != 0 {
			continue
		}
		stamp, err := RowSecurityClasses.stampSQL(fill.table)
		if err != nil {
			t.Fatalf("the stamp of %s: %v", fill.table, err)
		}
		sources := map[string]bool{}
		keyed := RowSecurityClasses.takesKeysFrom(fill.table)
		for _, found := range tableReadByStamp.FindAllStringSubmatch(stamp, -1) {
			source := found[1]
			if slices.Contains(readForNoKeys, source) && !slices.Contains(keyed, source) {
				continue
			}
			if source != fill.table && RowSecurityClasses[source].installed() {
				sources[source] = true
			}
		}
		for _, source := range slices.Sorted(maps.Keys(sources)) {
			asked[[2]string{fill.table, source}] = true
			held := map[string]bool{source: true}
			if RowSecurityClasses.holdDependents(held); !held[fill.table] {
				t.Errorf("%s is filled although the step of %s, which its stamp reads, was put aside", fill.table, source)
			}
		}
	}
	for _, twin := range [][2]string{{"comments", "messages"}, {"comment_deliveries", "message_deliveries"}} {
		if !asked[twin] {
			t.Errorf("the stamp of %s was not found to read %s, so the test does not see what it reads", twin[0], twin[1])
		}
	}
}

func stepsOfTheReleaseBefore() []string {
	return slices.DeleteFunc(keyFillSteps(), func(step string) bool { return strings.HasPrefix(step, "direct_posts") })
}

// setKeyFillSteps stores how far the steps of a key fill have come, beside the row that a server gives each step at its
// start. Of those that have begun, the walk goes on at block next.
func setKeyFillSteps(t *testing.T, database *Store, begun []string, next int, ended []string) {
	t.Helper()
	changeRow(t, database, `insert into key_fills (table_name) select unnest($1::text[]) on conflict (table_name) do nothing`, stepsOfTheReleaseBefore())
	changeRow(t, database, `insert into key_fills (table_name, started_at, next_block) select unnest($1::text[]), now(), $2::int
		on conflict (table_name) do update set started_at = now(), next_block = excluded.next_block, done_at = null`, begun, next)
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select unnest($1::text[]), now(), now()
		on conflict (table_name) do update set started_at = now(), done_at = now()`, ended)
}

func TestNoUpgradeBeforeTheCommentsLeavesAPostMoreOpenThanItsMessage(t *testing.T) {
	t.Parallel()
	requireNoPostMoreOpenThanItsMessage(t, nil, nil)
}

func TestNoUpgradeAmidTheCommentsLeavesAPostMoreOpenThanItsMessage(t *testing.T) {
	t.Parallel()
	requireNoPostMoreOpenThanItsMessage(t, stepsOfThePosts(), nil)
}

func TestNoUpgradeAfterTheCommentsLeavesAPostMoreOpenThanItsMessage(t *testing.T) {
	t.Parallel()
	requireNoPostMoreOpenThanItsMessage(t, nil, stepsOfThePosts())
}

func stepsOfThePosts() []string { return append(withErrorSteps("comment_deliveries"), "comments") }

// requireNoPostMoreOpenThanItsMessage: the release before walks over the comments ahead of the messages, so the release of
// the direct posts can arrive after the one walk and before the other. Its file runs here with the steps of the comments
// that have begun and ended, on each state of the messages, and the messages become comments after that. Each has a failed
// attempt whose author nobody knows: its text is for readers of every project alone.
//
// A server of the release before is still there when the file has run. Past the comments it would end the steps for their
// deliveries first, so the file has to pause the fill wherever it begins a step again.
func requireNoPostMoreOpenThanItsMessage(t *testing.T, begun, ended []string) {
	t.Helper()
	attempts := withErrorSteps("message_deliveries")
	for _, messages := range []struct {
		name         string
		begun, ended []string
	}{
		{name: "not begun"},
		{name: "before the message", begun: append([]string{"messages"}, attempts...)},
		{name: "ended but for the attempts", begun: attempts, ended: []string{"messages"}},
		{name: "ended", ended: append([]string{"messages"}, attempts...)},
	} {
		for _, stored := range []bool{false, true} {
			t.Run("messages "+messages.name+"/stored "+strconv.FormatBool(stored), func(t *testing.T) {
				t.Parallel()
				database, request := openDirectPostStore(t)
				changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('DIROTHER', 'direct other', 'alice', 'private', 'alice')`)
				id := agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.storeAs(t, database.Pool, nil, "messages")
				failAttempt(t, database, id, "")
				if slices.Contains(messages.ended, "message_deliveries") {
					changeRow(t, database, `update message_deliveries set copied_project_keys = copied_project_keys || '{*}'`)
				}
				if !slices.Contains(messages.ended, "messages") {
					for _, table := range []string{"messages", "message_deliveries"} {
						storeWithoutKeys(t, database, `update `+table+` set project_key = null, owner = null, parties = null, target_project_keys = null`)
					}
				}
				if stored {
					for _, statement := range copyAllMessagesForTest {
						storeWithoutKeys(t, database, statement)
					}
				}
				changeRow(t, database, `delete from key_fills`)
				setKeyFillSteps(t, database, begun, 1, ended)
				setKeyFillSteps(t, database, messages.begun, 0, messages.ended)

				changeRow(t, database, directPostMigration(t, "direct_posts_fill"))
				again := len(begun)+len(ended) != 0 && (stored || len(messages.ended) != len(attempts)+1)
				contentWant(t, database, `select paused::text from key_fill_control`, strconv.FormatBool(again))
				if again {
					if err := database.FillKeysInBackground(t.Context(), discardLog, clock.Real(), func(float64, int64, time.Duration, int64) time.Duration { return 0 }); !errors.Is(err, ErrKeyFillPaused) {
						t.Errorf("a server that goes on with the fill after the file gets %v, want the pause", err)
					}
					changeRow(t, database, unpauseKeyFill)
				}
				for _, statement := range copyAllMessagesForTest {
					changeRow(t, database, statement)
				}
				if done, err := CopyMovedPostWriters(t.Context(), database.Pool); err != nil || !done.Whole {
					t.Fatalf("the pass did %+v (%v), want nothing left", done, err)
				}
				ctx, stop := context.WithTimeout(testwait.Context(t), time.Minute)
				defer stop()
				if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
					t.Errorf("the fill does not end by itself: %v", err)
				}
				if left, err := keyFillsLeft(t.Context(), database.Pool); err != nil || len(left) != 0 {
					t.Errorf("the fill lacks %q (%v), want nothing", left, err)
				}

				for _, reader := range []struct {
					name          string
					viewer        Viewer
					post, attempt bool
				}{
					{"an outsider", Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, false, false},
					{"a member of the private project", Viewer{Person: "dave", Open: true, Sees: everyDirectProject}, true, false},
					{"a reader of every project", readerOfEveryProject(t, database), true, true},
				} {
					for _, row := range []struct {
						table, column string
						reads         bool
					}{
						{"messages", "id", reader.post}, {"comments", "id", reader.post},
						{"message_deliveries", "message_id", reader.attempt}, {"comment_deliveries", "comment_id", reader.attempt},
					} {
						if reads := readsRow(t, request, reader.viewer, row.table, row.column+" = $1::uuid", id); reads != row.reads {
							t.Errorf("%s reads the row of %s %t, want %t", reader.name, row.table, reads, row.reads)
						}
					}
				}
			})
		}
	}
}
