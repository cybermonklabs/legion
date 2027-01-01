package store

import (
	"crypto/sha256"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	planValuesVersion   = 20261225215433
	planValuesFile      = "20261225215433_search_omit_plan_bindings.up.sql"
	planValuesBefore    = 20261225214125
	planValuesFirstText = "testdata/20261225215433_search_omit_plan_bindings.9f883bad.up.sql"
	planValuesRepair    = "20261229185600_search_keep_plan_values.up.sql"

	planSearchPlan   = "00000000-0000-4000-8000-000000000001"
	planSearchNotes  = "00000000-0000-4000-8000-000000000002"
	planSearchAsked  = "00000000-0000-4000-8000-000000000003"
	planSearchJoined = "00000000-0000-4000-8000-000000000004"
	planSearchTask   = ":::plan_task{#build needs=\"dispatch://PRIV-1/artifact/plan-md#b-umbraflint\" " +
		"owner=\"literal issue=\" issue=\"dispatch://ZKADJACENT-2\" role=\"implementer\"}\nSearch the cinnabar compass.\n:::\n"
	planSearchFencedAsk       = "```\n:::ask{#q1}\n```\n\n"
	planSearchAskEnding       = ":::ask{#q1}\nWhich one? :::"
	planSearchTaskAroundAnAsk = "```\n:::plan_task:::ask{#q}:::{#build needs=\"dispatch://PRIV-1/artifact/plan-md#b-umbraflint\" " +
		"issue=\"dispatch://ZKADJACENT-2\"}\n```\n"

	planHistoryInsert = `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
		select 'issue', i.key, i.key, i.project_key, v.number, v.number, v.created_at, i.title, 'event', v.artifact_id, v.number,
			issue_search_vector(i.key, i.title, v.markdown)
		from artifact_versions v join artifacts a on a.id = v.artifact_id join issues i on i.key = a.issue_key
		where v.artifact_id = $1 and v.number = $2`
)

var planSearchTypedWords = []string{"umbraflint", "zkadjac"}

