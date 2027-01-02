//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	agreementsWaitVersion = 20270101135900
	agreementsVersion     = 20270101183000

	agreementDocument     = "a9000000-0000-4000-8000-000000000001"
	agreementSessionFile  = "a9000000-0000-4000-8000-000000000002"
	agreementSessionIsIn  = "a9000000-0000-4000-8000-000000000005"
	agreementSessionNoKey = "a9000000-0000-4000-8000-000000000006"
)

func agreementQuestion(n int) string { return fmt.Sprintf("a8000000-0000-4000-8000-%012d", n) }

func seedAgreementQuestions(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	contentExec(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SEEDA', 'agreed', 'agreed', 'doc', '{"kind":"user","id":"carol"}')`, agreementDocument)
	contentExec(t, database, `insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Which lane?')`, agreementQuestion(1))
}

func TestAnAgreementHoldsOneThingAsAWhole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedAgreementQuestions(t, database)
	write := func(row map[string]any) error {
		columns := slices.Sorted(maps.Keys(row))
		places, values := make([]string, len(columns)), make([]any, len(columns))
		for index, column := range columns {
			places[index], values[index] = fmt.Sprintf("$%d", index+1), row[column]
		}
		_, err := database.Pool.Exec(t.Context(), "insert into agreements ("+strings.Join(columns, ", ")+") values ("+strings.Join(places, ", ")+")", values...)
		return err
	}
	with := func(rows ...map[string]any) map[string]any {
		joined := map[string]any{"login": "carol"}
		for _, row := range rows {
			maps.Copy(joined, row)
		}
		return joined
	}
	answer := map[string]any{"ask_id": agreementQuestion(1), "answer_event_id": 7, "answer_at": "2027-01-01T00:00:00Z"}
	decision := map[string]any{"artifact_id": agreementDocument, "block_id": "d1", "text_sha256": "s1", "changed_version": 1}
	refused := func(name string, row map[string]any, code string) {
		t.Helper()
		if err := write(row); !ReadSQLState(err).Is(code) {
			t.Errorf("%s: %v, want SQLSTATE %s", name, err, code)
		}
	}
	stands := func(name string, row map[string]any) {
		t.Helper()
		if err := write(row); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, thing := range []map[string]any{answer, decision} {
		for _, column := range slices.Sorted(maps.Keys(thing)) {
			part := with(thing)
			delete(part, column)
			refused("an agreement without its "+column, part, pgerrcode.CheckViolation)
		}
	}
	refused("an agreement with an answer and a decision", with(answer, decision), pgerrcode.CheckViolation)
	refused("an agreement with nothing", with(), pgerrcode.CheckViolation)
	stands("an agreement with an answer", with(answer))
	refused("the same person and answer again", with(answer), pgerrcode.UniqueViolation)
	stands("an agreement with a decision", with(decision))
	refused("the same person, decision and words again", with(decision), pgerrcode.UniqueViolation)
	stands("another person with the decision", with(decision, map[string]any{"login": "dave"}))
	stands("the same person with other words of it", with(decision, map[string]any{"text_sha256": "s2"}))
}

func TestTheMigrationRefusesAStartedFill(t *testing.T) {
	t.Parallel()
	steps := []string{"artifact_versions", "artifacts", "asks", "answer_agreements", "decision_keeps"}
	ended := func(but ...string) string {
		var rows []string
		for _, step := range steps {
			if !slices.Contains(but, step) {
				rows = append(rows, "('"+step+"', '2026-12-01', '2026-12-02', 5)")
			}
		}
		return strings.Join(rows, ", ")
	}
	const fills = `select coalesce(string_agg(concat_ws(' ', table_name, next_block, stale, filled, started_at, done_at, unsourced), '; ' order by table_name), '') from key_fills`
	type fillCase struct{ name, rows, open, marks string }
	cases := []fillCase{
		{"no fill is recorded", "", "", "answer_agreements false true"},
		{"every step is named and none has started", "('artifacts', null, null, 0), ('answer_agreements', null, null, 0)", "", "agreements false false, answer_agreements false true"},
		{"only direct_posts is open", ended() + ", ('direct_posts', null, null, 0)", "", "agreements true true, answer_agreements true true"},
		{"comments begins again", ended() + ", ('comments', '2026-12-01', null, 0)", "", "agreements true true, answer_agreements true true"},
		{"asks has not started and artifacts has no row", ended("artifacts", "asks") + ", ('asks', null, null, 0)", "artifacts, asks", ""},
	}
	for _, step := range steps {
		cases = append(cases, fillCase{"only " + step + " is open", ended(step) + ", ('" + step + "', '2026-12-01', null, 0)", step, ""})
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, agreementsVersion-1)
			if test.rows != "" {
				contentExec(t, database, `insert into key_fills (table_name, started_at, done_at, next_block) values `+test.rows+`
					on conflict (table_name) do update set started_at = excluded.started_at, done_at = excluded.done_at, next_block = excluded.next_block`)
			}
			before := readText(t, database, fills)
			migrations := shippedMigrations(t)
			shipped := func(version int) pgmigrate.Migration {
				return migrations[slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == version })]
			}
			refusal := "have not ended: " + test.open + ". "
			early := runScript(t.Context(), database, shipped(agreementsWaitVersion).SQL)
			if refused := early != nil && strings.Contains(early.Error(), refusal) && strings.Contains(early.Error(), "run migrate again"); refused != (test.open != "") || early != nil && !refused {
				t.Fatalf("the check ahead of the direct posts answers %v, want a refusal %t with the open steps %q and what to do", early, test.open != "", test.open)
			}
			err := database.applyMigration(t.Context(), migrations, shipped(agreementsVersion))
			if test.open == "" {
				if err != nil {
					t.Fatal(err)
				}
				contentWant(t, database, `select string_agg(table_name || ' ' || (started_at is not null) || ' ' || (done_at is not null), ', ' order by table_name)
					from key_fills where table_name like '%agreements'`, test.marks)
				contentWant(t, database, `select count(*)::text from key_fills held join key_fills old on old.table_name = 'answer_agreements'
					where held.table_name = 'agreements' and old.started_at is not null
						and (held.started_at, held.done_at, held.next_block) is distinct from (old.started_at, old.done_at, old.next_block)`, "0")
				return
			}
			if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), refusal) || !strings.Contains(err.Error(), "run migrate again") {
				t.Fatalf("the migration answers %v, want its refusal with the open steps %s and what to do", err, test.open)
			}
			contentWant(t, database, `select relkind::text || ' ' || coalesce(to_regclass('agreements')::text, 'no agreements') from pg_class where oid = 'answer_agreements'::regclass`, "r no agreements")
			if after := readText(t, database, fills); after != before {
				t.Errorf("the refused migration leaves key_fills as %s, want %s", after, before)
			}
		})
	}
}

