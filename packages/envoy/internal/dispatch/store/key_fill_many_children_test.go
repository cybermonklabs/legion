package store

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const manySource = "9d000000-0000-4000-8000-000000000001"

type manyChildren struct {
	name, table   string
	children      int
	source, child string
	tables        []string
}

var manyChildrenCases = []manyChildren{
	{"replies on an issue", "messages", 1000,
		`insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'words')`,
		`insert into messages (issue_key, author, body, in_reply_to) select 'KEYCASE-1', '{"kind":"user","id":"dave"}', 'reply', $1::uuid`,
		[]string{"messages"}},
	{"replies that quote", "messages", 1000,
		`insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'words')`,
		`insert into messages (issue_key, author, body, in_reply_to, replies_to_quote) select 'KEYCASE-1', '{"kind":"user","id":"dave"}', 'reply', $1::uuid, 'words'`,
		[]string{"messages"}},
	{"replies in a direct thread", "messages", 1000,
		`insert into messages (id, target, author, body) values ($1, 'person:dave', '{"kind":"user","id":"carol"}', 'words')`,
		`insert into messages (target, author, body, in_reply_to) select 'person:carol', '{"kind":"user","id":"erin"}', 'reply', $1::uuid`,
		[]string{"messages"}},
	{"replies to a comment", "comments", 1500,
		`insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'words')`,
		`insert into comments (issue_key, author, body, reply_to) select 'KEYCASE-1', '{"kind":"user","id":"dave"}', 'reply', $1::uuid`,
		[]string{"comments"}},
	{"comments under a question", "asks", 1000,
		`insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'words')`,
		`insert into comments (issue_key, author, body, ask_id) select 'KEYCASE-1', '{"kind":"user","id":"dave"}', 'reply', $1::uuid`,
		[]string{"asks", "comments"}},
	{"messages of a broadcast", "broadcasts", 200,
		`insert into broadcasts (id, author, body, delivery) values ($1, '{"kind":"user","id":"carol"}', 'words', 'queue')`,
		`insert into messages (target, author, body, broadcast_id) select 'session:reader-' || n, '{"kind":"user","id":"carol"}', 'words', $1::uuid`,
		[]string{"messages", "broadcasts"}},
	{"posts of a Going request", "going_requests", 200,
		`insert into going_requests (id, author, project, words, ends_at) values ($1, '{"kind":"user","id":"carol"}', 'SEEDA', 'words', now())`,
		`with post as (insert into comments (issue_key, author, body) select 'KEYCASE-1', '{"kind":"user","id":"dave"}', 'words' from generate_series(1, 200) returning id)
			insert into going_request_posts (request_id, comment_id) select $1::uuid, id from post`,
		[]string{"comments", "going_requests", "going_request_posts"}},
	{"events that name a session", "agent_sessions", 1000,
		`insert into events (seq, type, actor, payload, notify) values (0, 'issue.updated', '{"kind":"session","id":"` + manySource + `"}', '{}', false)`,
		`insert into events (seq, type, actor, payload, notify) select n, 'user_agent_state.updated', '{"kind":"user","id":"carol"}', jsonb_build_object('session_id', $1::uuid), false`,
		[]string{"agent_sessions", "events"}},
}

func (c manyChildren) store(t *testing.T, database *Store, childrenFirst bool) {
	t.Helper()
	child := c.child
	if !strings.HasPrefix(child, "with ") {
		child += fmt.Sprintf(" from generate_series(1, %d) n", c.children)
	}
	writes := []string{c.source, child}
	if childrenFirst {
		slices.Reverse(writes)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, write := range writes {
			var arguments []any
			if strings.Contains(write, "$1") {
				arguments = append(arguments, manySource)
			}
			if _, err := tx.Exec(t.Context(), write, arguments...); err != nil {
				return fmt.Errorf("%s: %w", write, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store %s: %v", c.name, err)
	}
}

func (c manyChildren) fills() []keyFill {
	return slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return !slices.Contains(c.tables, fill.table) })
}

func TestTheKeyFillFinishesARowThatManyOthersTakeKeysFrom(t *testing.T) {
	t.Parallel()
	for _, each := range manyChildrenCases {
		for _, childrenFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stored first=%t", each.name, childrenFirst), func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				fillClock(t, database)
				seedContentProjects(t, database)
				each.store(t, database, childrenFirst)
				if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, each.fills()); err != nil {
					t.Fatal(err)
				}
				requireRowSecurityExpectedKeys(t, database, each.tables)
			})
		}
	}
}

func slowReplies(t *testing.T, database *Store, each time.Duration) {
	t.Helper()
	changeRow(t, database, fmt.Sprintf(`create function slow_reply() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%f);
			return new;
		end $$;
		create trigger slow_reply before update on messages for each row when (old.in_reply_to is not null) execute function slow_reply()`, each.Seconds()))
}

