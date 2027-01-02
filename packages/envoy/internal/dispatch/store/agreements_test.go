//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	agreementsWaitVersion      = 20270101135900
	agreementsVersion          = 20270101183000
	agreementsDocumentsVersion = agreementsVersion + 1

	agreementDocument     = "a9000000-0000-4000-8000-000000000001"
	agreementSessionFile  = "a9000000-0000-4000-8000-000000000002"
	agreementSessionIsIn  = "a9000000-0000-4000-8000-000000000005"
	agreementSessionNoKey = "a9000000-0000-4000-8000-000000000006"
)

func agreementQuestion(n int) string { return fmt.Sprintf("a8000000-0000-4000-8000-%012d", n) }

func seedAgreementQuestions(t *testing.T, database *Store) {
	t.Helper()
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SEEDA', 'agreed', 'agreed', 'doc', '{"kind":"user","id":"carol"}')`, agreementDocument)
	contentExec(t, database, `insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Which lane?')`, agreementQuestion(1))
}

func migrateAgreements(t *testing.T, database *Store) {
	t.Helper()
	migrateAbove(t, database, agreementsVersion-1, agreementsDocumentsVersion)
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

const (
	olderAgree = `
		with marked as (
			insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session)
			values ($1, $2, $3, $4::timestamptz, $5::text, $6::text)
			on conflict (login, answer_event_id) do update
				set token_id = excluded.token_id,
				    session = excluded.session,
				    agreed_at = case when excluded.token_id is null and excluded.session is null
				                     then excluded.agreed_at else g.agreed_at end
				where (g.token_id is not null or g.session is not null)
				  and (g.token_id, g.session) is distinct from (excluded.token_id, excluded.session)
			returning g.agreed_at, g.token_id, g.session
		), mark as (
			select agreed_at, token_id, session from marked
			union all
			select agreed_at, token_id, session from answer_agreements where login = $1 and answer_event_id = $3
			limit 1
		)
		select coalesce(token_id, 'the person') from mark`
	olderWithdraw = `
		with removed as (
			delete from answer_agreements
			where login = $1 and answer_event_id = $2 and ask_id = $3
			  and ($4::boolean or token_id is not null or session is not null)
			returning 1
		)
		select (select count(*) from removed), (select count(*) from answer_agreements
		where login = $1 and answer_event_id = $2 and ask_id = $3
		  and not $4::boolean and token_id is null and session is null)`
	olderHold = `select count(*) from (select agreed_at from answer_agreements where login = $1 and answer_event_id = $2 for update) held`
	olderList = `
		with page as (
			select g.ask_id, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session, count(*) over () as total
			from answer_agreements g
			where g.login = $1 and ($2::uuid[] is null or g.ask_id = any($2::uuid[]))
			order by g.agreed_at desc, g.answer_event_id desc
			limit $3 offset $4
		)
		select coalesce(string_agg(g.answer_event_id || ' ' || a.question || ' ' || coalesce(g.token_id, 'the person'), ', ' order by g.agreed_at desc, g.answer_event_id desc), '')
		from page g join asks a on a.id = g.ask_id`
)

func TestTheOlderBuildsAnswerStatementsRunOnTheView(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, agreementsVersion-1)
	seedAgreementQuestions(t, database)
	older, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer older.Close(context.WithoutCancel(ctx))
	for name, statement := range map[string]string{"agree": olderAgree, "withdraw": olderWithdraw, "hold": olderHold, "list": olderList} {
		if _, err := older.Prepare(ctx, name, statement); err != nil {
			t.Fatalf("prepare %s on the old table: %v", name, err)
		}
	}
	question, at := agreementQuestion(1), "2027-01-01T00:00:00Z"
	agree := func(event int, token any, want string) {
		t.Helper()
		var maker string
		if err := older.QueryRow(ctx, "agree", "carol", question, event, at, token, token).Scan(&maker); err != nil || maker != want {
			t.Fatalf("agree with answer %d through %v names %q (%v), want %q", event, token, maker, err, want)
		}
	}
	withdraw := func(event int, person bool, removed, kept int) {
		t.Helper()
		var gotRemoved, gotKept int
		if err := older.QueryRow(ctx, "withdraw", "carol", event, question, person).Scan(&gotRemoved, &gotKept); err != nil || gotRemoved != removed || gotKept != kept {
			t.Fatalf("take back answer %d removes %d and keeps %d (%v), want %d and %d", event, gotRemoved, gotKept, err, removed, kept)
		}
	}
	list := func(want string) {
		t.Helper()
		var got string
		if err := older.QueryRow(ctx, "list", "carol", nil, 10, 0).Scan(&got); err != nil || got != want {
			t.Fatalf("the list is %q (%v), want %q", got, err, want)
		}
	}
	agree(1, nil, "the person")
	agree(2, "token", "token")
	migrateAgreements(t, database)

	agree(1, "token", "the person")
	agree(2, nil, "the person")
	agree(3, "token", "token")
	agree(4, "token", "token")
	list("4 Which lane? token, 3 Which lane? token, 2 Which lane? the person, 1 Which lane? the person")
	var held int
	if err := older.QueryRow(ctx, "hold", "carol", 3).Scan(&held); err != nil || held != 1 {
		t.Fatalf("a row lock through the view holds %d rows (%v), want 1", held, err)
	}
	withdraw(1, false, 0, 1)
	withdraw(3, false, 1, 0)
	withdraw(2, true, 1, 0)
	list("4 Which lane? token, 1 Which lane? the person")
	contentWant(t, database, `select string_agg(login || ' ' || answer_event_id || ' ' || project_key, ', ' order by answer_event_id) from agreements`, "carol 1 SEEDA, carol 4 SEEDA")
	contentExec(t, database, `delete from asks where id = $1`, question)
	if rows := countRowSecurityRows(t, database, "agreements", "true"); rows != 0 {
		t.Errorf("the deleted question leaves %d agreements", rows)
	}
}

