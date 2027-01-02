//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const conversationsFile = "aa000000-0000-4000-8000-000000000001"

const (
	byTheAgent = `{"kind":"session","id":"conversation"}`
	byAPerson  = `{"kind":"user","id":"carol"}`
)

func seedAQuestionOnAConversationsFile(t *testing.T, database *Store, author string) {
	t.Helper()
	seedContentProjects(t, database)
	placeSession(t, database, "conversation", nil)
	contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, 'conversation', 'file', 'file', 'doc', $2)`, conversationsFile, author)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'words', jsonb_build_array($2::jsonb))`, conversationsFile, author)
	contentExec(t, database, `insert into asks (id, artifact_id, author, question) values ($1, $2, '`+byTheAgent+`', 'Which lane?')`, agreementQuestion(1), conversationsFile)
}

func agreeAndAskForADefinition(t *testing.T, database *Store) {
	t.Helper()
	contentExec(t, database, `insert into agreements (login, ask_id, answer_event_id, answer_at) values ('alice', $1, 1, now())`, agreementQuestion(1))
	contentExec(t, database, `insert into definitions (id, person, ask_id, words) values (gen_random_uuid(), 'alice', $1, '{lane}')`, agreementQuestion(1))
	contentExec(t, database, `insert into comments (id, artifact_id, author, body) values (gen_random_uuid(), $1, '`+byAPerson+`', 'Words.')`, conversationsFile)
}

