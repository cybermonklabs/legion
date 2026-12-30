package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// dumpBase is a public project whose rows name nobody by a login: two issues, one with a document.
const dumpBase = `
insert into projects (key, name, default_assignee, visibility) values ('DUMP', 'Dump', 'alice', 'public');
insert into issues (key, project_key, number, title, status, created_by, rank) values
	('DUMP-1', 'DUMP', 1, 'Shown', 'todo', '{"kind":"user","id":"alice"}', 'a'),
	('DUMP-2', 'DUMP', 2, 'Kept', 'todo', '{"kind":"user","id":"alice"}', 'b');
insert into artifacts (id, issue_key, project_key, created_by, kind, name, slug) values
	('a1000000-0000-4000-8000-000000000001', 'DUMP-1', 'DUMP', '{"kind":"user","id":"alice"}', 'doc', 'Text', 'text');`

const dumpText = "a1000000-0000-4000-8000-000000000001"

func plantDump(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), "set local session_replication_role = replica;\n"+statements)
		return err
	}); err != nil {
		t.Fatalf("plant %s: %v", statements, err)
	}
}

// openDumpBase gives the base's document four versions, each stored whole. The database's own triggers
// write what they write beside each row, since a copy reads that too.
func openDumpBase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), dumpBase); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1, n, 'É, version ' || n || ' of the text.', '[{"kind":"user","id":"alice"}]' from generate_series(1, 4) n`, dumpText); err != nil {
		t.Fatal(err)
	}
	return database
}

func packDumpVersions(t *testing.T, database *store.Store, document string) {
	t.Helper()
	for number := 3; number > 0; number-- {
		storeVersionAsDelta(t, t.Context(), database.Pool, document, number)
	}
}

func countTestDump(t *testing.T, database *store.Store, named ...string) *dumpCounts {
	t.Helper()
	counts, err := countDump(t.Context(), database.Pool, named, log.New(testWriter{t}, "", 0))
	if err != nil {
		t.Fatalf("count the dump: %v", err)
	}
	return counts
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(line []byte) (int, error) {
	w.t.Log(strings.TrimSuffix(string(line), "\n"))
	return len(line), nil
}

func (c *dumpCounts) refused() []string {
	var refused []string
	for _, r := range c.Refusals {
		refused = append(refused, r.Count)
	}
	return refused
}

// TestTheDumpCountsFindOnePlantedRow counts a dump that holds, plants one row or one item, and counts
// again: the row's count rises by one. A project that is not public, and an issue or a document that only
// its author may read, refuse the dump for that count alone; every other count is only reported.
func TestTheDumpCountsFindOnePlantedRow(t *testing.T) {
	t.Parallel()
	const (
		hide    = `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values `
		private = `insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private')`
		alice   = `now(), '{"kind":"user","id":"alice"}', 0, `
	)
	switched := func(older, newest string) string {
		return fmt.Sprintf(`insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'public');
			insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('HID', 1, '%s', 'alice', now()), ('HID', 2, '%s', 'alice', now())`, older, newest)
	}
	for _, c := range []struct {
		name, plant string
		named       []string
		want        func(*dumpCounts)
		refused     []string
	}{
		{name: "a private project",
			plant:   private,
			want:    func(c *dumpCounts) { c.PrivateProjects = 1 },
			refused: []string{"private_projects"}},
		{name: "a private project that the start names",
			plant: private, named: []string{"OTHER", "HID"},
			want:    func(c *dumpCounts) { c.PrivateProjects = 1 },
			refused: []string{"private_projects"}},
		{name: "a public project whose switch to private is being prepared",
			plant:   switched("cancelled", "preparing"),
			want:    func(c *dumpCounts) { c.PrivateProjects = 1 },
			refused: []string{"private_projects"}},
		{name: "a public project whose switch to private is committed",
			plant:   switched("preparing", "committed"),
			want:    func(c *dumpCounts) { c.PrivateProjects = 1 },
			refused: []string{"private_projects"}},
		{name: "a public project whose switch to private is cancelled",
			plant: switched("preparing", "cancelled"),
			want:  func(*dumpCounts) {}},
		{name: "a public project that the start names",
			plant: `update issues set assignee = 'keeper@dump.example' where key = 'DUMP-2'`, named: []string{"DUMP"},
			want: func(c *dumpCounts) {
				c.PrivateLogins.NotPublic, c.PrivateLogins.Places = 1, map[string]int64{"issues.assignee": 1}
			}},
		{name: "a login in a row that one person reads",
			plant: `insert into user_issue_state (login, issue_key) values ('Reader@dump.example', 'DUMP-1')`,
			want: func(c *dumpCounts) {
				c.PrivateLogins.NotPublic, c.PrivateLogins.Places = 1, map[string]int64{"user_issue_state.login": 1}
			}},
		{name: "an issue that its author alone reads",
			plant: hide + `('issue', 'DUMP-2', 'issue', 'author', 'live', ` + alice + `'DUMP')`,
			want: func(c *dumpCounts) {
				c.AuthorOnly.Nodes, c.AuthorOnly.IssuesAndDocuments = map[string]int64{"issue": 1}, 1
			},
			refused: []string{"author_only_items"}},
		{name: "a document that its author alone reads",
			plant: hide + `('artifact', 'DUMP-1/text', 'document', 'author', 'live', ` + alice + `'DUMP')`,
			want: func(c *dumpCounts) {
				c.AuthorOnly.Nodes, c.AuthorOnly.IssuesAndDocuments = map[string]int64{"artifact": 1}, 1
			},
			refused: []string{"author_only_items"}},
		{name: "a removed document that its author alone read",
			plant: hide + `('artifact', 'removed', 'document', 'author', 'gone', ` + alice + `'DUMP')`,
			want: func(c *dumpCounts) {
				c.AuthorOnly.Nodes, c.AuthorOnly.IssuesAndDocuments = map[string]int64{"artifact": 1}, 1
			},
			refused: []string{"author_only_items"}},
		{name: "a login on an issue of a public project that its author alone reads",
			plant: `update issues set assignee = 'keeper@dump.example' where key = 'DUMP-2';` + hide + `('issue', 'DUMP-2', 'issue', 'author', 'live', ` + alice + `'DUMP')`,
			want: func(c *dumpCounts) {
				c.PrivateLogins.NotPublic, c.PrivateLogins.Places = 1, map[string]int64{"issues.assignee": 1}
				c.AuthorOnly.Nodes, c.AuthorOnly.IssuesAndDocuments = map[string]int64{"issue": 1}, 1
			},
			refused: []string{"author_only_items"}},
		{name: "interactions that their author alone reads",
			plant: `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				select 'interaction', 'i' || n, 'interaction', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0 from generate_series(1, 7) n`,
			want: func(c *dumpCounts) { c.AuthorOnly.Nodes = map[string]int64{"interaction": 7} }},
		{name: "an ask and a comment on an interaction that its author alone reads",
			plant: hide + `('interaction', 'i1', 'interaction', 'author', 'live', ` + alice + `null);
				insert into asks (issue_key, author, question, node_kind, node_address) values ('DUMP-1', '{"kind":"user","id":"alice"}', 'Hung', 'interaction', 'i1'), ('DUMP-1', '{"kind":"user","id":"alice"}', 'Free', null, null);
				insert into comments (issue_key, author, body, node_kind, node_address) values ('DUMP-1', '{"kind":"user","id":"alice"}', 'Hung', 'interaction', 'i1'), ('DUMP-1', '{"kind":"user","id":"alice"}', 'Free', null, null)`,
			want: func(c *dumpCounts) {
				c.AuthorOnly.Nodes, c.AuthorOnly.Asks, c.AuthorOnly.Comments = map[string]int64{"interaction": 1}, 1, 1
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := openDumpBase(t)
			clean := countTestDump(t, database)
			want := dumpCounts{Holds: true}
			want.PrivateLogins.Places, want.PrivateLogins.ColumnsRead = map[string]int64{}, clean.PrivateLogins.ColumnsRead
			want.AuthorOnly.Nodes, want.VersionPass = map[string]int64{}, clean.VersionPass
			want.VersionPass.Packed = new(int64)
			want.PrivateLogins.Absent = []string{}
			clean.Refusals = nil
			if !reflect.DeepEqual(*clean, want) {
				t.Fatalf("the dump with nothing planted counts %+v, want %+v", *clean, want)
			}
			plantDump(t, database, c.plant)
			got := countTestDump(t, database, c.named...)
			if refused := got.refused(); !slices.Equal(refused, c.refused) {
				t.Errorf("the planted dump is refused for %v, want %v", refused, c.refused)
			}
			c.want(&want)
			want.Holds = len(c.refused) == 0
			got.Refusals = nil
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("the planted dump counts %+v, want %+v", *got, want)
			}
		})
	}
}

