//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	faultFile    = "9b000000-0000-4000-8000-000000000001"
	faultComment = "9b000000-0000-4000-8000-000000000002"
	faultHidden  = "9b000000-0000-4000-8000-000000000003"
	faultQuoting = "9b000000-0000-4000-8000-000000000004"
	faultPlain   = "9b000000-0000-4000-8000-000000000005"
	faultRequest = "9b000000-0000-4000-8000-000000000006"
	faultRun     = "9b000000-0000-4000-8000-000000000007"
)

// seedFaultRows gives each counted table a row with right keys. Beside those it writes posts for each way in which a writer
// places one, copies of a post that quotes another project, a file in an agent's conversation whose second version moves it
// from SEEDA to BETA, with a row made from each version, and rows of the command bar that nobody may read, because a source is
// not there or the run noted none.
func seedFaultRows(t *testing.T, database *Store) *pgx.Conn {
	t.Helper()
	const carol, host = `{"kind":"user","id":"carol"}`, `{"kind":"session","id":"host"}`
	tables := KeyCountTables()
	seedContentProjects(t, database)
	messagesAlone(t, database)
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('host', 'SEEDA', true, '{SEEDA}'), ('alone', 'ALPHA', false, '{ALPHA}')`)
	seedContentCatalog(t, database, tables)
	moveIssuesToTheirProject(t, database)
	contentExec(t, database, `insert into key_fills (table_name, started_at) select name, now() from unnest($1::text[]) name on conflict (table_name) do update set started_at = excluded.started_at`, tables)
	for _, statement := range []string{
		`insert into comments (author, body, direct_session_id) values ('` + carol + `', 'to an agent', 'host'), ('` + host + `', 'from an agent', 'host')`,
		`insert into messages (author, body, target) values ('` + carol + `', 'to an agent', 'session:host'), ('` + host + `', 'from an agent', 'person:alice'),
			('{"kind":"session","id":"late"}', 'from an unknown agent', 'person:alice'),
			('{"kind":"session","id":"stray","project":"NOWHERE"}', 'of a project that is not there', 'person:alice'),
			('{"kind":"session","id":"stray","project":"NOWHERE"}', 'of a project that is not there, to an agent', 'session:host'),
			('{"kind":"session","id":"alone","project":"NOWHERE"}', 'of an agent that no broker placed, to an agent', 'session:host'),
			('{"kind":"user","id":"carol","project":"SEEDA"}', 'by an older server', 'person:alice'), ('null', 'by nobody', 'person:alice')`,
		`insert into session_titles (session_id, title, titled_at, writer_actor) values ('host', 'a title', now(), '` + host + `')`,
		`insert into messages (id, author, body, target) values ('` + faultHidden + `', '{"kind":"session","id":"asker","project":"SEEDB"}', 'of a hidden project', 'session:host')`,
		`insert into messages (id, author, body, target, in_reply_to, replies_to_quote) values ('` + faultQuoting + `', '` + host + `', 'quoting a hidden project', 'session:host', '` + faultHidden + `', 'hidden')`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ('` + faultQuoting + `', 1, 'btw', 'host', 'sent')`,
		`insert into post_body_history (message_id, body, edited_by) values ('` + faultQuoting + `', 'older words', '` + host + `')`,
		`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery) values ('message', '` + faultQuoting + `', 'session:host', 1, 'host', 'quoting', 'direct', 'btw')`,
		`insert into events (type, actor, payload, notify, seq) values ('message.created', '` + host + `', jsonb_build_object('id', '` + faultQuoting + `'), false, 1)`,
		`insert into artifacts (id, session_id, slug, name, kind, created_by, created_at) values ('` + faultFile + `', 'host', 'notes', 'notes.md', 'doc', '` + carol + `', now() - interval '3 hours')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors, created_at) values ('` + faultFile + `', 1, 'one', '[{"kind":"session","id":"first","project":"SEEDA"}]', now() - interval '3 hours')`,
		`insert into comments (id, artifact_id, author, body) values ('` + faultComment + `', '` + faultFile + `', '` + carol + `', 'on the file')`,
		`insert into doc_updates (artifact_id, version, update, content_changed, created_at) values ('` + faultFile + `', 1, '\x00', true, now() - interval '2 hours')`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at) values ('` + faultComment + `', 'session:host', 1, 'btw', 'sent', now() - interval '2 hours')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors, created_at) values ('` + faultFile + `', 2, 'two', '[{"kind":"session","id":"second","project":"BETA"}]', now() - interval '1 hour')`,
		`insert into doc_updates (artifact_id, version, update, content_changed) values ('` + faultFile + `', 2, '\x00', true)`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('` + faultComment + `', 'session:host', 2, 'btw', 'sent')`,
		`delete from request_key_steps`, `delete from request_keys`,
		`insert into request_keys (login, idempotency_key, request_digest, method, path, recovery) values ('carol', 'quoting', 'digest', 'POST', '/api/v2/messages', jsonb_build_object('message_id', '` + faultQuoting + `'))`,
		`insert into request_key_steps (login, idempotency_key, entry) values ('carol', 'quoting', '{"key":"KEYCASE-1"}')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by) values ('` + faultPlain + `', 'SEEDA', 'plan', 'plan.md', 'doc', '` + carol + `')`,
		`insert into doc_updates (artifact_id, version, update, content_changed) values ('` + faultPlain + `', 1, '\x00', true)`,
	} {
		contentExec(t, database, statement)
	}
	var id string
	facts.Row(t, database.Pool, &id, `insert into going_requests (id, author, project, words, ends_at) values ('`+faultRequest+`', '`+carol+`', 'SEEDA', 'about what is not there', now() + interval '1 hour') returning id::text`)
	contentExec(t, database, `insert into going_request_sources (request_id, kind, item_id) values ('`+faultRequest+`', 'issue', 'MISSING-1')`)
	facts.Row(t, database.Pool, &id, `insert into going_runs (id, author_login, words, context, shape, state) values ('`+faultRun+`', 'carol', 'what is late?', '{"project":"SEEDA"}', $1, 'done') returning id::text`, GoingRunShapeWithSources-1)
	contentExec(t, database, `insert into going_run_steps (run_id, step, kind, body, note) values ('`+faultRun+`', 1, 'tool', '{}', '')`)
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	return keyCountConn(t, database)
}

