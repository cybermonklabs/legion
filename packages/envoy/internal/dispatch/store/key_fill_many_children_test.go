//go:build testhooks

package store

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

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

// keyFillPages counts the rows that a transaction of the fill gives to statement, over all of its pages.
type keyFillPages struct {
	statement string
	most, now int
}

func (p *keyFillPages) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(data.SQL, keyFillTransactionSetting):
		p.now = 0
	case data.SQL == p.statement:
		page, _ := data.Args[2].([]string)
		p.now += len(page)
		p.most = max(p.most, p.now)
	}
	return ctx
}

func (*keyFillPages) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Each reply here takes at least an eighth of the limit, and the fill takes no page that would end after half of it, so three
// replies fit into a transaction. The test counts what a transaction asks for and not whether it ran out of time: on a slow
// machine a page that fits can run out too, and the fill repeats it.
func TestTheKeyFillCarriesKeysInPagesThatFitItsLimit(t *testing.T) {
	t.Parallel()
	const share, fit = 8, 3
	quoting := manyChildrenCases[1]
	quoting.children = 40
	classes := classesThatJudge(quoting.table, "slow_reply", "it waits and returns the row as it is")
	follow, _, err := classes.followers(quoting.table)
	if err != nil {
		t.Fatal(err)
	}
	pages := &keyFillPages{statement: follow.fill}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = pages })
	limit := keyFillDeadlockTimeout(t, database) / 2
	fillClock(t, database)
	seedContentProjects(t, database)
	quoting.store(t, database, true)
	changeRow(t, database, `update messages set project_key = project_key where in_reply_to is not null`)
	changeRow(t, database, fmt.Sprintf(`create function slow_reply() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%f);
			return new;
		end $$;
		create trigger slow_reply before update on messages for each row when (old.in_reply_to is not null) execute function slow_reply()`, limit.Seconds()/share))
	if err := database.fillKeys(t.Context(), discardLog, classes, quoting.fills()); err != nil {
		t.Fatal(err)
	}
	if pages.most == 0 || pages.most > fit {
		t.Errorf("a transaction asks for %d replies, want one to %d", pages.most, fit)
	}
	requireRowSecurityExpectedKeys(t, database, quoting.tables)
}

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

// Without the two conditions on the rows that a message passes its keys on to, one message carries all of its replies. Each
// change of a message waits, so that together they outlast the fill's transaction however fast the stamps are.
func TestTheKeyFillStopsAtAMessageThatCarriesItsReplies(t *testing.T) {
	t.Parallel()
	replies := manyChildrenCases[2]
	for _, childrenFirst := range []bool{false, true} {
		for _, carries := range []bool{false, true} {
			t.Run(fmt.Sprintf("stored first=%t/carries=%t", childrenFirst, carries), func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				limit := keyFillDeadlockTimeout(t, database) / 2
				fillClock(t, database)
				seedContentProjects(t, database)
				replies.store(t, database, childrenFirst)
				changeRow(t, database, fmt.Sprintf(`create function slow_message() returns trigger language plpgsql as $$
					begin
						perform pg_sleep(%f);
						return null;
					end $$;
					create trigger slow_message after update on messages for each row execute function slow_message()`,
					2*limit.Seconds()/float64(replies.children)))
				if carries {
					carryReplies(t, database)
				}
				err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, replies.fills())
				if !carries {
					if err != nil {
						t.Fatalf("the fill of messages that each change alone: %v", err)
					}
					requireRowSecurityExpectedKeys(t, database, replies.tables)
					return
				}
				if err == nil || !strings.Contains(err.Error(), "fill the keys of messages: one row of messages") || !strings.Contains(err.Error(), manySource) {
					t.Errorf("the fill answers %v, want an error that names the message", err)
				}
			})
		}
	}
}

func carryReplies(t *testing.T, database *Store) {
	t.Helper()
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
			return null;
		end $$;
		create trigger slow_handoff after update on handoffs for each row execute function slow_handoff()`, limit.Seconds()*1.2))
	var fills []keyFill
	for _, table := range []string{"handoffs", "write_suggestions", "comments", "comment_blocks"} {
		fills = append(fills, keyFill{table: table})
	}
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
	for table, want := range map[string]bool{"handoffs": false, "write_suggestions": false, "comments": true, "comment_blocks": true} {
		if got := done(table); got != want {
			t.Errorf("after the first try the fill of %s is done: %t, want %t", table, got, want)
		}
	}
	changeRow(t, database, `drop trigger slow_handoff on handoffs`)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatalf("try again without the slow row: %v", err)
	}
	for _, fill := range fills {
		if !done(fill.table) {
			t.Errorf("after the second try the fill of %s is not done", fill.table)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"handoffs", "comments"})
}

var fewRows = map[string]string{
	"artifact_versions to artifacts":          "a version belongs to one document",
	"comments to broadcasts":                  "a post belongs to one broadcast",
	"messages to broadcasts":                  "a message belongs to one broadcast",
	"workflow_tuples to workflow_nodes":       "a tuple names one node",
	"going_request_posts to going_requests":   "a post belongs to one request",
	"going_request_sources to going_requests": "a source belongs to one request",
	"request_key_steps to request_keys":       "a step belongs to one keyed request",
	"events to outbox_role_copy_expiries":     "a copy of an event expires once for each role and each time that it is kept",
	"events to project_access_changes":        "a change of access has one event",
	"events to word_questions":                "the pass over the events asks one question of an event",

	"agent_sessions to graph_tuples": "a session with more than 200 of them leaves them to its mark",

	"ci_workflow_runs to merge_bot_run_causes":      "a run has one cause for each attempt",
	"ci_workflow_runs to merge_bot_staging_cancels": "a run belongs to one push of a staging branch",
	"ci_workflow_runs to merge_bot_staging_pushes":  "a run belongs to one push of a staging branch",
	"delivery_runs to merge_bot_run_causes":         "a run has one cause for each attempt",
	"delivery_runs to merge_bot_staging_cancels":    "a run belongs to one push of a staging branch",
	"delivery_runs to merge_bot_staging_pushes":     "a run belongs to one push of a staging branch",

	"merge_window_merge_groups to merge_window_merge_groups": "a merge queue builds one group on another, and again after a group leaves",
	"merge_window_merge_groups to merge_bot_run_causes":      "a group has the causes of its own runs",
}

// A row that the fill writes stamps every row that takes keys from it in the same transaction, unless the fill of their
// table has not begun. So each link has a reason why these rows are few, however many the row has below it.
func TestNoRowOfTheKeyFillCarriesManyOthers(t *testing.T) {
	t.Parallel()
	classes := RowSecurityClasses
	place := map[string]int{}
	for index, fill := range classes.keyFills() {
		if fill.walksItsTable() {
			place[fill.table] = index
		}
	}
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
			case link == "agent_sessions to graph_tuples":
				used[link] = strings.Contains(propagation, "tuple_count > 200")
				if !used[link] {
					reason = ""
				}
			case reason != "":
				used[link] = true
			case step.table == parent && len(follows) != 0:
				reason = "the fill carries them itself, page by page"
				if !strings.Contains(propagation, "current_setting('"+keyFillTable+"', true) is distinct from '"+parent+"'") {
					reason = ""
				}
			case !step.above && place[step.table] > place[parent]:
				reason = "their own fill begins later"
			}
			if step.inserted != "" && parent == "agent_sessions" && step.table != "graph_tuples" && !strings.Contains(propagation, classes.withoutUnfilled(step, step.inserted)) {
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