// TestALoginOnAPublicRowIsNoPrivateLogin gives one private row a login and then puts that login on one
// public row after another, each time in another case, and takes it off again. Every public row proves
// it public; a row that only looks public leaves it private.
func TestALoginOnAPublicRowIsNoPrivateLogin(t *testing.T) {
	t.Parallel()
	database := openDumpBase(t)
	plantDump(t, database, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through) values ('person@dump.example', gen_random_uuid(), 'ask', 'DUMP', 'DUMP-1', now());
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values ('issue', 'DUMP-2', 'issue', 'author', 'live', now(), '{}', 0, 'DUMP');
		insert into artifacts (id, session_id, created_by, kind, name, slug) values ('a1000000-0000-4000-8000-000000000002', 'session', '{}', 'doc', 'Session', 'session')`)
	const (
		person = `'{"kind":"user","id":"Person@Dump.Example"}'`
		owner  = `'{"kind":"session","id":"session","owner":"PERSON@dump.example"}'`
	)
	for _, row := range []struct {
		name, put, take string
		private         int64
	}{
		{name: "an issue's assignee", put: `update issues set assignee = 'Person@dump.example' where key = 'DUMP-1'`, take: `update issues set assignee = null`},
		{name: "an issue's author", put: `update issues set created_by = ` + person + ` where key = 'DUMP-1'`, take: `update issues set created_by = '{}'`},
		{name: "the owner of an issue's author", put: `update issues set created_by = ` + owner + ` where key = 'DUMP-1'`, take: `update issues set created_by = '{}'`},
		{name: "an ask's author", put: `insert into asks (issue_key, author, question) values ('DUMP-1', ` + person + `, 'Question')`, take: `delete from asks`},
		{name: "whom an ask is asked of", put: `insert into asks (issue_key, author, question, asked_of) values ('DUMP-1', '{}', 'Question', 'PERSON@dump.example')`, take: `delete from asks`},
		{name: "an ask on a document", put: `insert into asks (artifact_id, author, question) values ('` + dumpText + `', ` + person + `, 'Question')`, take: `delete from asks`},
		{name: "a comment's author", put: `insert into comments (issue_key, author, body) values ('DUMP-1', ` + person + `, 'Text')`, take: `delete from comments`},
		{name: "the actor of an issue's event", put: `insert into events (issue_key, seq, type, actor, payload, notify) values ('DUMP-1', 900, 'issue.updated', ` + person + `, '{}', false)`, take: `delete from events`},
		{name: "the owner of the session that acted", put: `insert into events (project_key, seq, type, actor, payload, notify) values ('DUMP', 900, 'project.updated', ` + owner + `, '{}', false)`, take: `delete from events`},
		{name: "the actor of a document's event", put: `insert into events (artifact_id, seq, type, actor, payload, notify) values ('` + dumpText + `', 900, 'artifact.version', ` + person + `, '{}', false)`, take: `delete from events`},
		{name: "an issue that its author alone reads", put: `update issues set assignee = 'person@dump.example' where key = 'DUMP-2'`, take: `update issues set assignee = null`, private: 1},
		{name: "an event of an issue that its author alone reads", put: `insert into events (project_key, seq, type, actor, payload, notify) values ('DUMP', 900, 'ask.opened', ` + person + `, '{"issue":"DUMP-2"}', false)`, take: `delete from events`, private: 1},
		{name: "an event of no project", put: `insert into events (seq, type, actor, payload, notify) values (900, 'settings.updated', ` + person + `, '{}', false)`, take: `delete from events`, private: 1},
		{name: "a comment on a session's document", put: `insert into comments (artifact_id, author, body) values ('a1000000-0000-4000-8000-000000000002', ` + person + `, 'Text')`, take: `delete from comments`, private: 1},
		{name: "an event of a session's document", put: `insert into events (artifact_id, seq, type, actor, payload, notify) values ('a1000000-0000-4000-8000-000000000002', 900, 'artifact.version', ` + person + `, '{}', false)`, take: `delete from events`, private: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			if counts := countTestDump(t, database); counts.PrivateLogins.NotPublic != 1 {
				t.Fatalf("before the row there are %d private logins, want 1", counts.PrivateLogins.NotPublic)
			}
			plantDump(t, database, row.put)
			counts := countTestDump(t, database)
			if counts.PrivateLogins.NotPublic != row.private {
				t.Errorf("with the row there are %d private logins, want %d", counts.PrivateLogins.NotPublic, row.private)
			}
			plantDump(t, database, row.take)
		})
	}
}

// TestTheDumpCountsReadPastAVersionTheyCannotRead makes the oldest version of the first document of
// three and of the third unreadable, each in its own way. The counts find both, refuse the dump for no
// more than before, and name both by id where the switch for that is on.
func TestTheDumpCountsReadPastAVersionTheyCannotRead(t *testing.T) {
	t.Parallel()
	database := openDumpBase(t)
	ctx := t.Context()
	packDumpVersions(t, database, dumpText)
	refused := countTestDump(t, database).refused()
	var corrupt []string
	for _, document := range []struct{ id, form string }{
		{dumpText, `delta = '[[0, 100000]]'`},
		{"a1000000-0000-4000-8000-000000000002", ""},
		{"a1000000-0000-4000-8000-000000000003", `delta = '[[0, 1]]', text_sha256 = sha256('\xc3'), text_length = 1`},
	} {
		if document.id != dumpText {
			plantDump(t, database, `insert into artifacts (id, project_key, created_by, kind, name, slug, ref_key) values ('`+document.id+`', 'DUMP', '{}', 'doc', 'More', '`+document.id+`', '`+document.id+`');
				insert into artifact_versions (artifact_id, number, markdown) select '`+document.id+`', number, markdown from artifact_versions where artifact_id = '`+dumpText+`' and number = 4`)
			plantDump(t, database, `insert into artifact_versions (artifact_id, number, markdown) select '`+document.id+`', n, 'É, version ' || n from generate_series(1, 3) n`)
			packDumpVersions(t, database, document.id)
		}
		if document.form == "" {
			continue
		}
		var version string
		if err := database.Pool.QueryRow(ctx, `update artifact_version_forms f set `+document.form+` from artifact_versions v
			where v.id = f.version_id and v.artifact_id = $1 and v.number = 1 returning v.id::text`, document.id).Scan(&version); err != nil {
			t.Fatal(err)
		}
		corrupt = append(corrupt, version)
	}
	got := countTestDump(t, database)
	if got.UnreadableVersions.Read != 9 || got.UnreadableVersions.Unreadable != 2 || *got.VersionPass.Packed != 9 {
		t.Errorf("the counts read %d of %d packed versions and cannot read %d, want 9 of 9 and 2", got.UnreadableVersions.Read, *got.VersionPass.Packed, got.UnreadableVersions.Unreadable)
	}
	if !slices.Equal(got.refused(), refused) {
		t.Errorf("the dump is refused for %v, want %v as with every version readable", got.refused(), refused)
	}
	for setting, named := range map[string]bool{"": false, "on": true} {
		cfg := database.Pool.Config().ConnConfig.Copy()
		cfg.RuntimeParams["dump_counts.version_ids"] = setting
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		results, err := conn.PgConn().Exec(ctx, psqlCommandLine.ReplaceAllString(dumpCountsSQL, "")).ReadAll()
		if err := errors.Join(err, conn.Close(ctx)); err != nil {
			t.Fatal(err)
		}
		var printed strings.Builder
		for _, result := range results {
			for _, row := range result.Rows {
				fmt.Fprintf(&printed, "%s\n", row[0])
			}
		}
		for _, version := range corrupt {
			if strings.Contains(printed.String(), version) != named {
				t.Errorf("with dump_counts.version_ids %q the file names version %s: %t, want %t; it prints %s", setting, version, !named, named, &printed)
			}
		}
		if strings.Contains(printed.String(), "dump_counts.version_ids=on") == named {
			t.Errorf("with dump_counts.version_ids %q the file prints %s, want the switch named only where it is off", setting, &printed)
		}
	}
}

// TestTheDumpCountsSayWhetherTheVersionPassIsFinished gives one dump no table of the pass that packs the
// stored versions, as an older one has none, then one whose pass still owes two documents a look and one
// whose pass is done. Each answers in its own words, and each holds.
func TestTheDumpCountsSayWhetherTheVersionPassIsFinished(t *testing.T) {
	t.Parallel()
	database := openDumpBase(t)
	two, none := int64(2), int64(0)
	const tables = `create table artifact_version_pass_sweep (finished_at timestamptz); create table artifact_version_pass_owed (artifact_id uuid primary key);`
	for _, c := range []struct {
		state, plant string
		owed         *int64
	}{
		{state: "no such table"},
		{state: "not finished", owed: &two, plant: tables + `insert into artifact_version_pass_sweep values (null); insert into artifact_version_pass_owed values (gen_random_uuid()), (gen_random_uuid())`},
		{state: "finished", owed: &none, plant: tables + `insert into artifact_version_pass_sweep values (now())`},
	} {
		t.Run(c.state, func(t *testing.T) {
			plantDump(t, database, `drop table if exists artifact_version_pass_sweep, artifact_version_pass_owed;`+c.plant)
			got := countTestDump(t, database)
			if got.VersionPass.State != c.state || !reflect.DeepEqual(got.VersionPass.Owed, c.owed) || !got.Holds {
				t.Errorf("the counts of the pass are %+v and the dump holds is %t, want %q and true", got.VersionPass, got.Holds, c.state)
			}
		})
	}
}

// TestTheDumpCountsNameWhatAnOlderDumpLacks takes away two tables and a column that hold logins, as a dump
// from before their migrations has them not. The file names each as absent and counts the rest.
func TestTheDumpCountsNameWhatAnOlderDumpLacks(t *testing.T) {
	t.Parallel()
	database := openDumpBase(t)
	whole := countTestDump(t, database).PrivateLogins.ColumnsRead
	plantDump(t, database, `drop table item_person_mentions, project_privacy_preparations cascade; alter table going_requests drop column card_person cascade;
		insert into going_requests (id, author, project, words, ends_at) values (gen_random_uuid(), '{"kind":"user","id":"asker@dump.example"}', 'DUMP', 'Words', now())`)
	got := countTestDump(t, database).PrivateLogins
	slices.Sort(got.Absent)
	if absent := []string{"going_requests.card_person", "item_person_mentions.login", "item_person_mentions.writer", "project_privacy_preparations.asked_by"}; !slices.Equal(got.Absent, absent) ||
		got.ColumnsRead != whole-len(absent) || !maps.Equal(got.Places, map[string]int64{"going_requests.author": 1}) {
		t.Errorf("the counts read %d of %d columns, name %v as absent and find logins in %v, want %v absent and the one login of going_requests.author", got.ColumnsRead, whole, got.Absent, got.Places, absent)
	}
}

// dumpLoginColumns names the columns that hold a person's login beside those that a rule's ActorCols
// and copyAnswerers name.
var dumpLoginColumns = map[string][]string{
	"answer_agreements":               {"login"},
	"architecture_sources":            {"created_by"},
	"asks":                            {"asked_of", "asked_of_by"},
	"core_outage_items":               {"assignee"},
	"decision_keeps":                  {"kept_by"},
	"delivery_pull_requests":          {"author"},
	"doc_pending_authors":             {"actor", "actor_id"},
	"doc_settlements_pending":         {"last_actor", "last_person"},
	"going_requests":                  {"author", "card_person"},
	"graph_nodes":                     {"id", "parties"},
	"graph_tuples":                    {"from_id", "to_id"},
	"issues":                          {"assignee"},
	"item_person_mentions":            {"login"},
	"legion_settings":                 {"created_by"},
	"near_copy_checks":                {"actor_id"},
	"priority_nodes":                  {"attributes", "made_by"},
	"priority_tuples":                 {"to_id"},
	"project_access":                  {"added_by", "principal"},
	"project_access_changes":          {"owner", "principal"},
	"project_privacy_preparations":    {"asked_by"},
	"projects":                        {"default_assignee", "owner"},
	"related_checks":                  {"actor_id"},
	"repo_projects":                   {"created_by"},
	"search_records":                  {"caller_id", "filters"},
	"spec_sources":                    {"created_by"},
	"user_ask_snooze":                 {"login"},
	"user_document_reads":             {"login"},
	"user_issue_state":                {"login"},
	"user_threads":                    {"login"},
	"workflow_run_report_acceptances": {"key_owner"},
	"workflow_run_report_refusals":    {"key_owner"},
	"write_suggestions":               {"actor_id"},
}

// dumpOneReader names the tables whose rows one person alone may read, on public items too.
var dumpOneReader = []string{"answer_agreements", "user_ask_snooze", "user_document_reads", "user_issue_state", "user_threads"}

// TestTheDumpCountsReadEveryLoginColumnByTheScrubsRule writes one row for each column that holds a login
// under an item that is public or private in one of five ways, each row with a login of its own. The
// file finds in each column as many logins as the scrub's own rule for the table selects, and reads no
// column beside those, so that a column named on one side alone fails here.
func TestTheDumpCountsReadEveryLoginColumnByTheScrubsRule(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	plantDump(t, database, dumpWays)
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	byTable, err := keptTextColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	private := map[string]string{}
	for _, table := range copyIDTables(schema, byTable) {
		if table.holds {
			private[table.name] = table.private
		}
	}
	for _, table := range dumpOneReader {
		private[table] = "($1::text[] is null or true)"
	}
	columns := maps.Clone(dumpLoginColumns)
	for table, rule := range copyRules {
		columns[table] = append(slices.Clone(columns[table]), rule.ActorCols...)
	}
	for table, answerer := range copyAnswerers {
		columns[table] = append(columns[table], answerer.column)
	}
	want := map[string]int64{}
	for table, names := range columns {
		where, ok := private[table]
		if !ok {
			if len(names) > 0 {
				t.Logf("%s holds no private row, so its columns %v are not read", table, names)
			}
			continue
		}
		for _, column := range names {
			var logins int64
			if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`select count(distinct v.login #>> '{}') from %s t
				cross join lateral jsonb_path_query(to_jsonb(t.%s), '$.** ? (@.type() == "string" && @ like_regex "@")') v (login) where %s`,
				quoteIdent(table), quoteIdent(column), where), []string{"WPRIV"}).Scan(&logins); err != nil {
				t.Fatalf("%s.%s: %v", table, column, err)
			}
			if logins == 0 {
				t.Errorf("the test writes no login in %s.%s of a private row", table, column)
			}
			want[table+"."+column] = logins
		}
	}
	got := countTestDump(t, database, "WPRIV")
	for _, place := range slices.Sorted(maps.Keys(want)) {
		if got.PrivateLogins.Places[place] != want[place] {
			t.Errorf("the file finds %d private logins in %s, want the %d that the scrub's rule selects", got.PrivateLogins.Places[place], place, want[place])
		}
	}
	for place, logins := range got.PrivateLogins.Places {
		if want[place] == 0 {
			t.Errorf("the file finds %d private logins in %s, which the scrub reads no login from", logins, place)
		}
	}
	if got.PrivateLogins.ColumnsRead != len(want) || len(got.PrivateLogins.Absent) > 0 {
		t.Errorf("the file reads %d columns and finds %v absent, want %d and none", got.PrivateLogins.ColumnsRead, got.PrivateLogins.Absent, len(want))
	}
	for table, count := range map[string]int64{"asks": got.AuthorOnly.Asks, "comments": got.AuthorOnly.Comments} {
		var hung int64
		if err := database.Pool.QueryRow(ctx, "select count(*) from "+table+" t where "+private[table], []string{}).Scan(&hung); err != nil {
			t.Fatal(err)
		}
		if hung == 0 || count != hung {
			t.Errorf("the file counts %d %s on what their author alone reads, want the %d that the scrub's rule selects with no private project", count, table, hung)
		}
	}
}

// startDumpCopy starts copy dump-counts of the database as the command line's options start it.
func startDumpCopy(t *testing.T, database *store.Store, projects string, set func(*copyOptions)) (*copyRecord, error) {
	t.Helper()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsn, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, opts, err := parseCopyCLI([]string{
		"--dsn-file", dsn, "--target", "cloudsql", "--instance", "loadtest-clone-1",
		"--prod-address", "192.0.2.10", "--instance-prefix", "loadtest-clone-",
		"--copy-id", "dump-counts", "--multiple", "2", "--out", dir, "--private-projects", projects,
	})
	if err != nil {
		t.Fatal(err)
	}
	opts.SkipMigrate, opts.RecoveryPoint = true, time.Now().UTC()
	set(&opts)
	return copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts)
}

func stopDumpCopy(opts *copyOptions) { opts.StopAfterSteps = 1 }

// TestACopyOfADumpThatDoesNotHoldWritesNothing plants, in one dump after another, one row that a copy must
// not start from. Each copy refuses with the count's reason, also where the start names the private
// project, and leaves every row of the database as it was.
func TestACopyOfADumpThatDoesNotHoldWritesNothing(t *testing.T) {
	t.Parallel()
	const node = `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values `
	for _, c := range []struct{ name, projects, plant, reason string }{
		{"private project", "HID", `insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private')`, "projects that are not public: 1"},
		{"author-only issue", "none", node + `('issue', 'DUMP-2', 'issue', 'author', 'live', now(), '{}', 0, 'DUMP')`, "issues and documents that only their author may read, removed ones too: 1"},
		{"removed author-only document", "none", node + `('artifact', 'removed', 'document', 'author', 'gone', now(), '{}', 0, 'DUMP')`, "issues and documents that only their author may read, removed ones too: 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := openDumpBase(t)
			plantDump(t, database, c.plant)
			if err := (copyProgress{pool: database.Pool}).ensure(t.Context()); err != nil {
				t.Fatal(err)
			}
			before := dumpDataAsCopy(t, t.Context(), database)
			_, err := startDumpCopy(t, database, c.projects, stopDumpCopy)
			if err == nil || !strings.Contains(err.Error(), c.reason) || strings.Contains(err.Error(), "HID") || strings.Contains(err.Error(), "DUMP-2") {
				t.Errorf("the copy answered %v, want a refusal that says %q and names no key", err, c.reason)
			}
			if dumpDataAsCopy(t, t.Context(), database) != before {
				t.Error("the refused copy changed the database")
			}
		})
	}
}

