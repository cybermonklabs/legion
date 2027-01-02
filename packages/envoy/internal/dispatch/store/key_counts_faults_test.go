//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	faultFile    = "9b000000-0000-4000-8000-000000000001"
	faultComment = "9b000000-0000-4000-8000-000000000002"
	faultHidden  = "9b000000-0000-4000-8000-000000000003"
	faultQuoting = "9b000000-0000-4000-8000-000000000004"
	faultPlain   = "9b000000-0000-4000-8000-000000000005"
)

// seedFaultRows gives each counted table a row with right keys. Beside those it writes posts for each way in which a writer
// places one, copies of a post that quotes another project, and a file in an agent's conversation whose second version moves it
// from SEEDA to BETA, with a row made from each version.
func seedFaultRows(t *testing.T, database *Store) *pgx.Conn {
	t.Helper()
	const carol, host = `{"kind":"user","id":"carol"}`, `{"kind":"session","id":"host"}`
	tables := KeyCountTables()
	seedContentProjects(t, database)
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('host', 'SEEDA', true, '{SEEDA}'), ('alone', 'ALPHA', false, '{ALPHA}')`)
	seedContentCatalog(t, database, tables)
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
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	return keyCountConn(t, database)
}

func faultCount(t *testing.T, conn *pgx.Conn, table string) KeyCount {
	t.Helper()
	count, err := testKeyCounter().Count(t.Context(), conn, table)
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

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
		{name: "the projects of a copy are lost", set: [][2]string{{"copied_project_keys", "'{}'"}, {"copied_owner_required", "false"}, {"copied_parties", "'{}'"}}},
		{name: "its target is lost with the copy", set: [][2]string{{table.TargetColumn(), "'{}'"}, {"target_owner_required", "false"}, {"target_parties", "'{}'"}, {"copied_project_keys", "'{}'"}, {"copied_owner_required", "false"}, {"copied_parties", "'{}'"}}},
		{name: "a second project too many", set: [][2]string{{table.TargetColumn(), table.TargetColumn() + " || '{GAMMA}'"}, {"copied_project_keys", "copied_project_keys || '{GAMMA}'"}}, strict: true},
	}
	for _, column := range custom {
		faults = append(faults, keyFault{name: "another " + column.Name, set: [][2]string{{column.Name, map[string]string{"text": "'GAMMA'", "text[]": "'{GAMMA}'", "boolean": "not " + column.Name}[column.Type]}}})
	}
	return faults
}

// mayEscape says why the count cannot know that a fault of a row in the table is one, and answers nothing where it has to.
// standsAlone says that the row's only second project is the one that it stands in, or that nobody reads it.
func mayEscape(name string, table RowSecurityTable, fault keyFault, standsAlone bool) string {
	homes := strings.HasPrefix(fault.name, "in ")
	switch {
	case homes && len(table.Parents) == 0 && !table.Writer && len(table.CustomKeyColumns) == 0:
		return "the row itself says which project it belongs to, so nothing else knows better"
	case standsAlone && strings.Contains(fault.name, " lost"):
		return "what is lost protects nothing that the row's own project does not"
	case fault.strict && !table.EachTarget:
		return "the row has no list of second projects"
	}
	return keyFaultsUnseen[name+": "+fault.name]
}

var keyFaultsUnseen = map[string]string{}

// TestTheKeyCountNoticesEachFault puts one fault after the other into one row of each counted table. A table that a release adds
// stands in KeyCountTables and gets its row here, so one whose wrong rows the count cannot see makes this red by itself.
func TestTheKeyCountNoticesEachFault(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	used := map[string]bool{}
	tried, noticed := 0, 0
	for _, name := range KeyCountTables() {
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
				standsAlone := false
				if table.EachTarget {
					if err := tx.QueryRow(t.Context(), `select (`+table.KeyColumn()+` = '!' or coalesce(target_project_keys, '{}') <@ array[`+table.KeyColumn()+`]) and target_owner_required is not true from public.`+name+` where ctid = '`+place+`'`).Scan(&standsAlone); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
				}
				tag, err := tx.Exec(t.Context(), `update public.`+name+` set `+strings.Join(sets, ", ")+` where ctid = '`+place+`' and (`+strings.Join(differ, " or ")+`)`)
				// A fault that the database refuses, or that changes nothing in this row, is none.
				if err == nil && tag.RowsAffected() != 0 {
					tried++
					after, reason := faultCount(t, conn, name), mayEscape(name, table, fault, standsAlone)
					seen := after.Unfinished+after.Differs+after.Elsewhere+after.Astray+after.Open+after.Behind > before.Unfinished+before.Differs+before.Elsewhere+before.Astray+before.Open+before.Behind
					if fault.strict && !seen {
						seen = after.Strict > before.Strict
					}
					switch {
					case seen:
						noticed++
					case reason == "":
						t.Errorf("%s %s, and the count says nothing of it: %s", name, fault.name, faultRow(t, conn, name, place))
					default:
						used[name+": "+fault.name] = true
					}
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for _, known := range slices.Sorted(maps.Keys(keyFaultsUnseen)) {
		if !used[known] {
			t.Errorf("the count notices this by now, so it does not belong on the list of what it cannot see: %s", known)
		}
	}
	t.Logf("%d faults in %d tables, %d noticed, %d that the count cannot know", tried, len(KeyCountTables()), noticed, tried-noticed)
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
		{"an update after the newer version in the older one's project", "doc_updates", "project_key" + older + " where artifact_id = '" + faultFile + "' and version = 2", "artifact_id " + faultFile + ", version 2"},
		{"an update of the older version in a project of none", "doc_updates", "project_key = 'GAMMA' where artifact_id = '" + faultFile + "' and version = 1", "artifact_id " + faultFile + ", version 1"},
		{"an update of the older version of another owner", "doc_updates", "project_key = null, owner = 'person:zed', parties = '{person:zed}' where artifact_id = '" + faultFile + "' and version = 1", "artifact_id " + faultFile + ", version 1"},
		{"an attempt after the newer version in the older one's project", "comment_deliveries", "project_key" + older + " where attempt = 2 and comment_id = '" + faultComment + "'", "comment_id " + faultComment + ", target session:host, attempt 2"},
		{"an update of a project's document in another project", "doc_updates", "project_key = 'BETA' where artifact_id = '" + faultPlain + "'", "artifact_id " + faultPlain + ", version 1"},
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

// guidesRepair is the block with which the guide puts the rows where of a table right. The trigger keeps the keys that a row
// has, so the block takes them away with the trigger off, and a second update has it read the source. It is one block because
// the lock of its first statement keeps every other writer waiting until it has ended, when the trigger is on again.
func guidesRepair(name, where string) string {
	table := RowSecurityClasses[name]
	key, none := table.KeyColumn(), "'!'"
	if table.Class == RowSecurityServer {
		none = "null"
	}
	none = key + " = " + none + ", owner = null, parties = null"
	if table.HasTargets() {
		none += ", copied_project_keys = null, copied_owner_required = null, copied_parties = null"
	}
	return `do $$ begin
  perform set_config('lock_timeout', '2s', true);
  alter table ` + name + ` disable trigger zz_row_security_stamp;
  update ` + name + ` set ` + none + ` where ` + where + `;
  set constraints all immediate;
  alter table ` + name + ` enable trigger zz_row_security_stamp;
  update ` + name + ` set ` + key + ` = ` + key + ` where ` + where + `;
end $$`
}

// TestNobodySavesARowWithoutKeysDuringTheGuidesRepair: a save that comes between the two steps waits for the block and then
// stores its keys. The control takes the trigger off by itself, and a save beside that stores a row without them.
func TestNobodySavesARowWithoutKeysDuringTheGuidesRepair(t *testing.T) {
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
	repair := strings.Replace(guidesRepair("comment_deliveries", "attempt = 2"), "  set constraints all immediate;\n", fmt.Sprintf("  set constraints all immediate;\n  set local lock_timeout = 0;\n  perform pg_advisory_xact_lock(%d);\n", pause), 1)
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

// TestTheGuidesStatementPutsACopyRight: the guide tells how to give a row that the count shows the keys of its source again.
func TestTheGuidesStatementPutsACopyRight(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := seedFaultRows(t, database)
	copied := func(edge RowSecurityParent) bool { return edge.Copy && RowSecurityClasses.gives(edge) }
	for _, name := range KeyCountTables() {
		table := RowSecurityClasses[name]
		if !slices.ContainsFunc(table.Parents, copied) {
			continue
		}
		storeWithoutKeys(t, database, `update public.`+name+` set `+table.KeyColumn()+` = 'GAMMA', owner = null, parties = null`)
		if count := faultCount(t, conn, name); count.Astray == 0 {
			t.Errorf("%s: with every row in another project the count says %s, want some astray", name, count.Found())
		}
		changeRow(t, database, guidesRepair(name, "true"))
		if count := faultCount(t, conn, name); count.Wrong() {
			t.Errorf("%s: after the guide's statement the count says %s, want nothing wrong: %v", name, count.Found(), count.Some)
		}
	}
}
