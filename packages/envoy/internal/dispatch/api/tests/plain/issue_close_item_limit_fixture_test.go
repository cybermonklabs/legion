//go:build testhooks

package plain_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const closeFixtureMode = "DISPATCH_FULL_CLOSE_FIXTURE"

var closeTemplateNames = map[string]string{
	"TestAnIssueClosesBesideNewBlocksAtTheItemLimit":            "close_full_new_blocks",
	"TestAnIssueClosesBesideADocumentAtTheItemLimit":            "close_full_settled",
	"TestACloseBesideAFullVerificationReadsTheWordsOfItsChecks": "close_full_check_words",
	"TestACloseBesideAFullVerificationTakesOtherBranches":       "close_full_check_branches",
}

type fullCloseFixture struct {
	database *store.Store
	building bool
	issue    string
	document string
	before   []byte
}

func openFullCloseFixture(t *testing.T) *fullCloseFixture {
	t.Helper()
	mode := os.Getenv(closeFixtureMode)
	if mode == "" {
		if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
			t.Fatalf("%s is missing from the Bazel test service", closeFixtureMode)
		}
		return nil
	}
	name := closeTemplateNames[t.Name()]
	if name == "" {
		t.Fatalf("no full-document template for %s", t.Name())
	}
	switch mode {
	case "build":
		database := storetest.Open(t)
		var source string
		if err := database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&source); err != nil {
			t.Fatalf("read the full-document template's source: %v", err)
		}
		fixture := &fullCloseFixture{database: database, building: true}
		t.Cleanup(func() {
			if !t.Failed() {
				fixture.saveTemplate(t, source, name)
			}
		})
		return fixture
	case "read":
		admin := closeFixtureAdmin(t, t.Context())
		defer admin.Close(t.Context())
		fixture := new(fullCloseFixture)
		if err := admin.QueryRow(t.Context(), `select issue, document, dump from public.full_close_fixture_dumps where name = $1`, name).
			Scan(&fixture.issue, &fixture.document, &fixture.before); err != nil {
			t.Fatalf("read the live fixture dump for %s: %v", name, err)
		}
		fixture.database = storetest.OpenSnapshotTemplate(t, name)
		return fixture
	default:
		t.Fatalf("%s has unknown value %q", closeFixtureMode, mode)
		return nil
	}
}

func (fixture *fullCloseFixture) requireExactDump(t *testing.T) {
	t.Helper()
	name := closeTemplateNames[t.Name()]
	changed, err := fixture.database.Pool.Exec(t.Context(), `
		update doc_updates set update = set_byte(update, 0, get_byte(update, 0) # 1)
		where artifact_id = $1::uuid and version = (
			select max(version) from doc_updates where artifact_id = $1::uuid
		)`, fixture.document)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("comparison control changed %d document update rows, want one: %v", changed.RowsAffected(), err)
	}
	began := time.Now()
	if !bytes.Equal(fixture.before, fullCloseDump(t, fixture.database)) {
		t.Fatalf("the clone of %s differs from the live fill's database dump", name)
	}
	t.Logf("compared the clone of %s with the live fixture dump in %s", name, time.Since(began).Round(time.Millisecond))
	fixture.before = nil
}

func (fixture *fullCloseFixture) capture(t *testing.T, issue, document string) bool {
	t.Helper()
	if fixture == nil || !fixture.building {
		return false
	}
	fixture.issue = issue
	fixture.document = document
	began := time.Now()
	fixture.before = fullCloseDump(t, fixture.database)
	t.Logf("dumped the live full-document fixture in %s", time.Since(began).Round(time.Millisecond))
	return true
}