// seedIssuesUnderTheirProject puts the issues of seedContentProjects into the project that their key begins with. Their own
// place is another one, which the count calls wrong.
func seedIssuesUnderTheirProject(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `create function by_their_key() returns trigger language plpgsql as $$ begin new.project_key := split_part(new.key, '-', 1); return new; end $$`)
	changeRow(t, database, `create trigger a_by_their_key before insert on issues for each row execute function by_their_key()`)
	contentExec(t, database, `insert into projects (key, name, default_assignee) values ('KEYCASE', 'the key of the issues', 'carol')`)
	seedContentProjects(t, database)
}

// moveIssuesToTheirProject does so for a database that seedContentCatalog has filled: it has each row of keyCountItems name an
// issue, and takes the keys from every other row, so the fill gives them again in each of its steps.
func moveIssuesToTheirProject(t *testing.T, database *Store) {
	t.Helper()
	contentExec(t, database, `insert into projects (key, name, default_assignee) values ('KEYCASE', 'the key of the issues', 'carol')`)
	for _, name := range stampedTables() {
		if _, stripped := rowSecurityStoredProtection(t, database, name); len(stripped) != 0 {
			storeWithoutKeys(t, database, `update public.`+name+` set `+strings.Join(stripped, " = null, ")+` = null`)
		}
	}
	storeWithoutKeys(t, database, `update issues set project_key = 'KEYCASE'`)
	changeRow(t, database, `delete from key_fills`)
	also := map[string]string{
		"near_copy_checks": ", outcome = 'passed', spec = null, reason = null",
		"related_checks":   ", source_artifact_id = null",
	}
	for name, item := range keyCountItems {
		statement := `update public.` + name + ` set ` + RowSecurityClasses[name].KeyColumn() + ` = 'KEYCASE'` + also[name]
		if item.issue != "key" {
			statement += `, ` + item.issue + ` = 'KEYCASE-1'`
		}
		storeWithoutKeys(t, database, statement)
	}
}