// TestACopyRefusesADumpWithPackedVersions packs three versions of a dump that holds. The copy refuses
// them before its first step, since its multiply would break them hours later.
func TestACopyRefusesADumpWithPackedVersions(t *testing.T) {
	t.Parallel()
	database := openDumpBase(t)
	if counts := countTestDump(t, database); !counts.Holds {
		t.Fatalf("the dump is refused for %v before a version is packed", counts.refused())
	}
	packDumpVersions(t, database, dumpText)
	if refused := countTestDump(t, database).refused(); !slices.Equal(refused, []string{"packed_versions"}) {
		t.Errorf("the dump is refused for %v, want packed_versions alone", refused)
	}
	_, err := startDumpCopy(t, database, "none", stopDumpCopy)
	if err == nil || !strings.Contains(err.Error(), "document versions that are stored packed: 3: this program cannot multiply packed versions") {
		t.Errorf("the copy answered %v, want a refusal for its three packed versions", err)
	}
}

// TestACopyCountsItsDumpOnce stops a copy after a step, plants a project that would refuse its dump and goes
// on. The copy goes on by the counts of its first start. One whose record holds none, as a copy of
// before there were any, goes on where its scrub has begun and is refused where it has not.
func TestACopyCountsItsDumpOnce(t *testing.T) {
	t.Parallel()
	const forget = `update loadtest_copy_progress set record = record - 'dump_counts' where step = 'census';`
	for _, c := range []struct {
		name, before      string
		counted, refusing bool
	}{
		{name: "counted", counted: true},
		{name: "scrubbed without counts", before: forget},
		{name: "not scrubbed and without counts", before: forget + `delete from loadtest_copy_progress where step <> 'census'`, refusing: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, database := t.Context(), openDumpBase(t)
			if _, err := startDumpCopy(t, database, "none", stopDumpCopy); !errors.Is(err, errCopyStopped) {
				t.Fatalf("the copy answered %v, want it stopped after one step", err)
			}
			progress := copyProgress{pool: database.Pool, copyID: "dump-counts"}
			saved, err := progress.savedRecord(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if saved == nil || saved.DumpCounts == nil || !saved.DumpCounts.Holds || saved.DumpCounts.PrivateLogins.ColumnsRead == 0 {
				t.Fatalf("the stopped copy's record is %+v, want the counts of its dump", saved)
			}
			plantDump(t, database, c.before)
			plantDump(t, database, `insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private')`)
			if counts := countTestDump(t, database); counts.Holds {
				t.Fatal("the planted project does not refuse the dump, so the test shows nothing")
			}
			rec, err := startDumpCopy(t, database, "none", func(*copyOptions) {})
			if c.refusing {
				if err == nil || !strings.Contains(err.Error(), "projects that are not public: 1") {
					t.Errorf("the copy answered %v, want the refusal for the project", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the resumed copy: %v", err)
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if (rec.DumpCounts != nil) != c.counted || strings.Contains(string(raw), `"dump_counts":{"holds":true`) != c.counted {
				t.Errorf("the finished copy's record holds counts %+v, want them only where the first start counted (%t)", rec.DumpCounts, c.counted)
			}
		})
	}
}

// dumpWays writes each table that holds a login once for each of six issues: a public one, one of a
// private project, one that its author alone reads, and public ones whose document, posts or block
// their author alone reads.
const dumpWays = `
create temp table way as
select n, w, case when w = 'project' then 'WPRIV' else 'WPUB' end as project,
  case when w = 'project' then 'WPRIV-1' else 'WPUB-' || n end as issue,
  ('a0000000-0000-4000-8000-00000000000' || n)::uuid as artifact,
  ('c0000000-0000-4000-8000-00000000000' || n)::uuid as comment,
  ('b0000000-0000-4000-8000-00000000000' || n)::uuid as ask,
  ('d0000000-0000-4000-8000-00000000000' || n)::uuid as message,
  ('e0000000-0000-4000-8000-00000000000' || n)::uuid as result
from unnest(array['public', 'project', 'issue', 'document', 'item', 'block']) with ordinality w (w, n);
create function pg_temp.login(way, text) returns text language sql as $$ select $1.w || '.' || $2 || '@ways.example' $$;
create function pg_temp.person(way, text) returns jsonb language sql as $$ select jsonb_build_object('kind', 'user', 'id', upper(pg_temp.login($1, $2))) $$;
insert into projects (key, name, default_assignee, owner, visibility) select distinct on (project) project, project, pg_temp.login(way, 'projects.default_assignee'), pg_temp.login(way, 'projects.owner'), case project when 'WPUB' then 'public' else 'private' end from way order by project, n;
insert into issues (key, project_key, number, title, rank, created_by, claimed_by, claimed_at, assignee) select issue, project, n, 'Issue', 'a', pg_temp.person(way, 'issues.created_by'), pg_temp.person(way, 'issues.claimed_by'), now(), pg_temp.login(way, 'issues.assignee') from way;
insert into artifacts (id, issue_key, project_key, kind, name, slug, ref_key, created_by) select artifact, issue, project, 'doc', 'Document', 'document' || n, 'document' || n, pg_temp.person(way, 'artifacts.created_by') from way;
insert into comments (id, issue_key, node_kind, node_address, body, author, resolved_by, deleted_by) select comment, issue, 'block', 'block' || n, 'Text', pg_temp.person(way, 'comments.author'), pg_temp.person(way, 'comments.resolved_by'), pg_temp.person(way, 'comments.deleted_by') from way;
insert into asks (id, issue_key, node_kind, node_address, question, state, author, asked_of, asked_of_by, answer) select ask, issue, 'block', 'block' || n, 'Question', 'answered', pg_temp.person(way, 'asks.author'), pg_temp.login(way, 'asks.asked_of'), pg_temp.login(way, 'asks.asked_of_by'), jsonb_build_object('user', pg_temp.login(way, 'asks.answer')) from way;
insert into messages (id, issue_key, body, author, deleted_by) select message, issue, 'Text', pg_temp.person(way, 'messages.author'), pg_temp.person(way, 'messages.deleted_by') from way;
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, source_event, project_key, made_by, parties)
  select k.kind, k.id, k.kind, case when (w, k.kind) in (('issue', 'issue'), ('document', 'artifact'), ('item', 'comment'), ('item', 'ask'), ('item', 'message'), ('block', 'block')) then 'author' else 'project' end,
    'live', now(), 1000 + n * 10 + k.nth, project, pg_temp.person(way, 'graph_nodes.made_by.' || k.kind), array['person:' || pg_temp.login(way, 'graph_nodes.parties.' || k.kind)]
  from way cross join lateral (values (1, 'issue', issue), (2, 'artifact', 'document' || n), (3, 'comment', comment::text), (4, 'ask', ask::text), (5, 'message', message::text), (6, 'block', 'block' || n)) k (nth, kind, id);
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, source_event, project_key, made_by)
  select 'person', pg_temp.login(way, 'graph_nodes.id'), 'person', 'project', 'live', now(), 0, project, '{}' from way;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, source_event, who) select 'comment', comment::text, 'part_of', 'issue', issue, now(), 0, pg_temp.person(way, 'graph_tuples.who') from way;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, source_event, who) select 'comment', comment::text, 'made_by', 'person', pg_temp.login(way, 'graph_tuples.to_id'), now(), 0, '{}' from way;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, source_event, who) select 'person', pg_temp.login(way, 'graph_nodes.id'), 'recorded_as', 'value', pg_temp.login(way, 'graph_tuples.to_id.recorded'), now(), 0, '{}' from way;
insert into priority_nodes (kind, id, supertag, visibility, state, made_at, source_event, made_by, attributes) select 'risk', 'risk' || n, 'risk', case w when 'item' then 'author' else 'project' end, 'live', now(), 0, pg_temp.person(way, 'priority_nodes.made_by'), jsonb_build_object('owner', pg_temp.login(way, 'priority_nodes.attributes')) from way;
insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, source_event, who) select 'risk', 'risk' || n, 'part_of', 'issue', issue, now(), 0, pg_temp.person(way, 'priority_tuples.who') from way;
insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, source_event, who) select 'risk', 'risk' || n, 'owner', 'value', pg_temp.login(way, 'priority_tuples.to_id'), now(), 0, '{}' from way;
insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, source_event, made_by) select 'task', 'task' || n, 'task', case w when 'item' then 'author' else 'project' end, 'live', now(), 0, pg_temp.person(way, 'workflow_nodes.made_by') from way;
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, source_event, who) select 'task', 'task' || n, 'part_of', 'issue', issue, now(), 0, pg_temp.person(way, 'workflow_tuples.who') from way;
insert into events (id, issue_key, seq, type, notify, actor, payload) select 100 + n, issue, 500, 'issue.updated', false, pg_temp.person(way, 'events.actor'), jsonb_build_object('assignee', pg_temp.login(way, 'events.payload.assignee')) from way;
insert into events (id, project_key, seq, type, notify, actor, payload) select 200 + n, project, 500 + n, 'ask.answered', false, jsonb_build_object('kind', 'session', 'id', 'session', 'owner', pg_temp.login(way, 'events.actor.owner')), jsonb_build_object('issue', issue, 'asked_of', pg_temp.login(way, 'events.payload.asked_of'), 'asked_of_by', pg_temp.login(way, 'events.payload.asked_of_by'), 'answer', jsonb_build_object('user', pg_temp.login(way, 'events.payload.answer'))) from way;
insert into events (id, artifact_id, seq, type, notify, actor, payload) select 300 + n, artifact, 500, 'artifact.version', false, pg_temp.person(way, 'events.actor.artifact'), '{}' from way;
insert into events (id, seq, type, notify, actor, payload) select source_event, 1, kind || '.made', false, jsonb_build_object('kind', 'user', 'id', 'events.actor.' || source_event || '@ways.example'), '{}' from graph_nodes where source_event > 1000;
insert into project_access (project_key, principal_kind, principal, added_by) select project, 'person', pg_temp.login(way, 'project_access.principal'), pg_temp.person(way, 'project_access.added_by') from way;
insert into project_access_changes (event_id, principal, owner) select 200 + n, pg_temp.login(way, 'project_access_changes.principal'), pg_temp.login(way, 'project_access_changes.owner') from way;
insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) select project, n, case project when 'WPUB' then 'cancelled' else 'committed' end, pg_temp.login(way, 'project_privacy_preparations.asked_by'), now() from way where n < 3;
insert into repo_projects (repo, project, created_by) select 'repo' || n, project, pg_temp.person(way, 'repo_projects.created_by') from way;
insert into spec_sources (project_key, repo, branch, created_by) select project, 'repo' || n, 'main', pg_temp.person(way, 'spec_sources.created_by') from way where n < 3;
insert into architecture_sources (project_key, repo, branch, installation_id, created_by) select project, 'repo' || n, 'main', n, pg_temp.person(way, 'architecture_sources.created_by') from way where n < 3;
insert into legion_settings (project, state_url, created_by) select project, '', pg_temp.person(way, 'legion_settings.created_by') from way where n < 3;
insert into core_outage_items (project, item, assignee) select project, n, pg_temp.login(way, 'core_outage_items.assignee') from way where n < 3;
insert into going_requests (id, author, project, words, ends_at, card_person) select ask, pg_temp.person(way, 'going_requests.author'), project, 'Words', now(), pg_temp.login(way, 'going_requests.card_person') from way;
insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256, issue_key, refuse_score, nudge_score) select project, 'user', pg_temp.login(way, 'near_copy_checks.actor_id'), 'passed', false, 'Title', '', issue, 1, 1 from way;
insert into design_gate_publications (issue, published_at, published_by) select issue, now(), pg_temp.person(way, 'design_gate_publications.published_by') from way;
insert into handoffs (issue_key, phase, version, body, author) select issue, 'plan', 1, 'Text', pg_temp.person(way, 'handoffs.author') from way;
insert into delivery_pull_requests (repo, number, title, url, author, issue_key) select 'repo', n, 'Title', '', pg_temp.login(way, 'delivery_pull_requests.author'), issue from way;
insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor) select result, issue, issue, artifact, 'block', 1, '', '', repeat('a', 40), 'pass', pg_temp.person(way, 'check_results.actor') from way;
insert into check_result_retractions (result_id, reason, actor) select result, 'Reason', pg_temp.person(way, 'check_result_retractions.actor') from way;
insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by) select result, lead(result, 1, ask) over (order by n), 'Reason', '{}', '{}', pg_temp.person(way, 'check_result_supersessions.recorded_by') from way;
insert into issue_close_requests (issue_key, request_id, expected_revision, revision, outcome, reason, actor) select issue, result, 1, 1, 'closed', 'Reason', pg_temp.person(way, 'issue_close_requests.actor') from way;
insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks) select result, issue, result, 1, 'Text', 'pass', '', '{}' from way;
insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply) select pg_temp.login(way, 'workflow_run_report_acceptances.key_owner'), '', '', 'session', result, '{}' from way;
insert into workflow_run_report_refusals (key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason) select pg_temp.login(way, 'workflow_run_report_refusals.key_owner'), '', '', issue, result, 1, 'session', 409, 'code', 'Reason' from way;
insert into artifact_versions (artifact_id, number, authors) select artifact, 1, jsonb_build_array(pg_temp.person(way, 'artifact_versions.authors')) from way;
insert into artifact_reviews (artifact_id, version, carries_version, state, actor, ask_id) select artifact, 1, 1, 'approved', pg_temp.person(way, 'artifact_reviews.actor'), ask from way;
insert into artifact_deletions (artifact_id, deleted_at, deleted_by) select artifact, now(), pg_temp.person(way, 'artifact_deletions.deleted_by') from way;
insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by) select artifact, 'block', '', 1, pg_temp.login(way, 'decision_keeps.kept_by') from way;
insert into doc_ask_block_authors (artifact_id, block_id, actor) select artifact, 'block', pg_temp.person(way, 'doc_ask_block_authors.actor') from way;
insert into doc_closed_edit_sources (artifact_id, last_actor) select artifact, pg_temp.person(way, 'doc_closed_edit_sources.last_actor') from way;
insert into doc_pending_authors (artifact_id, actor_kind, actor_id, actor, written_through) select artifact, 'user', pg_temp.login(way, 'doc_pending_authors.actor_id'), pg_temp.person(way, 'doc_pending_authors.actor'), 1 from way;
insert into doc_settlements_pending (artifact_id, last_actor, last_person) select artifact, pg_temp.person(way, 'doc_settlements_pending.last_actor'), pg_temp.person(way, 'doc_settlements_pending.last_person') from way;
insert into comment_deliveries (comment_id, target, attempt, delivery, state, requested_by) select comment, '', 1, 'steer', 'sent', pg_temp.person(way, 'comment_deliveries.requested_by') from way;
insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, made_by) select ask, 'block', 'ask/' || ask || '#block', 1, 'paragraph', '', '', 1, now(), pg_temp.person(way, 'ask_blocks.made_by') from way;
insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by) select message, 1, 'steer', '', 'sent', pg_temp.person(way, 'message_deliveries.requested_by') from way;
insert into post_body_history (comment_id, body, edited_by) select comment, 'Text', pg_temp.person(way, 'post_body_history.edited_by') from way;
insert into item_person_mentions (comment_id, login, writer) select comment, pg_temp.login(way, 'item_person_mentions.login'), pg_temp.person(way, 'item_person_mentions.writer') from way;
insert into related_checks (project_key, source_kind, source_issue_key, source_ask_id, actor_kind, actor_id, outcome, search, total_ms) select project, 'ask', issue, ask, 'user', pg_temp.login(way, 'related_checks.actor_id'), 'none', 'keywords_only', 1 from way;
insert into write_suggestions (source_kind, source_issue_key, source_ask_id, actor_kind, actor_id, role, rank, suggested_kind, suggested_id) select 'ask', issue, ask, 'user', pg_temp.login(way, 'write_suggestions.actor_id'), 'related', 1, 'issue', '' from way;
insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
  select ask, now(), '/api/v1/search', 'user', pg_temp.login(way, 'search_records.caller_id'), '', 'Words', false, jsonb_build_object('author', pg_temp.login(way, 'search_records.filters')), true, 20, 0, false, 'keyword', array['ask'], array[ask::text], '[]', 1, 'ok', '1' from way;
insert into answer_agreements (login, ask_id, answer_event_id, answer_at) select pg_temp.login(way, 'answer_agreements.login'), ask, 1, now() from way;
insert into user_ask_snooze (login, ask_id, snoozed_until) select pg_temp.login(way, 'user_ask_snooze.login'), ask, now() from way;
insert into user_document_reads (login, artifact_id, version) select pg_temp.login(way, 'user_document_reads.login'), artifact, 1 from way;
insert into user_issue_state (login, issue_key) select pg_temp.login(way, 'user_issue_state.login'), issue from way;
insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through) select pg_temp.login(way, 'user_threads.login'), ask, 'ask', project, issue, now() from way;`