func seedAgreementKeyCases(t *testing.T, database *Store) {
	t.Helper()
	seedAgreementQuestions(t, database)
	beginKeyFills(t, database)
	placeSession(t, database, "conversation", nil)
	for file, writer := range map[string]string{
		agreementSessionFile:  `{"kind":"user","id":"carol"}`,
		agreementSessionIsIn:  `{"kind":"user","id":"carol","project":"SEEDA"}`,
		agreementSessionNoKey: `{"kind":"user","id":"carol"}`,
	} {
		contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1::uuid, 'conversation', $1::uuid, 'file', 'doc', $2)`, file, writer)
	}
	for n, on := range map[int][2]any{
		2: {nil, agreementSessionFile}, 3: {"KEYCASE-1", nil}, 4: {nil, agreementDocument}, 5: {nil, agreementSessionIsIn}, 6: {nil, agreementSessionNoKey},
	} {
		contentExec(t, database, `insert into asks (id, issue_key, artifact_id, author, question) values ($1, $2, $3, '{"kind":"user","id":"carol"}', 'Which lane?')`, agreementQuestion(n), on[0], on[1])
	}
	for table, rows := range map[string]string{
		"artifacts": `id in ('` + agreementDocument + `', '` + agreementSessionNoKey + `')`,
		"asks":      `id in ('` + agreementQuestion(3) + `', '` + agreementQuestion(4) + `', '` + agreementQuestion(6) + `')`,
	} {
		forgetKeys(t, database, table, rows)
	}
	contentExec(t, database, `delete from key_fills`)
}

func forgetKeys(t *testing.T, database *Store, table, rows string) {
	t.Helper()
	metadata := rowSecurityMetadataOf(t, table)
	sets := make([]string, len(metadata.Columns))
	for index, column := range metadata.Columns {
		sets[index] = column.Name + " = null"
	}
	changeRow(t, database, "alter table "+table+" disable trigger user; update "+table+" set "+strings.Join(sets, ", ")+" where "+rows+"; alter table "+table+" enable trigger user")
}

func wantAgreementKeys(t *testing.T, database *Store, when, things string, want ...string) {
	t.Helper()
	got := readText(t, database, `select coalesce(string_agg(thing || ' ' || held, '; ' order by thing), '') from (
		select case when ask_id is not null then ltrim(right(ask_id::text, 12), '0') else block_id end as thing,
			string_agg(distinct coalesce(project_key, '-') || '/' || coalesce(replace(owner, login, 'who agreed'), '-'), ' ') as held
		from agreements group by 1) each where thing ~ '^[`+things+`]'`)
	if joined := strings.Join(want, "; "); got != joined {
		t.Errorf("%s the agreements have the keys\n%s\nwant\n%s", when, got, joined)
	}
}

func TestTheKeysOfAnAgreementFollowItsQuestion(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedAgreementKeyCases(t, database)
	contentExec(t, database, `insert into agreements (login, ask_id, answer_event_id, answer_at) select 'carol', id, right(id::text, 12)::bigint, now() from asks`)
	contentExec(t, database, `insert into agreements (login, artifact_id, block_id, text_sha256, changed_version) values
		('carol', $1, 'document', 's1', 1), ('carol', $2, 'file', 's1', 1)`, agreementDocument, agreementSessionFile)
	want := []string{"1 SEEDA/-", "2 -/person:who agreed", "3 -/-", "4 -/-", "5 SEEDA/-", "6 -/-", "document -/-", "file -/person:who agreed"}
	wantAgreementKeys(t, database, "before the fill", "1-6df", want...)
	contentExec(t, database, `update agreements set agreed_at = agreed_at`)
	wantAgreementKeys(t, database, "after an update before the fill", "1-6df", want...)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	want = []string{"1 SEEDA/-", "2 -/person:who agreed", "3 SEEDA/-", "4 SEEDA/-", "5 SEEDA/-", "6 -/person:who agreed", "document SEEDA/-", "file -/person:who agreed"}
	wantAgreementKeys(t, database, "after the fill", "1-6df", want...)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'words', '[{"kind":"user","id":"carol"}]')`, agreementSessionIsIn)
	contentWant(t, database, `select coalesce(subject_project, owner) from artifacts where id = '`+agreementSessionIsIn+`'`, "person:carol")
	want[4] = "5 -/person:who agreed"
	wantAgreementKeys(t, database, "after the file of the fifth question left its project", "1-6df", want...)
	contentExec(t, database, `update artifacts set project_key = 'SEEDB' where id = $1`, agreementDocument)
	want[3], want[6] = "4 SEEDB/-", "document SEEDB/-"
	wantAgreementKeys(t, database, "after the document moved to another project", "1-6df", want...)
}