func faultCount(t *testing.T, conn *pgx.Conn, table string) KeyCount {
	t.Helper()
	count, err := testKeyCounter().Count(t.Context(), conn, table)
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

const copyLost = "the projects of a copy are lost"

type keyFault struct {
	name   string
	set    [][2]string
	strict bool
}

// faultsOf lists what a fault can do to a row's keys. strict marks one that leaves the row to fewer people, which the count
// names without calling it wrong.
func faultsOf(table RowSecurityTable, custom []RowSecurityColumn) []keyFault {
	home := func(project, owner, parties string) [][2]string {
		return [][2]string{{table.KeyColumn(), project}, {table.OwnerColumn(), owner}, {table.PartiesColumn(), parties}}
	}
	faults := []keyFault{
		{name: "in another project", set: home("'GAMMA'", "null", "null")},
		{name: "in another project, as if it had a source", set: append(home("'GAMMA'", "null", "null"), [2]string{"writer_decides", "false"})},
		{name: "in another project, as if it had a source that says so", set: append(home("'GAMMA'", "null", "null"), [2]string{"writer_decides", "false"}, [2]string{"writer_origin", "'parent'"})},
		{name: "in the project of an agent that no broker placed", set: home("'ALPHA'", "null", "null")},
		{name: "of its writer alone", set: home("null", "'person:carol'", "'{person:carol}'")},
		{name: "without project and owner", set: home("null", "null", "null")},
		{name: "of another owner", set: home("null", "'person:zed'", "'{person:zed}'")},
		{name: "one reader more", set: [][2]string{{table.PartiesColumn(), table.PartiesColumn() + " || '{person:zed}'"}}},
		{name: "its target is lost", set: [][2]string{{table.TargetColumn(), "'{}'"}, {"target_owner_required", "false"}, {"target_parties", "'{}'"}}},
		{name: "another target", set: [][2]string{{table.TargetColumn(), "'{GAMMA}'"}}},
		{name: "the target's owner no longer asked", set: [][2]string{{"target_owner_required", "false"}}},
		{name: "one reader more of the target", set: [][2]string{{"target_parties", "target_parties || '{person:zed}'"}}},
		{name: copyLost, set: [][2]string{{"copied_project_keys", "'{}'"}, {"copied_owner_required", "false"}, {"copied_parties", "'{}'"}}},
		{name: "its target is lost with the copy", set: [][2]string{{table.TargetColumn(), "'{}'"}, {"target_owner_required", "false"}, {"target_parties", "'{}'"}, {"copied_project_keys", "'{}'"}, {"copied_owner_required", "false"}, {"copied_parties", "'{}'"}}},
		{name: "its mark is lost", set: [][2]string{{table.TargetColumn(), "array_remove(" + table.TargetColumn() + ", '!')"}, {"copied_project_keys", "array_remove(copied_project_keys, '!')"}}},
		{name: "its own project in place of its mark", set: [][2]string{{table.TargetColumn(), "array_replace(" + table.TargetColumn() + ", '!', " + table.KeyColumn() + ")"}, {"copied_project_keys", "array_replace(copied_project_keys, '!', " + table.KeyColumn() + ")"}}},
		{name: "a second project too many", set: [][2]string{{table.TargetColumn(), table.TargetColumn() + " || '{GAMMA}'"}, {"copied_project_keys", "copied_project_keys || '{GAMMA}'"}}, strict: true},
	}
	for _, column := range custom {
		faults = append(faults, keyFault{name: "another " + column.Name, set: [][2]string{{column.Name, map[string]string{"text": "'GAMMA'", "text[]": "'{GAMMA}'", "boolean": "not " + column.Name}[column.Type]}}})
	}
	return faults
}

// faultsOfProject names the tables whose rows say by themselves which project they belong to: nothing in the database knows
// better, so a wrong project there is no fault that the count can find. A table that only forgets its sources is missing here.
var faultsOfProject = map[string][]string{
	"the row is the project itself": {"projects"},
	"the row is the project's own record, and its key is the project": {
		"legion_event_cursors", "legion_event_parts", "legion_fences", "legion_reads", "legion_settings",
		"project_access", "project_controllers", "project_privacy_acks", "project_privacy_preparations", "project_rank_orders", "project_role_holder_marks",
		"question_project_revisions", "spec_check_results", "spec_check_run_reads", "spec_sources",
	},
	"a repository's file gives the project its components, and a component's id says nothing outside its project": {
		"architecture_snapshots", "architecture_sources", "component_depends", "component_facts", "components",
	},
	"a foreign key holds the row in the project of its outage":                        {"core_outage_effects"},
	"the credential of a session's first use gives it its project, and is not stored": {"agent_sessions"},
}

// mayEscape says why the count cannot know that a fault of a row in the table is one, and answers nothing where it has to.
// standsAlone says that the row's only second project is the one that it stands in, or that nobody reads it, and closed that
// its second projects hold the mark for that.
func mayEscape(name string, table RowSecurityTable, fault keyFault, standsAlone, closed bool) string {
	if strings.HasPrefix(fault.name, "in ") {
		for reason, names := range faultsOfProject {
			if slices.Contains(names, name) {
				return reason
			}
		}
	}
	switch {
	case standsAlone && strings.Contains(fault.name, " lost"):
		return "what is lost protects nothing that the row's own project does not"
	case closed && fault.name == copyLost:
		return "the mark stands, so nobody reads the row, whatever it has copied"
	case fault.strict && !table.EachTarget:
		return "the row has no list of second projects"
	}
	return ""
}

const faultParts = 24

// TestTheKeyCountNoticesEachFaultPart1 and the parts after it put one fault after the other into one row of each counted
// table. A table that a release adds stands in KeyCountTables and gets its row here, so one whose wrong rows the count cannot
// see makes its part red by itself.
func TestTheKeyCountNoticesEachFaultPart1(t *testing.T)  { t.Parallel(); noticesEachFault(t, 1) }
func TestTheKeyCountNoticesEachFaultPart2(t *testing.T)  { t.Parallel(); noticesEachFault(t, 2) }
func TestTheKeyCountNoticesEachFaultPart3(t *testing.T)  { t.Parallel(); noticesEachFault(t, 3) }
func TestTheKeyCountNoticesEachFaultPart4(t *testing.T)  { t.Parallel(); noticesEachFault(t, 4) }
func TestTheKeyCountNoticesEachFaultPart5(t *testing.T)  { t.Parallel(); noticesEachFault(t, 5) }
func TestTheKeyCountNoticesEachFaultPart6(t *testing.T)  { t.Parallel(); noticesEachFault(t, 6) }
func TestTheKeyCountNoticesEachFaultPart7(t *testing.T)  { t.Parallel(); noticesEachFault(t, 7) }
func TestTheKeyCountNoticesEachFaultPart8(t *testing.T)  { t.Parallel(); noticesEachFault(t, 8) }
func TestTheKeyCountNoticesEachFaultPart9(t *testing.T)  { t.Parallel(); noticesEachFault(t, 9) }
func TestTheKeyCountNoticesEachFaultPart10(t *testing.T) { t.Parallel(); noticesEachFault(t, 10) }
func TestTheKeyCountNoticesEachFaultPart11(t *testing.T) { t.Parallel(); noticesEachFault(t, 11) }
func TestTheKeyCountNoticesEachFaultPart12(t *testing.T) { t.Parallel(); noticesEachFault(t, 12) }
func TestTheKeyCountNoticesEachFaultPart13(t *testing.T) { t.Parallel(); noticesEachFault(t, 13) }
func TestTheKeyCountNoticesEachFaultPart14(t *testing.T) { t.Parallel(); noticesEachFault(t, 14) }
func TestTheKeyCountNoticesEachFaultPart15(t *testing.T) { t.Parallel(); noticesEachFault(t, 15) }
func TestTheKeyCountNoticesEachFaultPart16(t *testing.T) { t.Parallel(); noticesEachFault(t, 16) }
func TestTheKeyCountNoticesEachFaultPart17(t *testing.T) { t.Parallel(); noticesEachFault(t, 17) }
func TestTheKeyCountNoticesEachFaultPart18(t *testing.T) { t.Parallel(); noticesEachFault(t, 18) }
func TestTheKeyCountNoticesEachFaultPart19(t *testing.T) { t.Parallel(); noticesEachFault(t, 19) }
func TestTheKeyCountNoticesEachFaultPart20(t *testing.T) { t.Parallel(); noticesEachFault(t, 20) }
func TestTheKeyCountNoticesEachFaultPart21(t *testing.T) { t.Parallel(); noticesEachFault(t, 21) }
func TestTheKeyCountNoticesEachFaultPart22(t *testing.T) { t.Parallel(); noticesEachFault(t, 22) }
func TestTheKeyCountNoticesEachFaultPart23(t *testing.T) { t.Parallel(); noticesEachFault(t, 23) }
func TestTheKeyCountNoticesEachFaultPart24(t *testing.T) { t.Parallel(); noticesEachFault(t, 24) }

func TestTheListOfProjectsThatOnlyTheRowKnowsNamesCountedTables(t *testing.T) {
	t.Parallel()
	for reason, names := range faultsOfProject {
		for _, name := range names {
			if table := RowSecurityClasses[name]; !slices.Contains(KeyCountTables(), name) || len(table.Parents) != 0 || table.Writer {
				t.Errorf("%s is not counted, or has a source by now, so %q does not excuse it", name, reason)
			}
		}
	}
}

func noticesEachFault(t *testing.T, part int) {
	t.Helper()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	tables, tried, noticed := 0, 0, 0
	for index, name := range KeyCountTables() {
		if index%faultParts != part-1 {
			continue
		}
		tables++
		table, before := RowSecurityClasses[name], faultCount(t, conn, name)
		if before.Rows == 0 {
			t.Errorf("%s has no row, so nothing shows that the count judges it: give it one in seedFaultRows", name)
		}
		if before.Wrong() || before.Strict != 0 {
			t.Errorf("%s: its right rows count as wrong or strict: %s, %d strict, such as %v", name, before.Found(), before.Strict, before.Some)
		}
		rows, err := conn.Query(t.Context(), `select attname::text from pg_attribute where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped`, name)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, fault := range faultsOf(table, table.CustomKeyColumns) {
			var sets, differ []string
			for _, set := range fault.set {
				if set[0] != "" && slices.Contains(columns, set[0]) {
					sets, differ = append(sets, set[0]+" = "+set[1]), append(differ, set[0]+" is distinct from "+set[1])
				}
			}
			if len(sets) == 0 {
				continue
			}
			for _, place := range readPlaces(t, conn, name) {
				tx, err := conn.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica; alter table public.`+name+` drop constraint if exists `+name+`_row_security_key_check`); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				standsAlone, closed := false, false
				if table.EachTarget {
					if err := tx.QueryRow(t.Context(), `select (`+table.KeyColumn()+` = '!' or coalesce(target_project_keys, '{}') <@ array[`+table.KeyColumn()+`]) and target_owner_required is not true, coalesce('!' = any(target_project_keys), false) from public.`+name+` where ctid = '`+place+`'`).Scan(&standsAlone, &closed); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
				}
				tag, err := tx.Exec(t.Context(), `update public.`+name+` set `+strings.Join(sets, ", ")+` where ctid = '`+place+`' and (`+strings.Join(differ, " or ")+`)`)
				// A fault that the database refuses, or that changes nothing in this row, is none.
				if err == nil && tag.RowsAffected() != 0 {
					tried++
					after, reason := faultCount(t, conn, name), mayEscape(name, table, fault, standsAlone, closed)
					rows := func(count KeyCount) int64 {
						return count.Unfinished + count.Differs + count.Elsewhere + count.Astray + count.Open
					}
					shown := rows(after) > rows(before)
					if shown && len(after.Some) == 0 {
						t.Errorf("%s %s: the count says %s and shows no row", name, fault.name, after.Found())
					}
					seen := shown || after.Behind > before.Behind
					if fault.strict && !seen {
						seen = after.Strict > before.Strict
					}
					if !seen && reason == "" && fault.name == copyLost && keepsItsTargets(t, tx, name) {
						reason = "its source stands, so the next write of the row gives it the same second projects"
					}
					switch {
					case seen:
						noticed++
					case reason == "":
						t.Errorf("%s %s, and the count says nothing of it: %s", name, fault.name, faultRow(t, conn, name, place))
					}
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Logf("%d faults in %d tables, %d noticed, %d that the count cannot know", tried, tables, noticed, tried-noticed)
}

// keepsItsTargets writes the row that tx has changed once more, with its triggers, and says whether its second projects stay.
func keepsItsTargets(t *testing.T, tx pgx.Tx, table string) (kept bool) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `create temporary table targets_before on commit drop as select target_project_keys from public.`+table+` where xmin = pg_current_xact_id()::xid`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `set local session_replication_role = origin; update public.`+table+` set target_project_keys = target_project_keys where xmin = pg_current_xact_id()::xid`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select (select array_agg(key order by key) from targets_before, unnest(target_project_keys) key)
		is not distinct from (select array_agg(key order by key) from public.`+table+` t, unnest(t.target_project_keys) key where t.xmin = pg_current_xact_id()::xid)`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	return kept
}

func readPlaces(t *testing.T, conn *pgx.Conn, table string) []string {
	t.Helper()
	rows, err := conn.Query(t.Context(), `select ctid::text from public.`+table+` order by tableoid, ctid limit 20`)
	if err != nil {
		t.Fatal(err)
	}
	places, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return places
}

func faultRow(t *testing.T, conn *pgx.Conn, table, place string) (row string) {
	t.Helper()
	// The fault has moved the row, so this shows the newest one of the table.
	if err := conn.QueryRow(t.Context(), `select left((select jsonb_object_agg(key, value) from jsonb_each(jsonb_strip_nulls(to_jsonb(t)))
		where key ~ '^(writer|recipient|copied|target|owner|parties|subject_project|project|maker|filter|type|kind|id|body)')::text, 900) from public.`+table+` t where t.xmin = pg_current_xact_id()::xid limit 1`).Scan(&row); err != nil {
		return fmt.Sprintf("the row that stood at %s (%v)", place, err)
	}
	return row
}

// TestAnOlderVersionExcusesOnlyWhatWasMadeFromIt: a file in an agent's conversation follows its newest version, so a row made
// from an older one may stay behind. Nothing beside such a row may.
func TestAnOlderVersionExcusesOnlyWhatWasMadeFromIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	for table, want := range map[string]int64{"artifacts": 0, "comments": 0, "doc_updates": 1, "comment_deliveries": 1} {
		if count := faultCount(t, conn, table); count.Wrong() || count.Follows != want {
			t.Errorf("%s: %s and %d of an older version of the file, want none wrong and %d", table, count.Found(), count.Follows, want)
		}
	}
	const older = " = 'SEEDA', owner = null, parties = null"
	for _, c := range []struct{ name, table, change, shows string }{
		{"the file in its older version's project", "artifacts", "subject_project" + older + " where id = '" + faultFile + "'", ""},
		{"the file of another owner", "artifacts", "subject_project = null, owner = 'person:zed', parties = '{person:zed}' where id = '" + faultFile + "'", ""},
		{"a comment on the file in its older version's project", "comments", "project_key" + older + " where id = '" + faultComment + "'", ""},
		{"an update after the newer version in the older one's project", "doc_updates", "project_key" + older + " where artifact_id = '" + faultFile + "' and version = 2", "artifact_id = '" + faultFile + "' and version = '2'"},
		{"an update of the older version in a project of none", "doc_updates", "project_key = 'GAMMA' where artifact_id = '" + faultFile + "' and version = 1", "artifact_id = '" + faultFile + "' and version = '1'"},
		{"an update of the older version of another owner", "doc_updates", "project_key = null, owner = 'person:zed', parties = '{person:zed}' where artifact_id = '" + faultFile + "' and version = 1", "artifact_id = '" + faultFile + "' and version = '1'"},
		{"an attempt after the newer version in the older one's project", "comment_deliveries", "project_key" + older + " where attempt = 2 and comment_id = '" + faultComment + "'", "comment_id = '" + faultComment + "' and target = 'session:host' and attempt = '2'"},
		{"an update of a project's document in another project", "doc_updates", "project_key = 'BETA' where artifact_id = '" + faultPlain + "'", "artifact_id = '" + faultPlain + "' and version = '1'"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := faultCount(t, conn, c.table)
			tx, err := conn.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				t.Fatal(err)
			}
			if tag, err := tx.Exec(t.Context(), `update public.`+c.table+` set `+c.change); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%d rows changed (%v), want one", tag.RowsAffected(), err)
			}
			after := faultCount(t, conn, c.table)
			if !after.Wrong() || after.Follows > before.Follows {
				t.Errorf("the count says %s and %d of an older version, want it wrong and no more than %d of those", after.Found(), after.Follows, before.Follows)
			}
			if c.shows != "" && !slices.Equal(after.Some, []string{c.shows}) {
				t.Errorf("the count shows the rows %q, want %q", after.Some, c.shows)
			}
		})
	}
}