func (fixture *fullCloseFixture) saveTemplate(t *testing.T, source, name string) {
	t.Helper()
	if fixture.issue == "" || fixture.document == "" || len(fixture.before) == 0 {
		t.Fatalf("the full-document close case did not capture %s", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	fixture.database.Pool.Close()
	admin := closeFixtureAdmin(t, ctx)
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `create table if not exists public.full_close_fixture_dumps (
		name text primary key, issue text not null, document text not null, dump bytea not null)`); err != nil {
		t.Fatalf("create the close fixture dump table: %v", err)
	}
	template, original := pgx.Identifier{name}.Sanitize(), pgx.Identifier{source}.Sanitize()
	if _, err := admin.Exec(ctx, `create database `+template+` template `+original+` strategy file_copy allow_connections false`); err != nil {
		t.Fatalf("save the builder's database as full-document template %s: %v", name, err)
	}
	if _, err := admin.Exec(ctx, `insert into public.full_close_fixture_dumps (name, issue, document, dump) values ($1, $2, $3, $4)`,
		name, fixture.issue, fixture.document, fixture.before); err != nil {
		t.Fatalf("save the live fixture dump for %s: %v", name, err)
	}
}

func verifyFullCloseTemplates() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := pgx.Connect(ctx, os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		return fmt.Errorf("open the close fixture's administrator database from %s", storetest.DatabaseURLEnv)
	}
	defer admin.Close(ctx)
	var count int
	if err := admin.QueryRow(ctx, `select count(*) from public.full_close_fixture_dumps`).Scan(&count); err != nil {
		return fmt.Errorf("count the live fixture dumps: %w", err)
	}
	if count != len(closeTemplateNames) {
		return fmt.Errorf("captured %d full-document fixtures, want %d", count, len(closeTemplateNames))
	}
	for _, name := range closeTemplateNames {
		var found bool
		if err := admin.QueryRow(ctx, `select exists (
			select from public.full_close_fixture_dumps f join pg_database d on f.name = d.datname
			where f.name = $1 and not d.datallowconn and f.issue <> '' and f.document <> '' and octet_length(f.dump) > 0
		)`, name).Scan(&found); err != nil {
			return fmt.Errorf("verify the full-document template %s: %w", name, err)
		}
		if !found {
			return fmt.Errorf("missing sealed full-document template or live dump for %s", name)
		}
	}
	fmt.Fprintf(os.Stderr, "saved %d sealed full-document templates and their live dumps\n", count)
	return nil
}

func closeFixtureAdmin(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	connection, err := pgx.Connect(ctx, os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		t.Fatal("open the close fixture's administrator database")
	}
	return connection
}

func fullCloseDump(t *testing.T, database *store.Store) []byte {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the full-document fixture dump: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local timezone = 'UTC'; set local datestyle = 'ISO, YMD';
		set local search_path = pg_catalog;
		set local intervalstyle = 'postgres'; set local extra_float_digits = 3; set local bytea_output = 'hex'`); err != nil {
		t.Fatalf("set the full-document fixture dump format: %v", err)
	}
	rows, err := tx.Query(ctx, `select format('%I.%I', n.nspname, c.relname), c.relkind::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p', 'm', 'S') and not c.relispartition
		and n.nspname not in ('pg_catalog', 'information_schema')
		and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%'
		order by 1`)
	if err != nil {
		t.Fatalf("list the full-document fixture relations: %v", err)
	}
	type relation struct {
		Name string
		Kind string
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
	if err != nil || len(relations) == 0 {
		t.Fatalf("read the full-document fixture relation list: %d relations, %v", len(relations), err)
	}
	var output bytes.Buffer
	writer, err := gzip.NewWriterLevel(&output, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	encode := json.NewEncoder(writer)
	encode.SetEscapeHTML(false)
	for _, rel := range relations {
		query := "select (t.*)::text from " + rel.Name + " t"
		switch rel.Kind {
		case "S":
			query = "select jsonb_build_array(last_value, is_called)::text from " + rel.Name
		case "r":
			query = "select (t.*)::text from only " + rel.Name + " t"
		}
		values, err := tx.Query(ctx, query)
		if err != nil {
			t.Fatalf("read the full-document fixture's %s: %v", rel.Name, err)
		}
		contents, err := pgx.CollectRows(values, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect the full-document fixture's %s: %v", rel.Name, err)
		}
		slices.Sort(contents)
		if err := encode.Encode(rel); err != nil {
			t.Fatal(err)
		}
		if err := encode.Encode(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("compress the full-document fixture dump: %v", err)
	}
	return output.Bytes()
}