// Each reply here takes an eighth of the limit, so a page of a fixed size would run out of time and start again.
func TestTheKeyFillCarriesKeysInPagesThatFitItsLimit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	limit := keyFillDeadlockTimeout(t, database) / 2
	fillClock(t, database)
	seedContentProjects(t, database)
	quoting := manyChildrenCases[1]
	quoting.children = 40
	quoting.store(t, database, true)
	// The walk writes what a reply can have before the message it quotes, so the replies get that here and the pages alone
	// write the rest.
	changeRow(t, database, `update messages set project_key = project_key where in_reply_to is not null`)
	slowReplies(t, database, limit/8)
	fills := quoting.fills()
	ranOut := 0
	fills[0].around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		if ReadSQLState(err).Is(keyFillRanOut...) {
			ranOut++
		}
		return done, err
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatal(err)
	}
	if ranOut != 0 {
		t.Errorf("%d transactions ran out of time, want each page to fit", ranOut)
	}
	requireRowSecurityExpectedKeys(t, database, quoting.tables)
}

// openWriters names the client transactions of the database that have written: a key fill waits for each older one.
func openWriters(t *testing.T, database *Store) []string {
	t.Helper()
	var open []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(format('process %s after %s', pid, query) order by pid), '{}')
		from pg_stat_activity where datname = current_database() and backend_type = 'client backend'
			and backend_xid is not null and pid <> pg_backend_pid()`).Scan(&open); err != nil {
		t.Fatalf("read who holds the key fill up: %v", err)
	}
	return open
}

// A row that a user's write holds for some seconds is no row that the fill cannot finish. The walk halves its batch 13
// times before it takes one row alone, so the row is held for longer than that. The holder begins to write only once the
// fill has seen every older transaction end, since the fill would wait for the holder too.
func TestTheKeyFillWaitsForARowThatAnotherTransactionHolds(t *testing.T) {
	t.Parallel()
	const heldFor = 16
	replies := manyChildrenCases[2]
	replies.children = 40
	for _, each := range []struct {
		name, held string
		filled     bool
	}{
		{"where the walk reaches it", `id = $1`, false},
		{"where the fill carries keys to it", `in_reply_to = $1`, true},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			fillClock(t, database)
			seedContentProjects(t, database)
			replies.store(t, database, each.filled)
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			held, met, polls, waited := int64(0), 0, 0, false
			fills := replies.fills()
			fills[0].around = func(ctx context.Context, batch func() (bool, error)) (bool, error) {
				if waited && held == 0 {
					tag, err := holder.Exec(ctx, `select from messages where `+each.held+` and (owner is not null) = $2 for update`, manySource, each.filled)
					if err != nil {
						return false, err
					}
					held = tag.RowsAffected()
				}
				done, err := batch()
				waited = waited || done
				// No client but the test's own holder writes here, and it lets go only after the fill's wait.
				if polls++; !waited && polls%1000 == 0 {
					if open := openWriters(t, database); len(open) != 0 {
						return false, fmt.Errorf("after %d polls the fill still waits for %q", polls, open)
					}
				}
				if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
					if met++; met == heldFor {
						if err := holder.Rollback(ctx); err != nil {
							return false, err
						}
					}
				}
				return done, err
			}
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
				t.Fatal(err)
			}
			if met != heldFor {
				t.Errorf("the fill met the held row %d times, want %d", met, heldFor)
			}
			requireRowSecurityExpectedKeys(t, database, replies.tables)
		})
	}
}

// Without the two conditions on the rows that a message passes its keys on to, one message carries all of its replies. Here
// they take five times the limit together, on a server of any speed.
func TestTheKeyFillStopsAtAMessageThatCarriesItsReplies(t *testing.T) {
	t.Parallel()
	replies := manyChildrenCases[2]
	replies.children = 40
	for _, childrenFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored first=%t", childrenFirst), func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			limit := keyFillDeadlockTimeout(t, database) / 2
			fillClock(t, database)
			seedContentProjects(t, database)
			replies.store(t, database, childrenFirst)
			slowReplies(t, database, limit/8)
			var installed string
			if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.messages_row_security_propagate()'::regprocedure)`).Scan(&installed); err != nil {
				t.Fatal(err)
			}
			for _, condition := range []struct{ held, without string }{
				{" and not (" + RowSecurityClasses.unfilledRow("messages", "p") + ")", ""},
				{"current_setting('" + keyFillTable + "', true) is distinct from 'messages'", "true"},
			} {
				if !strings.Contains(installed, condition.held) {
					t.Fatalf("the installed propagation of messages holds no %q to remove", condition.held)
				}
				installed = strings.ReplaceAll(installed, condition.held, condition.without)
			}
			changeRow(t, database, installed)
			err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, replies.fills())
			if err == nil || !strings.Contains(err.Error(), "fill the keys of messages: one row of messages") || !strings.Contains(err.Error(), manySource) {
				t.Errorf("the fill answers %v, want an error that names the message", err)
			}
		})
	}
}