// TestTheKeyCountLeavesTheRoomOfARemovedDocument: the row of a room stays after its document has gone, with the project that
// the document had. The controls are a room whose document still stands, and one that only says that it has gone.
func TestTheKeyCountLeavesTheRoomOfARemovedDocument(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	beginKeyFills(t, database)
	conn := keyCountConn(t, database)
	differs := func(when string, want int64) {
		t.Helper()
		if count := faultCount(t, conn, documentRoomState); count.Rows != 1 || count.Differs != want || count.Wrong() != (want != 0) {
			t.Errorf("%s: %d rows, and the count says %s, want one row and %d with other keys", when, count.Rows, count.Found(), want)
		}
	}
	contentExec(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ('`+faultPlain+`', 'SEEDA', 'plan', 'plan.md', 'doc', '{"kind":"user","id":"carol"}')`)
	contentExec(t, database, `insert into doc_room_state (artifact_id, removed, removed_at) values ('`+faultPlain+`', true, now())`)
	differs("while the document stands", 0)
	storeWithoutKeys(t, database, `update doc_room_state set project_key = 'GAMMA'`)
	differs("control: in another project than its document", 1)
	storeWithoutKeys(t, database, `update doc_room_state set project_key = 'SEEDA'`)
	contentExec(t, database, `delete from artifacts where id = '`+faultPlain+`'`)
	differs("once the document has gone", 0)
	storeWithoutKeys(t, database, `update doc_room_state set removed = false, removed_at = null`)
	differs("control: a room that does not say that its document has gone", 1)
}

// TestNobodySavesARowWithoutKeysDuringTheRepair: a save that comes between the two steps waits for the block and then
// stores its keys. The control takes the trigger off by itself, and a save beside that stores a row without them.
func TestNobodySavesARowWithoutKeysDuringTheRepair(t *testing.T) {
	t.Parallel()
	const pause, attempt = 20270101, `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('` + faultComment + `', 'session:host', $1, 'btw', 'sent')`
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	keys := func(number int) (project string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, 'none') from comment_deliveries where comment_id = $1 and attempt = $2`, faultComment, number).Scan(&project); err != nil {
			t.Fatal(err)
		}
		return project
	}
	waiting := func(lock string) func() bool {
		return func() bool {
			var waits bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and wait_event = $1)`, lock).Scan(&waits); err != nil {
				t.Fatal(err)
			}
			return waits
		}
	}
	storeWithoutKeys(t, database, `update comment_deliveries set project_key = 'GAMMA' where comment_id = '`+faultComment+`' and attempt = 2`)
	holder, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(t.Context(), `select pg_advisory_lock($1)`, pause); err != nil {
		t.Fatal(err)
	}
	repair := strings.Replace(KeyRepair("comment_deliveries", []string{"attempt = '2'"}), "set constraints all immediate; ", fmt.Sprintf("set constraints all immediate; set local lock_timeout = 0; perform pg_advisory_xact_lock(%d); ", pause), 1)
	repaired, saved := make(chan error, 1), make(chan error, 1)
	go func() { repaired <- runScript(t.Context(), database, repair) }()
	testwait.Eventually(t, "the repair to stand between its steps", waiting("advisory"))
	go func() {
		_, err := database.Pool.Exec(t.Context(), attempt, 3)
		saved <- err
	}()
	testwait.Eventually(t, "the other save to wait for the repair", waiting("relation"))
	if _, err := holder.Exec(t.Context(), `select pg_advisory_unlock($1)`, pause); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the end of the repair", repaired); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the end of the other save", saved); err != nil {
		t.Fatal(err)
	}
	if repaired, other := keys(2), keys(3); repaired != "BETA" || other != "BETA" {
		t.Errorf("after the repair the row stands in %s and the one saved beside it in %s, want both in BETA", repaired, other)
	}
	if count := faultCount(t, conn, "comment_deliveries"); count.Wrong() {
		t.Errorf("after the repair the count says %s, want nothing wrong", count.Found())
	}
	changeRow(t, database, `alter table comment_deliveries disable trigger zz_row_security_stamp`)
	if _, err := database.Pool.Exec(t.Context(), attempt, 4); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `alter table comment_deliveries enable trigger zz_row_security_stamp`)
	if project := keys(4); project != "none" {
		t.Errorf("control: a save beside a trigger that is off for everybody stands in %s, want no keys", project)
	}
}

// hostileBlock begins the id of a block that ends a statement framed in $$, and a literal whose quotes are not doubled, and
// then runs a statement of its own. Whoever writes a document chooses the ids of its blocks.
const hostileBlock = `$$; drop table untouched; -- ''; drop table untouched; -- `

const repairParts = 8

// TestThePrintedRepairPutsEachTableRightPart1 and the parts after it: the count prints the repair for the rows that it shows,
// and an operator runs that text. Each round plants a fault in every row of a table, with hostileBlock in the id of each
// block, and repairs what the count shows until it shows nothing more. The checks stand, and each refuses a row that a repair
// would leave without keys for a moment.
func TestThePrintedRepairPutsEachTableRightPart1(t *testing.T) { t.Parallel(); repairsEachTable(t, 1) }
func TestThePrintedRepairPutsEachTableRightPart2(t *testing.T) { t.Parallel(); repairsEachTable(t, 2) }
func TestThePrintedRepairPutsEachTableRightPart3(t *testing.T) { t.Parallel(); repairsEachTable(t, 3) }
func TestThePrintedRepairPutsEachTableRightPart4(t *testing.T) { t.Parallel(); repairsEachTable(t, 4) }
func TestThePrintedRepairPutsEachTableRightPart5(t *testing.T) { t.Parallel(); repairsEachTable(t, 5) }
func TestThePrintedRepairPutsEachTableRightPart6(t *testing.T) { t.Parallel(); repairsEachTable(t, 6) }
func TestThePrintedRepairPutsEachTableRightPart7(t *testing.T) { t.Parallel(); repairsEachTable(t, 7) }
func TestThePrintedRepairPutsEachTableRightPart8(t *testing.T) { t.Parallel(); repairsEachTable(t, 8) }

func repairsEachTable(t *testing.T, part int) {
	t.Helper()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	addEveryKeyCheck(t, conn)
	changeRow(t, database, `create table untouched ()`)
	var blocks []string
	if err := conn.QueryRow(t.Context(), `select array_agg(distinct i.indrelid::regclass::text) from pg_index i join pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey) where i.indisprimary and a.attname = 'block_id'`).Scan(&blocks); err != nil {
		t.Fatal(err)
	}
	hostile := 0
	repaired := func(name, fault string) {
		t.Helper()
		count := faultCount(t, conn, name)
		if !count.Wrong() {
			t.Errorf("%s %s: the count says %s, want something wrong", name, fault, count.Found())
		}
		for range 12 {
			if len(count.Some) == 0 {
				break
			}
			if strings.Contains(strings.Join(count.Some, " "), "drop table untouched") {
				hostile++
			}
			if err := runScript(t.Context(), database, KeyRepair(name, count.Some)); err != nil {
				t.Errorf("%s %s: %s: %v", name, fault, KeyRepair(name, count.Some), err)
				return
			}
			count = faultCount(t, conn, name)
		}
		if !keyCheckOf(t, conn, name).Validated {
			t.Errorf("%s %s: after the printed repair the check of the table is not validated, want it untouched", name, fault)
		}
		if count.Wrong() {
			t.Errorf("%s %s: after the printed repair the count says %s, want nothing wrong: %v, as %s", name, fault, count.Found(), count.Some, lastRow(t, conn, name, count.Some))
		}
	}
	tables := 0
	for index, name := range KeyCountTables() {
		if index%repairParts != part-1 {
			continue
		}
		table := RowSecurityClasses[name]
		if KeyRepair(name, []string{"true"}) == "" {
			known := slices.ContainsFunc(slices.Collect(maps.Values(faultsOfProject)), func(names []string) bool { return slices.Contains(names, name) })
			if !known {
				t.Errorf("the count prints no repair for %s, and nothing says that its rows alone know their project", name)
			}
			continue
		}
		tables++
		if name == "issues" {
			contentExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('BETA-77', 'ALPHA', 77, 'under another project', '{"kind":"user","id":"alice"}', 'd')`)
			repaired(name, "under another project")
			continue
		}
		var home []string
		for _, column := range RowSecurityColumns(RowSecurityClasses, name) {
			switch column.Name {
			case table.KeyColumn(), "maker_project_key":
				home = append(home, column.Name+" = 'GAMMA'")
			case table.OwnerColumn(), table.PartiesColumn():
				home = append(home, column.Name+" = null")
			}
		}
		if slices.Contains(blocks, name) {
			home = append(home, "block_id = '"+hostileBlock+"' || block_id")
			if name == "ask_blocks" {
				home = append(home, "node_id = 'ask/' || ask_id || '#"+hostileBlock+"' || block_id")
			}
		}
		storeWithoutKeys(t, database, `update public.`+name+` set `+strings.Join(home, ", "))
		repaired(name, "in another project")
		if !table.EachTarget {
			continue
		}
		storeWithoutKeys(t, database, `update public.`+name+` set target_project_keys = '{}', target_owner_required = false, target_parties = '{}', copied_project_keys = '{}', copied_owner_required = false, copied_parties = '{}'`)
		if count := faultCount(t, conn, name); count.Wrong() {
			repaired(name, "without its second projects")
		}
	}
	contentWant(t, database, `select (to_regclass('public.untouched') is not null)::text`, "true")
	t.Logf("a repair for %d tables, %d of them with a hostile block", tables, hostile)
}