func TestAnAgreementIsReadByThoseWhoMayReadItsThing(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedAgreementKeyCases(t, database)
	contentExec(t, database, `update artifacts set name = name where id = $1`, agreementDocument)
	turnRowSecurityOnForTest(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDA'`)
	as := func(viewer Viewer, run func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, viewer); err != nil {
				return err
			}
			return run(tx)
		}); err != nil {
			t.Fatal(err)
		}
	}
	as(Viewer{Person: "carol", Session: "agent", HeldTo: "SEEDB", Sees: []string{"SEEDA", "SEEDB"}}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into agreements (login, ask_id, answer_event_id, answer_at, session) values ('carol', $1, 1, now(), 'agent'), ('carol', $2, 2, now(), 'agent')`,
			agreementQuestion(1), agreementQuestion(2)); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into agreements (login, artifact_id, block_id, text_sha256, changed_version, session) values ('carol', $1, 'document', 's1', 1, 'agent')`, agreementDocument)
		return err
	})
	wantAgreementKeys(t, database, "written through a credential of another project", "1-6d", "1 SEEDA/-", "2 -/person:who agreed", "document SEEDA/-")
	finds := func(who string, viewer Viewer, want string) {
		t.Helper()
		as(viewer, func(tx pgx.Tx) error {
			var got string
			if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(coalesce(answer_event_id::text, block_id), ' ' order by id), 'none') from agreements`).Scan(&got); err != nil {
				return err
			}
			if got != want {
				t.Errorf("%s finds %s, want %s", who, got, want)
			}
			return nil
		})
	}
	finds("a member of the private project", Viewer{Person: "erin", Sees: []string{"SEEDA"}}, "1 document")
	finds("a full member from outside it", Viewer{Person: "dave", Sees: []string{"SEEDB"}, Open: true}, "2")
	finds("the person who agreed, limited and from outside", Viewer{Person: "carol", Sees: []string{"SEEDB"}}, "2")
	finds("another limited person from outside", Viewer{Person: "dave", Sees: []string{"SEEDB"}}, "none")
}
