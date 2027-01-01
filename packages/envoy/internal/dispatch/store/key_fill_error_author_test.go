package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func errorAuthorSteps() []keyFill {
	return slices.DeleteFunc(rowSecurityKeyFills(), func(step keyFill) bool { return !strings.HasSuffix(step.progress, "_error_author") })
}

func TestTheKeyFillNamesTheAuthorOfAnOlderErrorText(t *testing.T) {
	t.Parallel()
	type receipt struct {
		actor map[string]any
		words string
	}
	const words = "No active model on session"
	placed := func(session string) map[string]any {
		return map[string]any{"kind": "session", "id": session, "project": "SEEDB"}
	}
	carol := map[string]any{"kind": "user", "id": "carol"}
	cases := []struct {
		name, words string
		receipts    []receipt
		want        string
	}{
		{"the agent that it went to", words, []receipt{{placed("the addressee"), words}}, "the addressee {SEEDB}"},
		{"the role's present holder, whose receipt names no project", words, []receipt{{map[string]any{"kind": "session", "id": "the holder"}, words}}, "the holder {SEEDB}"},
		{"the successor of a replaced session", words, []receipt{{placed("the successor"), words}}, "the successor {SEEDB}"},
		{"Dispatch, for the person who asked", words, []receipt{{carol, words}}, "carol {}"},
		{"the last of two texts", words, []receipt{{carol, "An older text"}, {placed("the successor"), words}}, "the successor {SEEDB}"},
		{"one text of two authors", words, []receipt{{carol, words}, {placed("the successor"), words}}, "the successor {SEEDB}"},
		{"a receipt without the text", words, []receipt{{placed("the addressee"), ""}}, "- {*}"},
		{"no receipt", words, nil, "- {*}"},
		{"no error any more", "", []receipt{{placed("the addressee"), words}}, "- {SEEDB}"},
		{"no error any more, from the role's present holder", "", []receipt{{map[string]any{"kind": "session", "id": "the holder"}, words}}, "- {SEEDB}"},
		{"a text that a person's replaced", words, []receipt{{placed("the addressee"), "An older text"}, {carol, words}}, "carol {SEEDB}"},
	}
	posts := []struct{ table, post, column, event string }{
		{"message_deliveries", "messages", "message_id", "message.delivery"},
		{"comment_deliveries", "comments", "comment_id", "comment.delivery"},
	}
	for _, fill := range []struct {
		name  string
		names bool
	}{{"the fill", true}, {"control: the fill without the authors' steps", false}} {
		t.Run(fill.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			fillClock(t, database)
			plant(t, database, "events", map[string]any{"type": "issue.updated", "issue_key": "KEYCASE-2", "seq": 1, "actor": placed("the holder"), "created_at": "2020-01-01T00:00:00Z"})
			said := 0
			id := func(post, index int) string { return fmt.Sprintf("9f000000-0000-4000-8000-%06d%06d", post+1, index+1) }
			for post, at := range posts {
				for index, row := range cases {
					stored := map[string]any{"id": id(post, index), "author": carol, "body": "Can this ship?"}
					delivery := map[string]any{at.column: id(post, index), "attempt": 1, "delivery": "steer", "session_id": "the addressee", "state": "failed"}
					if at.post == "comments" {
						stored["issue_key"], delivery["target"] = "KEYCASE-1", "role:tester"
					} else {
						stored["target"] = "person:dave"
					}
					if row.words != "" {
						delivery["error"] = row.words
					}
					plant(t, database, at.post, stored)
					plant(t, database, at.table, delivery)
					for _, written := range row.receipts {
						payload := map[string]any{at.column: id(post, index), "attempt": 1, "target": "role:tester", "state": "failed"}
						if written.words != "" {
							payload["error"] = written.words
						}
						event := map[string]any{"type": at.event, "actor": written.actor, "payload": payload}
						if at.post == "comments" {
							said++
							event["issue_key"], event["seq"] = "KEYCASE-1", said
						}
						plant(t, database, "events", event)
					}
				}
			}
			changeRow(t, database, `delete from key_fills`)

			fills := rowSecurityKeyFills()
			var counted []string
			if fill.names {
				counted = []string{"2 rows of comment_deliveries_error_author", "2 rows of message_deliveries_error_author"}
			} else {
				fills = slices.DeleteFunc(fills, func(step keyFill) bool { return strings.HasSuffix(step.progress, "_error_author") })
			}
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
				t.Fatal(err)
			}
			for post, at := range posts {
				for index, row := range cases {
					want := row.want
					if !fill.names {
						want = "- {}"
					}
					var got string
					if err := database.Pool.QueryRow(t.Context(), `select coalesce(error_author ->> 'id', '-') || ' ' || coalesce(target_project_keys::text, 'no keys')
						from `+at.table+` where `+at.column+` = $1`, id(post, index)).Scan(&got); err != nil || got != want {
						t.Errorf("%s: the delivery in %s has the author and the projects %q (%v), want %q", row.name, at.table, got, err, want)
					}
					if fill.names && strings.HasSuffix(row.want, "{SEEDB}") {
						var open int
						if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1 and payload ->> '`+at.column+`' = $2
							and payload ->> 'error' is not null and not coalesce('SEEDB' = any(target_project_keys), false)`, at.event, id(post, index)).Scan(&open); err != nil || open != 0 {
							t.Errorf("%s: %d receipts in %s hold an error's text without its author's project (%v), want none", row.name, open, at.event, err)
						}
					}
					if row.name != "a receipt without the text" {
						continue
					}
					var closed bool
					if err := database.Pool.QueryRow(t.Context(), `select coalesce($3 = any(target_project_keys), false) from events where type = $1 and payload ->> '`+at.column+`' = $2`,
						at.event, id(post, index), EveryProjectTarget).Scan(&closed); err != nil || closed != fill.names {
						t.Errorf("the event of the delivery in %s takes the delivery's project %s: %t (%v), want %t", at.table, EveryProjectTarget, closed, err, fill.names)
					}
					if !fill.names {
						continue
					}
					for _, reader := range []struct {
						name, projects string
						admitted       bool
					}{
						{"who sees every project", "(select array_agg(key) from public.projects)", true},
						{"who sees all but one", "(select array_agg(key) from public.projects where key <> 'SEEDB')", false},
					} {
						predicate, err := RowSecurityPredicate(RowSecurityClasses, at.table, "t", RowSecurityViewer{Projects: reader.projects, Open: "true", Parties: "'{}'::text[]"})
						if err != nil {
							t.Fatal(err)
						}
						var admitted bool
						if err := database.Pool.QueryRow(t.Context(), `select (`+predicate+`) is true from `+at.table+` t where `+at.column+` = $1`, id(post, index)).Scan(&admitted); err != nil || admitted != reader.admitted {
							t.Errorf("a full member %s reads the delivery of an unknown author in %s: %t (%v), want %t", reader.name, at.table, admitted, err, reader.admitted)
						}
					}
				}
			}
			if named, err := database.UnsourcedRows(t.Context()); err != nil || !slices.Equal(named, counted) {
				t.Errorf("the fill counts %q (%v), want %q", named, err, counted)
			}
		})
	}
}

// TestAReceiptThatNamesNoTargetNamesTheAuthorOfAnError: the receipts of messages from 12 to 14 September 2026 name no target. The
// comment made from such a message finds the author of its error there alone.
func TestAReceiptThatNamesNoTargetNamesTheAuthorOfAnError(t *testing.T) {
	t.Parallel()
	const post, words = "9f000000-0000-4000-8000-000000000001", "No active model on session"
	database := openTestStore(t)
	seedContentProjects(t, database)
	plant(t, database, "comments", map[string]any{"id": post, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "Can this ship?"})
	plant(t, database, "comment_deliveries", map[string]any{"comment_id": post, "target": "session:the addressee", "attempt": 1, "delivery": "steer", "session_id": "the addressee", "state": "failed", "error": words})
	plant(t, database, "events", map[string]any{"type": "message.delivery", "issue_key": "KEYCASE-1", "seq": 1, "actor": map[string]any{"kind": "session", "id": "the addressee"},
		"payload": map[string]any{"message_id": post, "attempt": 1, "state": "failed", "error": words}})
	changeRow(t, database, `delete from key_fills`)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, errorAuthorSteps()); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select coalesce(error_author ->> 'id', 'nobody') from comment_deliveries`, "the addressee")
}

// TestAReceiptThatHasItsKeysGetsTheProjectOfItsErrorsAuthor: a server from before error_author writes the delivery and its
// receipt while the triggers are there, so both have whole keys that leave out the project of the agent that wrote the text.
// The last delivery also has the mark of a message whose source is missing. Its receipt waits for that source, so the step
// of events gives it the project in the control too, and it gets no such mark.
func TestAReceiptThatHasItsKeysGetsTheProjectOfItsErrorsAuthor(t *testing.T) {
	t.Parallel()
	for _, fill := range []struct {
		name, want string
		receipts   bool
	}{{"the fill", "{SEEDB}", true}, {"control: the fill without the receipts' steps", "{}", false}} {
		t.Run(fill.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			messagesAlone(t, database)
			seedContentProjects(t, database)
			fillClock(t, database)
			plant(t, database, "agent_sessions", map[string]any{"id": "the writer", "project_key": "SEEDB", "placed_by_broker": true})
			for _, statement := range []string{
				`insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"carol"}', 'Can this ship?', 'person:dave')`,
				`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error) values ($1, 1, 'steer', 'the addressee', 'failed', 'No active model')`,
				`insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Can this ship?')`,
				`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error) values ($1, 'role:tester', 1, 'steer', 'the addressee', 'failed', 'No active model')`,
				`insert into events (type, issue_key, seq, actor, payload, notify)
					select kind || '.delivery', case kind when 'comment' then 'KEYCASE-1' end, 1000 + row_number() over (), '{"kind":"session","id":"the writer"}',
						jsonb_build_object(kind || '_id', $1::text, 'target', 'role:tester', 'attempt', 1, 'state', 'failed', 'error', words), false
					from unnest(array['message', 'comment']) kind, unnest(array['No active model', null]) words`,
			} {
				contentExec(t, database, statement, "9f000000-0000-4000-8000-000000000001")
			}
			for _, statement := range []string{
				`insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"system","id":"dispatch-reviewer"}', 'Write question ` + lostItem + ` again, so that a reader understands it.')`,
				`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error) values ($1, 1, 'btw', 'the addressee', 'failed', 'No active model')`,
				`insert into events (type, seq, actor, payload, notify)
					values ('message.delivery', 2000, '{"kind":"session","id":"the writer"}', jsonb_build_object('message_id', $1::text, 'attempt', 1, 'state', 'failed', 'error', 'No active model'), false)`,
			} {
				contentExec(t, database, statement, "9f000000-0000-4000-8000-000000000002")
			}
			const keys = `select string_agg(concat_ws(' ', type, payload ->> 'error', target_project_keys), ', ' order by seq) from events where type like '%.delivery' and seq < 2000`
			held := func(with string) string {
				return "message.delivery No active model " + with + ", message.delivery {}, comment.delivery No active model " + with + ", comment.delivery {}"
			}
			const waits = `select concat_ws(' ', 'SEEDB' = any(array_remove(copied_project_keys, null)), array_position(copied_project_keys, '!') is not null) from events where seq = 2000`
			contentWant(t, database, keys, held("{}"))
			contentWant(t, database, waits, "f f")

			changeRow(t, database, `delete from key_fills`)
			steps := slices.DeleteFunc(rowSecurityKeyFills(), func(step keyFill) bool { return !fill.receipts && strings.HasSuffix(step.progress, "_error_receipts") })
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, steps); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select (select string_agg(target_project_keys::text, '' order by message_id) from message_deliveries) || (select target_project_keys::text from comment_deliveries)`, "{SEEDB}{!,SEEDB}{SEEDB}")
			contentWant(t, database, keys, held(fill.want))
			contentWant(t, database, waits, "t f")
		})
	}
}

// TestTheKeyFillNamesTheAuthorOfAMovedAttemptsError: a message's attempt that failed before error_author has its twin on
// the comment, and both take the author from the receipt that names the message. The comment's attempt at another target
// has the same number, and that receipt is not its own. The controls let the fill's write cross from one of the two tables.
func TestTheKeyFillNamesTheAuthorOfAMovedAttemptsError(t *testing.T) {
	t.Parallel()
	const guard = " or pg_catalog.current_setting('dispatch.key_fill', true) <> ''"
	for _, crossing := range []struct{ name, function, strays string }{
		{name: "the fill"},
		{"control: from the message", "write_comment_attempt_of_message", "comment_deliveries"},
		{"control: from the comment", "write_message_attempt_of_comment", "message_deliveries"},
	} {
		t.Run(crossing.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			fillClock(t, database)
			for _, statement := range []string{
				`insert into messages (id, issue_key, author, body, target) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Can this ship?', 'session:the addressee')`,
				`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error) values ($1, 1, 'steer', 'the addressee', 'failed', 'No active model')`,
				`insert into comment_mentions (comment_id, target, delivery, added_at) values ($1, 'role:tester', 'steer', now())`,
				`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error) values ($1, 'role:tester', 1, 'steer', 'the addressee', 'failed', 'No active model')`,
				`insert into events (type, issue_key, seq, actor, payload, notify) values ('message.delivery', 'KEYCASE-1', 1000, '{"kind":"session","id":"the writer","project":"SEEDB"}',
					jsonb_build_object('message_id', $1::text, 'attempt', 1, 'state', 'failed', 'error', 'No active model'), false)`,
			} {
				contentExec(t, database, statement, "9f000000-0000-4000-8000-000000000001")
			}
			changeRow(t, database, `delete from key_fills`)
			if crossing.function != "" {
				var stored string
				if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::regproc)`, crossing.function).Scan(&stored); err != nil || strings.Count(stored, guard) != 1 {
					t.Fatalf("%s names the fill's setting %d times (%v), want once", crossing.function, strings.Count(stored, guard), err)
				}
				changeRow(t, database, strings.Replace(stored, guard, "", 1))
			}
			err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills())
			if crossing.function != "" {
				if !errors.Is(err, ErrKeyFillStrayed) || !strings.Contains(err.Error(), "it would also change "+crossing.strays) {
					t.Errorf("the fill answers %v, want its refusal to change %s", err, crossing.strays)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select concat_ws(' ', error_author ->> 'id', target_project_keys) from message_deliveries`, "the writer {SEEDB}")
			contentWant(t, database, `select string_agg(concat_ws(' ', target, error_author ->> 'id', target_project_keys), ', ' order by target) from comment_deliveries`,
				"role:tester {*}, session:the addressee the writer {SEEDB}")
		})
	}
}