func TestSearchKeepsTheNeedsAndIssueOfAPlanInEveryHistoryOfADatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	fresh := openMigratedTestStore(t, latestVersion)
	seedPlansBeforeTheChange(t, fresh)
	seedPlansAfterTheChange(t, fresh)
	seedSearchItemsExec(t, fresh, "the issue's words, which only a write of its title builds", `update issues set title = title`)
	drainSearchItems(t, fresh)
	want := planSearchRows(t, fresh)
	placesWithoutATask := []string{"function", "notes version 2", "notes version 4", "notes document_search", "notes item text", "notes item search"}
	for place, value := range want {
		for _, word := range planSearchTypedWords {
			if strings.Contains(strings.ToLower(value), word) == slices.Contains(placesWithoutATask, place) {
				t.Errorf("%s must hold %q exactly where its author typed it: %s", place, word, value)
			}
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	same := func(t *testing.T, db *Store) {
		t.Helper()
		got := planSearchRows(t, db)
		for _, place := range slices.Sorted(maps.Keys(want)) {
			if got[place] != want[place] {
				t.Errorf("%s holds\n%s\nwant what a fresh database holds\n%s", place, got[place], want[place])
			}
		}
		if len(got) != len(want) {
			t.Errorf("read %d places, want the %d of a fresh database", len(got), len(want))
		}
	}

	t.Run("a database that never ran the first text keeps its rows untouched", func(t *testing.T) {
		t.Parallel()
		db := openMigratedTestStore(t, planValuesBefore)
		seedPlansBeforeTheChange(t, db)
		if locks := tableLocksOf(t, db, planValuesFile); locks != "" {
			t.Errorf("the edited file takes %s, want no lock", locks)
		}
		stored := planSearchRowVersions(t, db)
		if err := db.MigrateThrough(ctx, planValuesVersion); err != nil {
			t.Fatal(err)
		}
		if now := planSearchRowVersions(t, db); !maps.Equal(now, stored) {
			t.Errorf("the edited file wrote search rows: %v, want %v", now, stored)
		}
		seedPlansAfterTheChange(t, db)
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		repair, err := migrationFiles.ReadFile("migrations/" + planValuesRepair)
		if err != nil {
			t.Fatal(err)
		}
		if locked, err := pgmigrate.FirstLockTables(ctx, db.Pool, string(repair)); err != nil || len(locked) != 0 {
			t.Errorf("the runner locks %v before the later migration (read: %v), want no table", locked, err)
		}
		if locks := tableLocksOf(t, db, planValuesRepair); locks != "" {
			t.Errorf("the later migration takes %s where nothing is to repair, want no lock", locks)
		}
		stored = planSearchRowVersions(t, db)
		applyMigrationFile(t, db, planValuesRepair)
		if now := planSearchRowVersions(t, db); !maps.Equal(now, stored) {
			t.Errorf("the later migration wrote search rows where nothing was to repair: %v, want %v", now, stored)
		}
		drainSearchItems(t, db)
		same(t, db)
	})

	t.Run("a database that ran the first text gets the values back", func(t *testing.T) {
		t.Parallel()
		db := openPlansAfterTheFirstText(t)
		for place, value := range planSearchRows(t, db) {
			if strings.HasPrefix(place, "asked item ") {
				continue
			}
			for _, word := range planSearchTypedWords {
				if strings.Contains(strings.ToLower(value), word) {
					t.Fatalf("the first text left %q in %s, so this database shows no repair: %s", word, place, value)
				}
			}
		}
		untouched := planSearchRowVersions(t, db)
		if untouched["history mark 2"] == "" {
			t.Fatal("no history row is narrowed when the repair starts, so this database shows no mark that it clears")
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		repaired := planSearchRowVersions(t, db)
		if repaired["history mark 2"] != "" {
			t.Error("a history row that the repair wrote whole is still marked as narrowed")
		}
		for _, place := range []string{"notes version 2", "notes version 4"} {
			if repaired[place] != untouched[place] {
				t.Errorf("the repair wrote %s, whose text holds no plan task", place)
			}
		}
		t.Run("before the queue is drained", func(t *testing.T) { same(t, db) })
		drainSearchItems(t, db)
		same(t, db)
	})
}

func TestTheRepairOfPlanSearchKeepsWhatAnOpenWriterCommits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	for _, start := range []struct {
		name string
		open func(*testing.T) *Store
	}{
		{"its words were dropped", openPlansAfterTheFirstText},
		{"its words were still there", func(t *testing.T) *Store {
			db := openAtTheFirstText(t, func(t *testing.T, db *Store) {
				seedPlanIssue(t, db)
				seedSearchItemsVersion(t, db, planSearchPlan, 1, planSearchAskEnding+planSearchTask)
				drainSearchItems(t, db)
			})
			for _, word := range planSearchTypedWords {
				if issue := planSearchRows(t, db)["issue"]; !strings.Contains(strings.ToLower(issue), word) {
					t.Fatalf("the first text took %q out of the issue, so its words were not still there: %s", word, issue)
				}
			}
			return db
		}},
	} {
		t.Run("a title that changes while the repair runs keeps its words where "+start.name, func(t *testing.T) {
			t.Parallel()
			db := start.open(t)
			repairBehind(t, db, func(rename pgx.Tx) error {
				_, err := rename.Exec(ctx, `update issues set title = 'Tamarack task plan'`)
				return err
			}, nil)
			drainSearchItems(t, db)
			got := planSearchRows(t, db)
			for _, place := range []string{"issue", "issue item text", "issue item search"} {
				for _, word := range append([]string{"tamarack"}, planSearchTypedWords...) {
					if !strings.Contains(strings.ToLower(got[place]), word) {
						t.Errorf("%s lacks %q: %s", place, word, got[place])
					}
				}
			}
		})
	}

	for _, batch := range []struct {
		name, takeCursor string
		committedCursor  bool
	}{
		{"the first batch of the keyword fill", `insert into search_text_versions_fill (id, event_id, rules) values (1, 0, $1)`, false},
		{"a later batch of the keyword fill", `select from search_text_versions_fill where id = 1 and rules = $1 for update`, true},
	} {
		t.Run("history that "+batch.name+" writes while the repair runs keeps its words", func(t *testing.T) {
			t.Parallel()
			db := openAtTheFirstText(t, func(t *testing.T, db *Store) {
				seedPlanIssue(t, db)
				seedSearchItemsVersion(t, db, planSearchPlan, 1, planSearchTask)
				if batch.committedCursor {
					seedFillCursor(t, db)
				}
			})
			repairBehind(t, db, func(fill pgx.Tx) error {
				if _, err := fill.Exec(ctx, batch.takeCursor, TextVersionsRules); err != nil {
					return err
				}
				_, err := fill.Exec(ctx, planHistoryInsert, planSearchPlan, 1)
				return err
			}, func(fill pgx.Tx) error {
				_, err := fill.Exec(ctx, `update search_text_versions_fill set event_id = 1 where id = 1`)
				return err
			})
			got := planSearchRows(t, db)["history 1"]
			for _, word := range planSearchTypedWords {
				if !strings.Contains(strings.ToLower(got), word) {
					t.Errorf("the history row lacks %q: %s", word, got)
				}
			}
		})
	}
}

func repairBehind(t *testing.T, db *Store, write, finish func(pgx.Tx) error) {
	t.Helper()
	ctx := t.Context()
	statements, err := migrationFiles.ReadFile("migrations/" + planValuesRepair)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if err := write(writer); err != nil {
		t.Fatal(err)
	}
	conn := connectForTest(t, ctx, db)
	repair, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	repairPID := conn.PgConn().PID()
	repaired, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		defer repair.Rollback(ctx)
		_, err := repair.Exec(ctx, string(statements))
		if err == nil {
			err = repair.Commit(ctx)
		}
		repaired <- err
	}()
	defer func() {
		writer.Rollback(ctx)
		testwait.Receive(t, "the repair to end", ended)
	}()
	repairErr, early := awaitBlockedBy(t, db, BackendPID(writer), repairPID, repaired)
	if early {
		t.Error("the repair ended before the open write it had to wait for")
	}
	if finish != nil {
		if err := finish(writer); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !early {
		repairErr = testwait.Receive(t, "the repair to follow the committed write", repaired)
	}
	if repairErr != nil {
		t.Fatal(repairErr)
	}
}

func openPlansAfterTheFirstText(t *testing.T) *Store {
	t.Helper()
	db := openAtTheFirstText(t, seedPlansBeforeTheChange)
	seedPlansAfterTheChange(t, db)
	return db
}

func openAtTheFirstText(t *testing.T, seed func(*testing.T, *Store)) *Store {
	t.Helper()
	firstText, err := os.ReadFile(planValuesFirstText)
	if err != nil {
		t.Fatal(err)
	}
	db := openMigratedTestStore(t, planValuesBefore)
	seed(t, db)
	if err := db.migrate(t.Context(), migrationsWithText(t, planValuesVersion, planValuesFile, firstText)); err != nil {
		t.Fatalf("migrate with the first text: %v", err)
	}
	return db
}

func seedPlanIssue(t *testing.T, db *Store) string {
	t.Helper()
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Existing task plan")
	seedSearchItemsExec(t, db, "the plan", `insert into artifacts
		(id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
		($1, $2, 'SRCH', 'plan', 'plan.md', 'doc', true, $3)`, planSearchPlan, issue, searchItemsAlice)
	return issue
}

func seedFillCursor(t *testing.T, db *Store) {
	t.Helper()
	seedSearchItemsExec(t, db, "the keyword fill's cursor", `insert into search_text_versions_fill (id, event_id, rules) values (1, 0, $1)`, TextVersionsRules)
}

func seedPlansBeforeTheChange(t *testing.T, db *Store) {
	t.Helper()
	issue := seedPlanIssue(t, db)
	seedSearchItemsExec(t, db, "three other documents", `insert into artifacts
		(id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
		($1, $4, 'SRCH', 'notes', 'notes.md', 'doc', false, $5), ($2, $4, 'SRCH', 'asked', 'asked.md', 'doc', false, $5),
		($3, $4, 'SRCH', 'joined', 'joined.md', 'doc', false, $5)`,
		planSearchNotes, planSearchAsked, planSearchJoined, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, planSearchPlan, 1, planSearchTask)
	seedPlanHistory(t, db, 1)
	seedSearchItemsVersion(t, db, planSearchPlan, 2, planSearchFencedAsk+planSearchTask)
	seedSearchItemsVersion(t, db, planSearchAsked, 1, planSearchFencedAsk+planSearchTask)
	seedPlanHistory(t, db, 2)
	seedSearchItemsVersion(t, db, planSearchNotes, 1, planSearchTask)
	drainSearchItems(t, db)
	seedSearchItemsVersion(t, db, planSearchNotes, 2, "No task here. Search larch needles.")

	delta, err := json.Marshal([]any{planSearchTask})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(planSearchTask))
	seedSearchItemsExec(t, db, "the plan's first version as a delta", `
		with v as (update artifact_versions set markdown = null where artifact_id = $1 and number = 1 returning id)
		insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version)
		select id, 2, 2, $2::jsonb, $3, $4, 1 from v`, planSearchPlan, string(delta), sum[:], len(planSearchTask))
	seedFillCursor(t, db)
	narrowPlanHistory(t, db, 1)
}