func TestTheRenameKeepsEachAgreementWithAnAnswer(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, agreementsVersion-1)
	seedAgreementQuestions(t, database)
	contentExec(t, database, `insert into answer_agreements (login, ask_id, answer_event_id, answer_at, agreed_at, token_id, session) values
		('carol', $1, 1, '2026-12-01', '2026-12-02', null, null), ('carol', $1, 2, '2026-12-03', '2026-12-04', 'token', null),
		('dave', $1, 2, '2026-12-03', '2026-12-05', null, 'session')`, agreementQuestion(1))
	read := func(from string) string {
		t.Helper()
		return readText(t, database, `select jsonb_agg(to_jsonb(held) order by login, answer_event_id)::text from
			(select login, ask_id, answer_event_id, answer_at, agreed_at, token_id, session, project_key from `+from+`) held`)
	}
	before := read("answer_agreements")
	if strings.Count(before, `"project_key": "SEEDA"`) != 3 {
		t.Fatalf("the seeded agreements are %s, want three with the project of their question", before)
	}
	migrateAgreements(t, database)
	for _, relation := range []string{"agreements", "answer_agreements"} {
		if after := read(relation); after != before {
			t.Errorf("after the migration %s holds\n%s\nwant\n%s", relation, after, before)
		}
	}
	contentWant(t, database, `select count(*)::text from agreements where owner is not null or parties is not null`, "0")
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
	const storedThrough = `insert into %s (login, ask_id, answer_event_id, answer_at) select '%s', id, right(id::text, 12)::bigint, now() from asks`
	t.Run("before and after the first fill", func(t *testing.T) {
		t.Parallel()
		database := openMigratedTestStore(t, agreementsVersion-1)
		seedAgreementKeyCases(t, database)
		contentExec(t, database, fmt.Sprintf(storedThrough, "answer_agreements", "stored"))
		migrateAgreements(t, database)
		contentExec(t, database, fmt.Sprintf(storedThrough, "agreements", "table"))
		contentExec(t, database, fmt.Sprintf(storedThrough, "answer_agreements", "view"))
		contentExec(t, database, `insert into agreements (login, artifact_id, block_id, text_sha256, changed_version) values
			('carol', $1, 'document', 's1', 1), ('carol', $2, 'file', 's1', 1)`, agreementDocument, agreementSessionFile)
		want := []string{"1 SEEDA/-", "2 -/person:who agreed", "3 -/-", "4 -/-", "5 SEEDA/-", "6 -/-", "document -/-", "file -/person:who agreed"}
		wantAgreementKeys(t, database, "before the fill", "1-6df", want...)
		contentExec(t, database, `update agreements set agreed_at = agreed_at`)
		wantAgreementKeys(t, database, "after an update before the fill", "1-6df", want...)
		migrateAbove(t, database, agreementsDocumentsVersion, latestVersion)
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
			t.Fatal(err)
		}
		want = []string{"1 SEEDA/-", "2 -/person:who agreed", "3 SEEDA/-", "4 SEEDA/-", "5 SEEDA/-", "6 -/person:who agreed", "document SEEDA/-", "file -/person:who agreed"}
		wantAgreementKeys(t, database, "after the fill", "1-6df", want...)
		contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'words', '[{"kind":"user","id":"carol"}]')`, agreementSessionIsIn)
		contentWant(t, database, `select coalesce(subject_project, owner) from artifacts where id = '`+agreementSessionIsIn+`'`, "person:carol")
		want[4] = "5 -/person:who agreed"
		wantAgreementKeys(t, database, "after the file of the fifth question left its project", "1-6df", want...)
	})
	t.Run("after a fill that ended", func(t *testing.T) {
		t.Parallel()
		database := openMigratedTestStore(t, agreementsVersion-1)
		seedAgreementKeyCases(t, database)
		contentExec(t, database, fmt.Sprintf(storedThrough, "answer_agreements", "stored"))
		contentExec(t, database, `insert into key_fills (table_name, started_at, done_at) select name, now(), now() from unnest(array['artifacts', 'asks', 'answer_agreements']) name`)
		migrateAgreements(t, database)
		contentExec(t, database, fmt.Sprintf(storedThrough, "agreements", "table"))
		contentExec(t, database, fmt.Sprintf(storedThrough, "answer_agreements", "view"))
		wantAgreementKeys(t, database, "after an ended fill", "12", "1 SEEDA/-", "2 -/person:who agreed")
	})
}

func TestAnAgreementIsReadByThoseWhoMayReadItsThing(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, agreementsVersion-1)
	seedAgreementKeyCases(t, database)
	contentExec(t, database, `update artifacts set name = name where id = $1`, agreementDocument)
	migrateAgreements(t, database)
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
		if _, err := tx.Exec(t.Context(), `insert into answer_agreements (login, ask_id, answer_event_id, answer_at, session) values ('carol', $1, 1, now(), 'agent'), ('carol', $2, 2, now(), 'agent')`,
			agreementQuestion(1), agreementQuestion(2)); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into agreements (login, artifact_id, block_id, text_sha256, changed_version, session) values ('carol', $1, 'document', 's1', 1, 'agent')`, agreementDocument)
		return err
	})
	wantAgreementKeys(t, database, "written through a credential of another project", "1-6d", "1 SEEDA/-", "2 -/person:who agreed", "document SEEDA/-")
	finds := func(who string, viewer Viewer, table, view string) {
		t.Helper()
		as(viewer, func(tx pgx.Tx) error {
			var gotTable, gotView string
			if err := tx.QueryRow(t.Context(), `select
				(select coalesce(string_agg(coalesce(answer_event_id::text, block_id), ' ' order by id), 'none') from agreements),
				(select coalesce(string_agg(answer_event_id::text, ' ' order by answer_event_id), 'none') from answer_agreements)`).Scan(&gotTable, &gotView); err != nil {
				return err
			}
			if gotTable != table || gotView != view {
				t.Errorf("%s finds %s in the table and %s in the view, want %s and %s", who, gotTable, gotView, table, view)
			}
			return nil
		})
	}
	finds("a member of the private project", Viewer{Person: "erin", Sees: []string{"SEEDA"}}, "1 document", "1")
	finds("a full member from outside it", Viewer{Person: "dave", Sees: []string{"SEEDB"}, Open: true}, "2", "2")
	finds("the person who agreed, limited and from outside", Viewer{Person: "carol", Sees: []string{"SEEDB"}}, "2", "2")
	finds("another limited person from outside", Viewer{Person: "dave", Sees: []string{"SEEDB"}}, "none", "none")
}