func giveTheFileItsProject(t *testing.T, database *Store) {
	t.Helper()
	placeSession(t, database, "conversation", "SEEDA")
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'more words', '[{"kind":"session","id":"conversation"}]')`, conversationsFile)
}

func keysBelowAConversationsFile(t *testing.T, database *Store) string {
	t.Helper()
	return readText(t, database, `select string_agg(name || ' ' || coalesce(project, '-') || '/' || coalesce(owner, '-'), '; ' order by place) from (
		select 1 as place, 'file' as name, subject_project as project, owner from artifacts where session_id is not null
		union all select 2, 'question', project_key, null from asks where artifact_id is not null
		union all select 3, 'agreement', project_key, owner from agreements
		union all select 4, 'definition', subject_project, owner from definitions
		union all select 5, 'comment', project_key, owner from comments where artifact_id is not null) held`)
}

func wantKeysBelowAConversationsFile(t *testing.T, database *Store, when, want string) {
	t.Helper()
	got := keysBelowAConversationsFile(t, database)
	t.Logf("%s: %s", when, got)
	if got != want {
		t.Errorf("%s the rows have the keys\n%s\nwant\n%s", when, got, want)
	}
}

func fillsBefore(t *testing.T, table string) []keyFill {
	t.Helper()
	fills := rowSecurityKeyFills()
	at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == table })
	if at < 1 {
		t.Fatalf("the key fill has no step before %s", table)
	}
	return fills[:at]
}

func runKeyFills(t *testing.T, database *Store, fills []keyFill) {
	t.Helper()
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatal(err)
	}
}

const everyRowInItsProject = "file SEEDA/-; question SEEDA/-; agreement SEEDA/-; definition SEEDA/-; comment SEEDA/-"

func TestARowWithAnOwnerTakesTheFirstProjectOfItsQuestion(t *testing.T) {
	t.Parallel()
	nothing := func(*testing.T) []keyFill { return nil }
	untilTheQuestions := func(t *testing.T) []keyFill { return fillsBefore(t, "definitions") }
	untilTheAgreements := func(t *testing.T) []keyFill { return fillsBefore(t, "agreements") }
	all := func(*testing.T) []keyFill { return rowSecurityKeyFills() }
	for name, made := range map[string]struct {
		author                            string
		beforeTheAgreement, beforeProject func(*testing.T) []keyFill
	}{
		"agreed in the fill, with the questions done":                   {byTheAgent, untilTheQuestions, nothing},
		"agreed in the fill, with each step before the agreements done": {byTheAgent, untilTheAgreements, nothing},
		"control: agreed before the fill, and a project in it":          {byTheAgent, nothing, untilTheQuestions},
		"control: no step has begun, and the file is an agents":         {byTheAgent, nothing, nothing},
		"control: no step has begun, and the file is a persons":         {byAPerson, nothing, nothing},
		"control: agreed after the fill":                                {byTheAgent, all, nothing},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedAQuestionOnAConversationsFile(t, database, made.author)
			runKeyFills(t, database, made.beforeTheAgreement(t))
			agreeAndAskForADefinition(t, database)
			runKeyFills(t, database, made.beforeProject(t))
			t.Logf("before the file has a project: %s", keysBelowAConversationsFile(t, database))
			giveTheFileItsProject(t, database)
			t.Logf("with the version that gives it one: %s", keysBelowAConversationsFile(t, database))
			runKeyFills(t, database, rowSecurityKeyFills())
			wantKeysBelowAConversationsFile(t, database, "after the whole fill", everyRowInItsProject)
			contentWant(t, database, `select count(*)::text from key_fills where table_name = 'agreements' and done_at is not null`, "1")
		})
	}
}

func TestWhoReadsAnAgreementWhoseQuestionTookItsFirstProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedAQuestionOnAConversationsFile(t, database, byTheAgent)
	runKeyFills(t, database, fillsBefore(t, "definitions"))
	agreeAndAskForADefinition(t, database)
	giveTheFileItsProject(t, database)
	runKeyFills(t, database, rowSecurityKeyFills())
	turnRowSecurityOnForTest(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDA'`)
	for _, reader := range []struct {
		who, role    string
		viewer       Viewer
		inTheProject bool
	}{
		{"a full member in the private project", RequestRole, Viewer{Person: "erin", Sees: []string{"SEEDA", "SEEDB"}, Open: true}, true},
		{"a full member outside it", RequestRole, Viewer{Person: "dave", Sees: []string{"SEEDB"}, Open: true}, false},
		{"a limited member in the private project", RequestRole, Viewer{Person: "fran", Sees: []string{"SEEDA"}}, true},
		{"a limited member outside it", RequestRole, Viewer{Person: "gil", Sees: []string{"SEEDB"}}, false},
		{"the person who agreed, limited and outside it", RequestRole, Viewer{Person: "alice", Sees: []string{"SEEDB"}}, false},
		{"a full member in the private project", OpenRole, Viewer{Person: "erin", Sees: []string{"SEEDA", "SEEDB"}, Open: true}, true},
		{"a full member outside it", OpenRole, Viewer{Person: "dave", Sees: []string{"SEEDB"}, Open: true}, false},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role `+reader.role); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, reader.viewer); err != nil {
				return err
			}
			var question, agreement, definition int
			if err := tx.QueryRow(t.Context(), `select (select count(*) from asks where artifact_id is not null), (select count(*) from agreements), (select count(*) from definitions)`).Scan(&question, &agreement, &definition); err != nil {
				return err
			}
			got := fmt.Sprintf("question %d, agreement %d, definition %d", question, agreement, definition)
			t.Logf("as %s, %s reads: %s", reader.role, reader.who, got)
			want := "question 0, agreement 0, definition 0"
			if reader.inTheProject || reader.role == OpenRole {
				want = "question 1, agreement 1, definition 1"
			}
			if got != want {
				t.Errorf("as %s, %s reads: %s; want: %s", reader.role, reader.who, got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlyAnAgreementWithAnOwnerFindsItsParentByTheParentsKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	installed := activePropagationTables(RowSecurityClasses)
	var pairs int
	var found []string
	for _, parent := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if !RowSecurityClasses[parent].passesKeys() {
			continue
		}
		keys := strings.Fields(readText(t, database, `select coalesce(string_agg(column_name, ' '), '') from information_schema.columns
			where table_schema = 'public' and table_name = '`+parent+`' and is_nullable = 'YES' and column_name in ('`+strings.Join(RowSecurityClasses.KeyColumns(parent), "', '")+`')`))
		for _, step := range RowSecurityClasses.propagationSteps(parent, installed) {
			if step.above || !RowSecurityClasses.HoldsOwner(step.table) {
				continue
			}
			pairs++
			joins, err := step.joins()
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(joins, func(column string) bool { return slices.Contains(keys, column) }) {
				found = append(found, parent+" -> "+step.table)
			}
		}
	}
	t.Logf("%d pairs of a table that passes its keys and a table that holds an owner", pairs)
	if got, want := strings.Join(found, "; "), "asks -> agreements"; got != want {
		t.Errorf("a first key of the parent makes it the parent of a row that already has an owner in %s, want %s", got, want)
	}
}