func lastRow(t *testing.T, conn *pgx.Conn, table string, which []string) (row string) {
	t.Helper()
	if len(which) == 0 {
		return "no row"
	}
	if err := conn.QueryRow(t.Context(), `select left((select jsonb_object_agg(key, value) from jsonb_each(jsonb_strip_nulls(to_jsonb(t)))
		where key ~ '^(writer|recipient|copied|target|owner|parties|subject_project|project|maker|filter|direct|type|kind|id|author|actor)')::text, 1200) from public.`+table+` t where `+which[0]+` limit 1`).Scan(&row); err != nil {
		return err.Error()
	}
	return row
}

// TestTheKeyCountLeavesARowThatKeepsWhatItsSourceHeldThen: each source gets a second project or its project only after the
// row was written, and the row rightly stays as it was. Each control is the same row with another fault.
func TestTheKeyCountLeavesARowThatKeepsWhatItsSourceHeldThen(t *testing.T) {
	t.Parallel()
	const comment, run, request = "9f000000-0000-4000-8000-000000000001", "96000000-0000-4000-8000-000000000002", "96000000-0000-4000-8000-000000000001"
	check := func(t *testing.T, conn *pgx.Conn, when string, rows int64, tables ...string) {
		t.Helper()
		for _, table := range tables {
			if count := faultCount(t, conn, table); count.Wrong() || count.Strict != 0 || count.Rows != rows {
				t.Errorf("%s, %s: %d rows, %s and %d stricter, want %d rows and nothing of that: %v", when, table, count.Rows, count.Found(), count.Strict, rows, count.Some)
			}
		}
	}
	wrong := func(t *testing.T, database *Store, conn *pgx.Conn, table, change string) {
		t.Helper()
		storeWithoutKeys(t, database, `update public.`+table+` set `+change)
		if count := faultCount(t, conn, table); !count.Wrong() {
			t.Errorf("control: %s set %s, and the count says %s", table, change, count.Found())
		}
	}
	t.Run("a receipt from before the attempt's error", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		seedContentProjects(t, database)
		fillClock(t, database)
		const receipt = `insert into events (type, issue_key, seq, actor, payload, notify) values ('comment.delivery', 'KEYCASE-1', `
		for _, statement := range []string{
			`insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('the writer', 'SEEDB', true, '{SEEDB}')`,
			`insert into comments (id, issue_key, author, body) values ('` + comment + `', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Can this ship?')`,
			`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ('` + comment + `', 'role:tester', 1, 'steer', 'the addressee', 'sent')`,
			receipt + `3000, '{"kind":"session","id":"the writer"}', '{"comment_id":"` + comment + `","target":"role:tester","attempt":1,"state":"sent"}', false)`,
			`update comment_deliveries set state = 'failed', error = 'No active model', error_author = '{"kind":"session","id":"the writer"}'`,
			receipt + `3001, '{"kind":"session","id":"the writer"}', '{"comment_id":"` + comment + `","target":"role:tester","attempt":1,"state":"failed","error":"No active model"}', false)`,
		} {
			contentExec(t, database, statement)
		}
		contentWant(t, database, `select string_agg(copied_project_keys::text, ' ' order by seq) from events where type = 'comment.delivery'`, "{} {SEEDB}")
		conn := keyCountConn(t, database)
		if count := faultCount(t, conn, "events"); count.Wrong() {
			t.Errorf("the receipts of an attempt that failed later: %s, want nothing wrong: %v", count.Found(), count.Some)
		}
		wrong(t, database, conn, "events", `target_project_keys = '{}', copied_project_keys = '{}' where seq = 3001`)
	})
	t.Run("a search and a run from before their project", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values ('SEEN', 'Seen', 'carol', 'public')`)
		contentExec(t, database, `insert into key_fills (table_name, started_at) select name, now() from unnest($1::text[]) name on conflict (table_name) do update set started_at = excluded.started_at`, KeyCountTables())
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if err := SetViewer(t.Context(), tx, Viewer{Person: "carol", Open: true, Sees: []string{"SEEN"}}); err != nil {
				return err
			}
			for _, statement := range []string{
				`insert into going_requests (id, author, project, words, ends_at) values ('` + request + `', '{"kind":"user","id":"carol"}', 'LATER', 'What is next?', now() + interval '1 hour')`,
				`insert into going_runs (id, author_login, words, context, conversation_id, level, mode, state, shape) values ('` + run + `', 'carol', 'What is next?', '{"project":"LATER"}', '` + run + `', 'standard', 'ask', 'queued', 1)`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return facts.Follow(t.Context(), tx)
		}); err != nil {
			t.Fatal(err)
		}
		contentExec(t, database, searchForFaults, "user", "carol", "LATER-12", `{"project_count":1}`, "issue-key")
		conn := keyCountConn(t, database)
		check(t, conn, "while the project is not there", 1, "going_requests", "going_runs", "search_records")
		changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values ('LATER', 'Later', 'dave', 'private')`)
		check(t, conn, "once the project is there", 1, "going_requests", "going_runs", "search_records")
		contentExec(t, database, strings.Replace(searchForFaults, "'2026-01-02'", "now() + interval '1 minute'", 1), "user", "carol", "LATER-12", `{"project_count":1}`, "issue-key")
		contentWant(t, database, `select string_agg(filter_project_keys::text, ' ' order by searched_at) from search_records`, "{} {LATER}")
		check(t, conn, "beside a search after it", 2, "search_records")
		wrong(t, database, conn, "search_records", `filter_project_keys = '{}' where searched_at > '2026-02-01'`)
		wrong(t, database, conn, "going_runs", `project_key = 'SEEN', owner = null, parties = null`)
	})
}

