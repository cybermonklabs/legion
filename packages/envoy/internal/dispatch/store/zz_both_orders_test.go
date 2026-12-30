package store

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

var lateOnes = []string{"20261221080933", "20261222230001", "20261222230002", "20261222230003", "20261222230004", "20261222230005", "20261222230006", "20261222230007", "20261222230008", "20261222230009", "20261223070000", "20261223070001", "20261223070002", "20261223070100", "20261223213700", "20261228233500"}

func TestScratchBothOrdersEndTheSame(t *testing.T) {
	ctx := t.Context()
	early := fstest.MapFS{}
	left := 0
	if err := fs.WalkDir(migrationFiles, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		for _, version := range lateOnes {
			if strings.HasPrefix(entry.Name(), version+"_") {
				if strings.HasSuffix(entry.Name(), ".up.sql") {
					left++
				}
				return nil
			}
		}
		data, err := fs.ReadFile(migrationFiles, path)
		early[path] = &fstest.MapFile{Data: data}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if left != len(lateOnes) {
		t.Fatalf("left out %d migrations, want %d", left, len(lateOnes))
	}
	inOrder, late := openEmptyTestStore(t), openEmptyTestStore(t)
	if err := inOrder.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := late.MigrateSet(ctx, early); err != nil {
		t.Fatal(err)
	}
	if err := late.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("order of the last versions applied late: %s", readText(t, late, `select string_agg(version::text, ' ' order by applied_at, version) from (select version, applied_at from schema_migrations order by applied_at desc, version desc limit 18) v`))
	a, b := publicFunctionRights(t, inOrder, `true`), publicFunctionRights(t, late, `true`)
	if diff := dbcompare.SchemaDiff(a, b); diff != "" {
		t.Errorf("the rights of functions differ, in order (-) and late (+):\n%s", diff)
	}
	t.Logf("compared %d functions; owner-run: %s", strings.Count(a, "\n")+1, readText(t, late, `select string_agg(p.proname, ' ' order by p.proname) from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prosecdef and p.proname like 'meaning%'`))
	if diff := dbcompare.SchemaDiff(schemaDump(t, inOrder.Pool.Config().ConnString()), schemaDump(t, late.Pool.Config().ConnString())); diff != "" {
		t.Logf("SCHEMA differs, in order (-) and late (+):\n%s", diff)
	} else {
		t.Logf("SCHEMA equal")
	}
}