func TestTheKeyFillGoesOnWithoutATableThatItCannotFinish(t *testing.T) {
	t.Parallel()
	const refused = "9d000000-0000-4000-8000-000000000002"
	database := openTestStore(t)
	limit := keyFillDeadlockTimeout(t, database) / 2
	fillClock(t, database)
	seedContentProjects(t, database)
	plant(t, database, "handoffs", map[string]any{"id": refused, "issue_key": "KEYCASE-1", "phase": "first", "version": 1})
	plant(t, database, "comments", map[string]any{"issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	changeRow(t, database, fmt.Sprintf(`create function slow_handoff() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%f);
			return new;
		end $$;
		create trigger slow_handoff before update on handoffs for each row execute function slow_handoff()`, limit.Seconds()*1.2))
	var fills []keyFill
	for _, table := range []string{"handoffs", "write_suggestions", "comments", "comment_blocks"} {
		fills = append(fills, keyFill{table: table})
	}
	const waiting = "comments_last"
	fills = append(fills, keyFill{table: "comments", progress: waiting, last: true})
	done := func(table string) bool {
		t.Helper()
		var done bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from key_fills where table_name = $1 and done_at is not null)`, table).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	}
	var logged bytes.Buffer
	err := database.fillKeys(t.Context(), slog.New(slog.NewTextHandler(&logged, nil)), RowSecurityClasses, fills)
	if err == nil || !strings.Contains(err.Error(), "one row of handoffs") || !strings.Contains(err.Error(), refused) {
		t.Errorf("the fill answers %v, want an error that names the handoff", err)
	}
	for _, words := range []string{"handoffs", refused, "its last try ran", "write_suggestions"} {
		if !strings.Contains(logged.String(), words) {
			t.Errorf("the log does not name %s: %s", words, logged.String())
		}
	}
	for table, want := range map[string]bool{"handoffs": false, "write_suggestions": false, "comments": true, "comment_blocks": true, waiting: false} {
		if got := done(table); got != want {
			t.Errorf("after the first try the fill of %s is done: %t, want %t", table, got, want)
		}
	}
	changeRow(t, database, `drop trigger slow_handoff on handoffs`)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatalf("try again without the slow row: %v", err)
	}
	for _, fill := range fills {
		if name := cmp.Or(fill.progress, fill.table); !done(name) {
			t.Errorf("after the second try the fill of %s is not done", name)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"handoffs", "comments"})
}

// fewRows says, for a link from one table to another, why one row of the first has few rows of the second.
var fewRows = map[string]string{
	"artifact_versions to artifacts":                    "a version belongs to one document",
	"messages to broadcasts":                            "a message belongs to one broadcast",
	"going_request_posts to going_requests":             "a post belongs to one request",
	"request_key_steps to request_keys":                 "a step belongs to one keyed request",
	"workflow_tuples to workflow_nodes":                 "a tuple starts at one node",
	"ci_workflow_runs to merge_bot_run_causes":          "a run has one cause for each of its attempts",
	"ci_workflow_runs to merge_bot_staging_cancels":     "a run has one row for each of its jobs that were cancelled",
	"ci_workflow_runs to merge_bot_staging_pushes":      "a push starts one run",
	"delivery_runs to merge_bot_run_causes":             "a run has one cause for each of its attempts",
	"delivery_runs to merge_bot_staging_cancels":        "a run has one row for each of its jobs that were cancelled",
	"delivery_runs to merge_bot_staging_pushes":         "a push starts one run",
	"merge_window_merge_groups to merge_bot_run_causes": "a group has one cause for each attempt of the run that decides it",
}

// A row that the fill writes stamps every row that takes keys from it in the same transaction, unless the fill of their
// table has not begun. So each link has a reason why these rows are few, however many the row has below it.
func TestNoRowOfTheKeyFillCarriesManyOthers(t *testing.T) {
	t.Parallel()
	classes := RowSecurityClasses
	place := firstFills(classes)
	installed := activePropagationTables(classes)
	used := map[string]bool{}
	for _, parent := range installed {
		if !classes[parent].passesKeys() {
			continue
		}
		propagation, err := classes.propagateSQL(parent, installed)
		if err != nil {
			t.Fatal(err)
		}
		_, follows := classes.ownSources(parent)
		for _, step := range classes.propagationSteps(parent, installed) {
			link := parent + " to " + step.table
			reason := fewRows[link]
			switch {
			case step.table == parent && len(follows) != 0:
				reason = "the fill carries them itself, page by page"
				if !strings.Contains(propagation, "current_setting('"+keyFillTable+"', true) is distinct from '"+parent+"'") {
					reason = ""
				}
			case reason != "":
				used[link] = true
			case !step.above && place[step.table] > place[parent]:
				reason = "their own fill begins later"
			}
			if parent == "agent_sessions" && step.table == "graph_tuples" {
				reason = "a session that many of them name leaves a mark, and they follow in steps"
				if !strings.Contains(propagation, sessionTuplesPrepareSQL()) || !strings.Contains(propagation, sessionTuplesFinishSQL()) {
					reason = ""
				}
			} else if step.inserted != "" && parent == "agent_sessions" && !strings.Contains(propagation, classes.withoutUnfilled(step, step.inserted)) {
				reason = ""
			}
			if reason == "" {
				t.Errorf("%s: a row that the fill writes can carry any number of them", link)
				continue
			}
			t.Logf("%s: %s", link, reason)
		}
	}
	for link := range fewRows {
		if !used[link] {
			t.Errorf("%s: no such link needs its reason", link)
		}
	}
}