const searchForFaults = `insert into search_records
	(id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit,
	page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
	values (gen_random_uuid(), '2026-01-02', '/api/v2/search-results', $1, $2, 'client', $3, false, $4::jsonb, true, 10, 0, 1, false, $5, '{}', '{}', '[]', 12, 'ok', 'pipeline')`

// TestTheKeyCountNoticesARowThatOpensMoreThanItsSource: each of these rows looks like one that the count leaves in peace.
func TestTheKeyCountNoticesARowThatOpensMoreThanItsSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	contentExec(t, database, searchForFaults, "session", "never-recorded", "needle", `{"projects":["ALPHA"],"project_count":1}`, "shape")
	contentExec(t, database, `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery) values ('carol', 'upload', 'digest', 'POST', '/api/v2/artifacts', jsonb_build_object('artifact_id', '`+faultFile+`', 'version', 1))`)
	for _, c := range []struct{ name, table, change string }{
		{"a step of a run that noted no sources, without its mark", "going_run_steps", `going_run_steps set target_project_keys = '{SEEDA}', copied_project_keys = '{}' where run_id = '` + faultRun + `'`},
		{"a source that is not there, in the request's own project", "going_request_sources", `going_request_sources set target_project_keys = '{SEEDA}', copied_project_keys = '{SEEDA}' where request_id = '` + faultRequest + `'`},
		{"a search of an agent without a record", "search_records", `search_records set maker_project_key = null where caller_id = 'never-recorded'`},
		{"a request for a file's first version in the project of its second", "request_keys", `request_keys set subject_project = 'BETA', owner = null, parties = null where idempotency_key = 'upload'`},
		{"an issue's fold in another project", "issue_folds", `issue_folds set project_key = 'GAMMA' where key = 'KEYCASE-1'`},
	} {
		if count := faultCount(t, conn, c.table); count.Wrong() {
			t.Errorf("%s: before the fault the count says %s: %v", c.name, count.Found(), count.Some)
		}
		storeWithoutKeys(t, database, `alter table public.`+c.table+` drop constraint if exists `+c.table+`_row_security_key_check; update public.`+c.change)
		if count := faultCount(t, conn, c.table); !count.Wrong() {
			t.Errorf("%s: the count says %s, %d stricter and %d of an older version, want it wrong", c.name, count.Found(), count.Strict, count.Follows)
		}
	}
}