func seedPlansAfterTheChange(t *testing.T, db *Store) {
	t.Helper()
	seedSearchItemsVersion(t, db, planSearchPlan, 3, "Future revision.\n\n"+planSearchTask)
	seedPlanHistory(t, db, 3)
	narrowPlanHistory(t, db, 2)
	seedSearchItemsVersion(t, db, planSearchNotes, 3, planSearchAskEnding+planSearchTask)
	seedSearchItemsVersion(t, db, planSearchJoined, 1, planSearchTaskAroundAnAsk)
	drainSearchItems(t, db)
	seedSearchItemsVersion(t, db, planSearchNotes, 4, "Again no task. Search spruce needles.")
}

func seedPlanHistory(t *testing.T, db *Store, version int) {
	t.Helper()
	seedSearchItemsExec(t, db, "a history row of the issue", planHistoryInsert, planSearchPlan, version)
}

func narrowPlanHistory(t *testing.T, db *Store, version int) {
	t.Helper()
	seedSearchItemsExec(t, db, "a narrowed history row", `
		with narrowed as (update search_text_versions h set search = ts_filter(h.search, '{a}') || strip(v.search)
			from artifact_versions v where v.artifact_id = $1 and v.number = $2 and h.event_seq = $2 returning h.id, h.event_seq)
		insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token)
		select n.id, n.event_seq, 'version', f.token from narrowed n, search_text_versions_fill f where f.id = 1`, planSearchPlan, version)
}