func plantErrorTexts(t *testing.T, database *Store, count int) {
	t.Helper()
	messagesAlone(t, database)
	seedContentProjects(t, database)
	const post = `('9f000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid`
	for _, statement := range []string{
		`insert into messages (id, author, body, target) select ` + post + `, '{"kind":"user","id":"carol"}', 'Can this ship?', 'person:dave' from generate_series(1, $1::int) n`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error)
			select ` + post + `, 1, 'steer', 'the addressee', 'failed', 'Words ' || n from generate_series(1, $1::int) n`,
		`insert into comments (id, issue_key, author, body) select ` + post + `, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Can this ship?' from generate_series(1, $1::int) n`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error)
			select ` + post + `, 'role:tester', 1, 'steer', 'the addressee', 'failed', 'Words ' || n from generate_series(1, $1::int) n`,
		`insert into events (type, actor, payload, notify, seq)
			select kind || '.delivery', '{"kind":"session","id":"the addressee","project":"SEEDB"}',
				jsonb_build_object(kind || '_id', ` + post + `, 'target', 'role:tester', 'attempt', 1, 'state', 'failed', 'error', 'Words ' || n), false, n
			from unnest(array['message', 'comment']) kind, generate_series(1, $1::int) n`,
	} {
		changeRow(t, database, statement, count)
	}
}

func contentOfEveryTable(t *testing.T, database *Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select relname::text, (xpath('/row/content/text()', query_to_xml(
			format('select md5(coalesce(string_agg(t::text, %L order by t::text), %L)) as content from public.%I t', '', '', relname), false, true, '')))[1]::text
		from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	content := map[string]string{}
	var table, held string
	if _, err := pgx.ForEachRow(rows, []any{&table, &held}, func() error {
		content[table] = held
		return nil
	}); err != nil {
		t.Fatalf("read what every table holds: %v", err)
	}
	return content
}

// TestTheStepForErrorAuthorsWritesNoOtherTable: no comment counts as changed and nothing is queued for the search. The
// control has the trigger function from before the step's migration, and the fill refuses what that would mark.
func TestTheStepForErrorAuthorsWritesNoOtherTable(t *testing.T) {
	t.Parallel()
	for _, mark := range []struct {
		name    string
		earlier bool
	}{{"the step", false}, {"control: the earlier function", true}} {
		t.Run(mark.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			fillClock(t, database)
			plantErrorTexts(t, database, 3)
			if mark.earlier {
				function, err := RowSecurityErrorAuthorMarkDownSQL()
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, function)
			}
			before := contentOfEveryTable(t, database)
			err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, errorAuthorSteps())
			if mark.earlier {
				if !errors.Is(err, ErrKeyFillStrayed) || !strings.Contains(err.Error(), "comment_list_marks") || !strings.Contains(err.Error(), "comment_watermarks") {
					t.Errorf("the fill answers %v, want its refusal to change comment_list_marks and comment_watermarks", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var written []string
			for table, held := range contentOfEveryTable(t, database) {
				if before[table] != held {
					written = append(written, table)
				}
			}
			if slices.Sort(written); !slices.Equal(written, []string{"comment_deliveries", "key_fills", "message_deliveries"}) {
				t.Errorf("the step wrote %v, want its own two tables and key_fills", written)
			}
		})
	}
}

// TestTheStepForErrorAuthorsReadsNoTableWhole: a batch has half a second. The control lets the planner see how many rows a
// batch can hold, and it then reads the deliveries whole to update them.
func TestTheStepForErrorAuthorsReadsNoTableWhole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plantErrorTexts(t, database, 600)
	plantSilentEntries(t, database, "a busy session", 20000)
	changeRow(t, database, `analyze events, message_deliveries, comment_deliveries`)
	plan := func(statement string) string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `explain (costs off) `+strings.NewReplacer("$1", "'(0,0)'", "$2", "'(4,0)'").Replace(statement))
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	for _, step := range errorAuthorSteps() {
		held := plan(step.statement)
		if !strings.Contains(held, "using events_delivery_receipts on events") || !strings.Contains(held, "Tid Scan on "+step.table) || strings.Contains(held, "Seq Scan") {
			t.Errorf("the step %s finds a receipt without its index, or a delivery without its place:\n%s", step.progress, held)
		}
		if estimated := plan(strings.Replace(step.statement, plannedAsFewRows("delivery"), "true", 1)); !strings.Contains(estimated, "Seq Scan on "+step.table) {
			t.Errorf("control: with the planner's own estimate the step %s does not read %s whole:\n%s", step.progress, step.table, estimated)
		}
	}
}
