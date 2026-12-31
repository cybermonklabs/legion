package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// issueReads counts how often the transaction has looked for a row of issues.
const issueReads = `select coalesce(seq_scan, 0) + coalesce(idx_scan, 0) from pg_stat_xact_user_tables where relid = 'public.issues'::regclass`

// issueColumn is the column by which a row of one of the issueKeyStamps names its issue, and empty for any other table.
func issueColumn(table string) string {
	if !slices.Contains(issueKeyStamps, table) {
		return ""
	}
	return strings.TrimPrefix(RowSecurityClasses[table].Parents[0].On, "p.key = t.")
}

// TestAStampTakesTheProjectOutOfTheIssuesKey runs each stamp on an unconstrained copy of its table, so that no foreign key reads
// the issue beside it. The stamp that stood before is the control: it reads the issue, and stores the same project for every
// row that the foreign key lets in. A row without its issue is the one difference: its project is the one in the key.
func TestAStampTakesTheProjectOutOfTheIssuesKey(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	before := beforeQuickerStamps(RowSecurityClasses)
	for _, name := range issueKeyStamps {
		stored := func(replaced, issue string) (project string, reads int64) {
			t.Helper()
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			for _, statement := range []string{
				replaced,
				fmt.Sprintf(`create table public.stamped as select * from public.%s with no data`, name),
				fmt.Sprintf(`create trigger zz_row_security_stamp before insert on public.stamped for each row execute function public.%s_row_security_stamp()`, name),
			} {
				if _, err := tx.Exec(t.Context(), statement, pgx.QueryExecModeSimpleProtocol); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			var were int64
			if err := tx.QueryRow(t.Context(), issueReads).Scan(&were); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(t.Context(), fmt.Sprintf(`insert into public.stamped (%s) values ($1) returning coalesce(project_key, 'none')`, issueColumn(name)), issue).Scan(&project); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if err := tx.QueryRow(t.Context(), issueReads).Scan(&reads); err != nil {
				t.Fatal(err)
			}
			return project, reads - were
		}
		reading, err := before.stampSQL(name)
		if err != nil {
			t.Fatal(err)
		}
		function, _, _ := strings.Cut(reading, "\ncreate or replace trigger ")
		for _, row := range []struct{ issue, now, before string }{{"SEEDB-2", "SEEDB", "SEEDB"}, {"GONE-7", "GONE", "!"}} {
			if project, reads := stored("", row.issue); project != row.now || reads != 0 {
				t.Errorf("%s of %s: the stamp stores %s and reads issues %d times, want %s and no read", name, row.issue, project, reads, row.now)
			}
			if project, reads := stored(function, row.issue); project != row.before || reads == 0 {
				t.Errorf("control: %s of %s: the stamp that stood before stores %s and reads issues %d times, want %s and a read", name, row.issue, project, reads, row.before)
			}
		}
	}
}

// TestARequestMayNotAskForTheKeysOfAnEvent: the functions behind the stamp run as their owner and answer with the project that
// they find. A request that could call one with a made-up row would learn the project of a comment that it may not see.
func TestARequestMayNotAskForTheKeysOfAnEvent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for _, name := range keyReaders("events") {
		ask := `select public.` + name + `(jsonb_populate_record(null::public.events,
			'{"type":"comment.created","issue_key":"NOBODY-0","actor":{"kind":"user","id":"nobody"},"payload":{}}'), null, 'INSERT')`
		contentExec(t, database, ask)
		err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), ask)
			return err
		})
		if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("a request that calls %s gets %v, want no right to", name, err)
		}
	}
}

// TestAForeignKeyHoldsTheIssueOfEachStampThatDoesNotReadIt: without one a row could name an issue that is not there.
func TestAForeignKeyHoldsTheIssueOfEachStampThatDoesNotReadIt(t *testing.T) {
	t.Parallel()
	held := readNames(t, openTestStore(t).Pool, `select conrelid::regclass::text || '.' || attname from pg_constraint
		join pg_attribute on attrelid = conrelid and attnum = conkey[1]
		where contype = 'f' and confrelid = 'public.issues'::regclass and cardinality(conkey) = 1 and convalidated`)
	for _, name := range issueKeyStamps {
		if column := name + "." + issueColumn(name); !slices.Contains(held, column) {
			t.Errorf("no foreign key holds the issue of %s", column)
		}
	}
}