func tableLocksOf(t *testing.T, db *Store, file string) string {
	t.Helper()
	statements, err := migrationFiles.ReadFile("migrations/" + file)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := connectForTest(t, t.Context(), db).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), string(statements)); err != nil {
		t.Fatalf("run %s: %v", file, err)
	}
	var locks string
	if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(l.mode || ' on ' || c.relname, ', ' order by c.relname, l.mode), '')
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.relnamespace = 'public'::regnamespace`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	return locks
}

func planSearchRows(t *testing.T, db *Store) map[string]string {
	t.Helper()
	return planSearchPlaces(t, db, `
		select a.slug || ' version ' || v.number, v.search::text
			from artifact_versions v join artifacts a on a.id = v.artifact_id
		union all select a.slug || ' document_search', d.number || ' ' || d.search::text
			from document_search d join artifacts a on a.id = d.artifact_id
		union all select 'issue', search::text from issues
		union all select coalesce(a.slug, s.kind) || ' item ' || form.name, form.value
			from search_items s left join artifacts a on a.id::text = s.id
			cross join lateral (values ('text', s.text), ('search', s.search::text)) form (name, value)
		union all select 'history ' || h.event_seq, (case when m.spec_vector = 'version'
				then `+TextVersionPartsOf("h.search", "v.search").Whole()+` else h.search end)::text
			from search_text_versions h join artifact_versions v on v.artifact_id = h.spec_artifact_id and v.number = h.spec_version
			left join search_text_versions_spec m on m.id = h.id and m.event_seq = h.event_seq
				and m.fill_token = (select f.token from search_text_versions_fill f where f.id = 1)
		union all select 'history ' || event_seq || ' matched words', strip(search)::text from search_text_versions
		union all select 'function', pg_get_functiondef('search_document_text(text)'::regprocedure) ||
			coalesce(' beside ' || to_regprocedure('search_without_plan_bindings(text)')::text, '')`)
}

func planSearchRowVersions(t *testing.T, db *Store) map[string]string {
	t.Helper()
	return planSearchPlaces(t, db, `
		select a.slug || ' version ' || v.number, v.xmin::text from artifact_versions v join artifacts a on a.id = v.artifact_id
		union all select a.slug || ' document_search', d.xmin::text from document_search d join artifacts a on a.id = d.artifact_id
		union all select 'issue', xmin::text from issues
		union all select s.kind || ' item ' || s.id, s.xmin::text from search_items s
		union all select 'history ' || event_seq, xmin::text from search_text_versions
		union all select 'history mark ' || event_seq, xmin::text from search_text_versions_spec`)
}

func planSearchPlaces(t *testing.T, db *Store, query string) map[string]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	places := map[string]string{}
	for rows.Next() {
		var place, value string
		if err := rows.Scan(&place, &value); err != nil {
			t.Fatal(err)
		}
		places[place] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return places
}