// TestTheKeyCountComparesARowWithTheItemThatItNames: where nobody else could say what is right. A row that names no issue, and
// one about a file in an agent's conversation, stay out of the comparison.
func TestTheKeyCountComparesARowWithTheItemThatItNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	for _, c := range []struct {
		name, table, change string
		astray              int64
	}{
		{"a search beside a document, in the document's project", "related_checks", `related_checks set source_issue_key = null, source_artifact_id = '` + faultPlain + `', project_key = 'SEEDA'`, 0},
		{"a search beside a document, in another project", "related_checks", `related_checks set project_key = 'GAMMA'`, 1},
		{"a search beside a file in an agent's conversation", "related_checks", `related_checks set source_artifact_id = '` + faultFile + `'`, 0},
		{"a check before an issue that was made, in another project", "near_copy_checks", `near_copy_checks set project_key = 'GAMMA'`, 1},
		{"a check before an issue that was refused", "near_copy_checks", `near_copy_checks set outcome = 'refused', spec = 'words', issue_key = null`, 0},
		{"an issue whose key names no project", "issues", "", 1},
	} {
		if c.table == "issues" {
			contentExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('GHOST-77', 'ALPHA', 77, 'under no project', '{"kind":"user","id":"alice"}', 'd')`)
		} else {
			storeWithoutKeys(t, database, `update public.`+c.change)
		}
		if count := faultCount(t, conn, c.table); count.Astray != c.astray || count.Wrong() != (c.astray != 0) {
			t.Errorf("%s: the count says %s, want %d in another project: %v", c.name, count.Found(), c.astray, count.Some)
		}
	}
}

// TestTheKeyCountShowsASearchThatNothingCanJudge: a search of an agent without a project is right while the agent has none.
// Once it has one, nothing tells whether that came before the search, so the row is shown and not called right or wrong.
func TestTheKeyCountShowsASearchThatNothingCanJudge(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	contentExec(t, database, `insert into agent_sessions (id, target_project_keys) values ('placed-later', '{}')`)
	contentExec(t, database, searchForFaults, "session", "placed-later", "needle", `{"projects":["ALPHA"],"project_count":1}`, "shape")
	contentWant(t, database, `select coalesce(maker_project_key, 'none') from search_records where caller_id = 'placed-later'`, "none")
	unsure := func(when string, want int64) {
		t.Helper()
		if count := faultCount(t, conn, "search_records"); count.Wrong() || count.Unsure != want || int64(len(count.SomeOpen)) != want {
			t.Errorf("%s: the count says %s and is unsure of %d, shown as %v, want nothing wrong and %d", when, count.Found(), count.Unsure, count.SomeOpen, want)
		}
	}
	unsure("while the agent has no project", 0)
	contentExec(t, database, `update agent_sessions set project_key = 'SEEDA', placed_by_broker = true where id = 'placed-later'`)
	unsure("once it has one", 1)
	contentExec(t, database, `update search_records set maker_project_key = 'SEEDA' where caller_id = 'placed-later'`)
	contentWant(t, database, `select maker_project_key from search_records where caller_id = 'placed-later'`, "SEEDA")
	unsure("once a person has named the agent's project", 0)
}