// TestTheStampOfAnEventStoresTheSameKeysForEachKind writes an event of each type whose payload names a row of every kind in
// another project, changes it, and compares its keys with those of the stamp that stood before.
func TestTheStampOfAnEventStoresTheSameKeysForEachKind(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const comment, ask, message, document = "c1000000-0000-4000-8000-000000000001", "a1000000-0000-4000-8000-000000000001",
		"b1000000-0000-4000-8000-000000000001", "d1000000-0000-4000-8000-000000000001"
	const carol = `{"kind":"user","id":"carol"}`
	contentExec(t, database, `insert into comments (id, issue_key, author, body) values ($1, 'SEEDB-2', $2, 'named')`, comment, carol)
	contentExec(t, database, `insert into messages (id, issue_key, author, body, target) values ($1, 'SEEDB-2', $2, 'named', 'person:dave')`, message, carol)
	contentExec(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'SEEDB', 'named', 'named', 'doc', $2)`, document, carol)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
	whole, err := beforeQuickerStamps(RowSecurityClasses).stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	whole, _, _ = strings.Cut(whole, "\ncreate or replace trigger ")
	types := slices.Concat(judgedEventTypes, ownerlessEventTypes, []string{"comment.delivery", "message.delivery", "result.superseded",
		"result.recorded", "child.status", "step.recorded", "plan.recorded", "references.published", "user_agent_state.updated", "a type that no code writes"})
	slices.Sort(types)
	types = slices.Compact(types)
	read := func(replaced string) map[string]string {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := tx.Exec(t.Context(), replaced, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for index, kind := range types {
			for place, columns := range map[string][3]*string{"an issue": {new("SEEDA-1")}, "a document": {nil, new(document)}, "a project": {nil, nil, new("SEEDA")}, "nothing": {}} {
				for named, ids := range map[string][3]string{"rows that are there": {comment, message, document}, "rows that are not there": {ask, ask, ask}} {
					payload := fmt.Sprintf(`{"id":%q,"comment_id":%q,"message_id":%q,"ask_id":%q,"artifact_id":%q,"version":"1","issue":"SEEDB-2","child_key":"SEEDB-2","session_id":"nobody","attempt":"1","target":"nobody","result_id":%q,"supersedes":%q}`,
						ids[0], ids[0], ids[1], ask, ids[2], ask, ask)
					var id int64
					if err := tx.QueryRow(t.Context(), `insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify)
						values ($1, $2::uuid, $3, $4, $5, $6, $7, false) returning id`, columns[0], columns[1], columns[2], 900000+len(found), kind, carol, payload).Scan(&id); err != nil {
						t.Fatalf("%s: %v", kind, err)
					}
					for _, change := range []struct{ name, set string }{
						{"written", ""}, {"with another payload", `payload = payload || '{"more":1}'`},
						{"passed its keys again", `subject_project = subject_project`},
						{"with another type", fmt.Sprintf("type = '%s'", types[(index+7)%len(types)])},
					} {
						if change.set != "" {
							if _, err := tx.Exec(t.Context(), `update events set `+change.set+` where id = $1`, id); err != nil {
								t.Fatalf("%s %s: %v", kind, change.name, err)
							}
						}
						var keys string
						if err := tx.QueryRow(t.Context(), `select (to_jsonb(e) - array['id', 'created_at', 'seq', 'payload'])::text from events e where id = $1`, id).Scan(&keys); err != nil {
							t.Fatal(err)
						}
						found[strings.Join([]string{kind, "of " + place, "naming " + named, change.name}, ", ")] = keys
					}
				}
			}
		}
		return found
	}
	now, before := read("select 1"), read(whole)
	if len(now) != len(types)*4*2*4 {
		t.Fatalf("%d events compared, want %d", len(now), len(types)*4*2*4)
	}
	for event, keys := range before {
		if now[event] != keys {
			t.Errorf("%s: the stamp stores\n%s\nwant\n%s", event, now[event], keys)
		}
	}
}

// TestASourceForANewTypeOfEventIsKnownToTheFunctionThatTheTypeTakes adds sources to events as a later change would. A type that
// one source asks for by itself goes to the function that knows every source, and a condition that does not begin with the type
// reaches every function.
func TestASourceForANewTypeOfEventIsKnownToTheFunctionThatTheTypeTakes(t *testing.T) {
	t.Parallel()
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	events := classes["events"]
	events.Targets = append(events.Targets, rowOf("issues", "t.type = 'comment.moved' and p.key = t.payload ->> 'moved_to'"),
		rowOf("issues", "p.key = t.payload ->> 'any_type'"), rowOf("issues", "t.type like 'ask.%' and p.key = t.payload ->> 'asked_in'"))
	classes["events"] = events
	sql, err := classes.stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	functions := map[string]string{}
	for _, statement := range statedFunctions(t, sql) {
		functions[statedFunction.FindStringSubmatch(statement)[1]] = statement
	}
	front, _, _ := strings.Cut(functions["events_row_security_stamp"], "elsif")
	if !strings.Contains(front, "new.type = 'comment.moved'") || !strings.Contains(front, "events_row_security_keys_any(new, old, tg_op)") {
		t.Errorf("the front does not send comment.moved to the function that knows every source:\n%s", front)
	}
	for source, want := range map[string][]string{"moved_to": {"any"}, "any_type": {"any", "ask", "comment", "message", "own"}, "asked_in": {"any", "ask"}} {
		var known []string
		for name, text := range functions {
			if kind, found := strings.CutPrefix(name, "events_row_security_keys_"); found && strings.Contains(text, "'"+source+"'") {
				known = append(known, kind)
			}
		}
		slices.Sort(known)
		if !slices.Equal(known, want) {
			t.Errorf("the source %s is known to the functions %q, want %q", source, known, want)
		}
	}
}
