package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The variables of a seeded template's Bazel action (//bazel/postgres:defs.bzl,
// postgres_seeded_template) and of the tests that restore its dump: the file the writer writes the
// made keys to, the directory of the change base's set, which no variable names for the embedded
// set, and the runfiles paths of the two dumps (BUILD.bazel).
const (
	seededTemplateKeys       = "DISPATCH_SEEDED_TEMPLATE_KEYS"
	seededTemplateSet        = "DISPATCH_SEEDED_TEMPLATE_SET"
	embeddedSeededTemplate   = "DISPATCH_EMBEDDED_SEEDED_TEMPLATE"
	changeBaseSeededTemplate = "DISPATCH_CHANGE_BASE_SEEDED_TEMPLATE"
	seededTemplateDatabase   = "dispatch_seeded_template"
)

// madeKey is a made key as a restore keeps it, by its table's schema and name and its own name,
// with the statement that made it.
type madeKey struct {
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	Constraint string `json:"constraint"`
	Statement  string `json:"statement"`
}

// seededTemplateMade is the file a seeded template's writer writes beside the dump: the digest of
// the set it migrated (migrationSetDigest), so that a test restores only the template of its own
// set, and the made keys.
type seededTemplateMade struct {
	Set  string    `json:"set"`
	Keys []madeKey `json:"keys"`
}

// writeSeededTemplate is the store test binary as the writer of a seeded template's Bazel action:
// on the server DISPATCH_TEST_DATABASE_URL names, it migrates and seeds dispatch_seeded_template
// through the set as seededTemplateOf does without a dump, and writes the set's digest and the made
// keys to the file keys names. It returns the binary's exit code.
func writeSeededTemplate(keys string) int {
	if err := seedTemplateDatabase(context.Background(), keys); err != nil {
		fmt.Fprintf(os.Stderr, "the seeded template's writer: %v\n", err)
		return 1
	}
	return 0
}

func seedTemplateDatabase(ctx context.Context, keys string) error {
	admin, err := url.Parse(os.Getenv("DISPATCH_TEST_DATABASE_URL"))
	if err != nil {
		return errors.New("DISPATCH_TEST_DATABASE_URL does not parse")
	}
	set := fs.FS(migrationFiles)
	if dir := os.Getenv(seededTemplateSet); dir != "" {
		if set, err = readMigrationsDirectory(dir); err != nil {
			return fmt.Errorf("read the set in %s: %w", dir, err)
		}
	}
	digest, err := setDigest(set)
	if err != nil {
		return err
	}
	for _, statement := range []string{"create database " + seededTemplateDatabase, testdb.WithoutJIT(seededTemplateDatabase)} {
		if err := execOnAdmin(ctx, *admin, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	store, err := Open(ctx, databaseOn(*admin, seededTemplateDatabase))
	if err != nil {
		return fmt.Errorf("open %s: %w", seededTemplateDatabase, err)
	}
	defer store.Pool.Close()
	made, migrated, seeded, err := migrateAndSeedSet(ctx, store, set, log.Printf)
	if err != nil {
		return err
	}
	named, err := madeKeyNames(ctx, store.Pool, made)
	if err != nil {
		return err
	}
	text, err := json.Marshal(seededTemplateMade{Set: digest, Keys: named})
	if err != nil {
		return err
	}
	if err := os.WriteFile(keys, text, 0o644); err != nil {
		return err
	}
	log.Printf("the set (%s): its migration took %v, its seed %v; %d made keys", digest, migrated, seeded, len(named))
	return nil
}

// restoreSeededTemplate restores the dump of a seeded template's Bazel action at rel, a runfiles
// path, into the empty database name, and returns the made keys by their oids there. The writer
// wrote them by name, and the rules judge a statement's key by oid, so that a key dropped and added
// again under its name still holds it for nobody. A dump of another set than the one whose digest
// is set fails the test.
func restoreSeededTemplate(t *testing.T, admin url.URL, name, set, rel string) map[uint32]string {
	t.Helper()
	dump := runfilesPath(t, rel)
	text, err := os.ReadFile(strings.TrimSuffix(dump, ".dump") + ".keys")
	if err != nil {
		t.Fatalf("read the made keys beside %s: %v", rel, err)
	}
	var written seededTemplateMade
	if err := json.Unmarshal(text, &written); err != nil {
		t.Fatalf("read the made keys beside %s: %v", rel, err)
	}
	if written.Set != set {
		t.Fatalf("%s is the seeded template of the set %s, not of %s", rel, written.Set, set)
	}
	restoreDump(t, databaseOn(admin, name), dump)
	conn, err := pgx.Connect(t.Context(), databaseOn(admin, name))
	if err != nil {
		t.Fatalf("connect to the template restored from %s: %v", rel, err)
	}
	defer conn.Close(context.Background())
	made, err := madeKeyOIDs(t.Context(), conn, written.Keys)
	if err != nil {
		t.Fatalf("the template restored from %s: %v", rel, err)
	}
	return made
}

// restoreDump restores the custom-format dump at path into the empty database databaseURL names,
// in one transaction, with no owner.
func restoreDump(t *testing.T, databaseURL, path string) {
	t.Helper()
	program, err := exec.LookPath("pg_restore")
	if err != nil {
		t.Fatalf("%v: a restore takes PostgreSQL 18's client (the postgresql tool)", err)
	}
	listed, err := exec.CommandContext(t.Context(), program, "--list", path).Output()
	if err != nil {
		t.Fatalf("pg_restore --list %s: %v", path, err)
	}
	// Only an extension's owner may comment on it, and the test's role does not own one the
	// server's template1 holds already; create extension gives an extension it makes its comment.
	var kept strings.Builder
	for line := range strings.Lines(string(listed)) {
		if !strings.Contains(line, " COMMENT - EXTENSION ") {
			kept.WriteString(line)
		}
	}
	list := filepath.Join(t.TempDir(), "restore.list")
	if err := os.WriteFile(list, []byte(kept.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	restore := exec.CommandContext(t.Context(), program, "--no-owner", "--single-transaction", "--use-list="+list, "--dbname="+databaseURL, path)
	restore.Stderr = &stderr
	if err := restore.Run(); err != nil {
		// pg_restore's message names the server and the database, never the URL's password.
		t.Fatalf("pg_restore of %s: %v\n%s", path, err, stderr.String())
	}
}

// runfilesPath is the path of rel, a runfiles path as $(rlocationpath) gives it, in the test's
// runfiles.
func runfilesPath(t *testing.T, rel string) string {
	t.Helper()
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case !filepath.IsLocal(filepath.FromSlash(rel)):
		t.Fatalf("%q is no relative path inside the test's runfiles", rel)
	case root == "":
		t.Fatalf("%s names a runfiles path, but neither RUNFILES_DIR nor TEST_SRCDIR is set", rel)
	}
	return filepath.Join(root, filepath.FromSlash(rel))
}

// madeKeyNames is each key of made by name, in name order. A key that a later migration dropped
// holds nothing and has no name, so it is left out.
func madeKeyNames(ctx context.Context, q pgmigrate.Querier, made map[uint32]string) ([]madeKey, error) {
	rows, err := q.Query(ctx, `select con.oid, n.nspname::text, c.relname::text, con.conname::text
		from pg_constraint con join pg_class c on c.oid = con.conrelid join pg_namespace n on n.oid = c.relnamespace
		where con.oid = any($1::oid[])`, slices.Collect(maps.Keys(made)))
	if err != nil {
		return nil, fmt.Errorf("read the made keys' names: %w", err)
	}
	var keys []madeKey
	var oid uint32
	var key madeKey
	if _, err := pgx.ForEachRow(rows, []any{&oid, &key.Schema, &key.Table, &key.Constraint}, func() error {
		key.Statement = made[oid]
		keys = append(keys, key)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the made keys' names: %w", err)
	}
	slices.SortFunc(keys, func(a, b madeKey) int {
		return cmp.Or(cmp.Compare(a.Schema, b.Schema), cmp.Compare(a.Table, b.Table), cmp.Compare(a.Constraint, b.Constraint))
	})
	return keys, nil
}

// madeKeyOIDs is keys by the oid each names in the database q reads, with the statement that made
// it. A key no constraint of the database answers is an error.
func madeKeyOIDs(ctx context.Context, q pgmigrate.Querier, keys []madeKey) (map[uint32]string, error) {
	schemas, tables, constraints := make([]string, len(keys)), make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		schemas[i], tables[i], constraints[i] = key.Schema, key.Table, key.Constraint
	}
	rows, err := q.Query(ctx, `select k.i, con.oid
		from unnest($1::text[], $2::text[], $3::text[]) with ordinality k (schema, tab, con, i)
		join pg_namespace n on n.nspname = k.schema
		join pg_class c on c.relnamespace = n.oid and c.relname = k.tab
		join pg_constraint con on con.conrelid = c.oid and con.conname = k.con`, schemas, tables, constraints)
	if err != nil {
		return nil, fmt.Errorf("read the made keys' oids: %w", err)
	}
	made := make(map[uint32]string, len(keys))
	found := make([]bool, len(keys))
	var i int64
	var oid uint32
	if _, err := pgx.ForEachRow(rows, []any{&i, &oid}, func() error {
		found[i-1] = true
		made[oid] = keys[i-1].Statement
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the made keys' oids: %w", err)
	}
	if missing := slices.Index(found, false); missing >= 0 {
		key := keys[missing]
		return nil, fmt.Errorf("no constraint %s of %s.%s answers the made key that %s made", key.Constraint, key.Schema, key.Table, key.Statement)
	}
	return made, nil
}

// TestAddedMigrationsRestoredTemplateEqualsOneMigratedTheSlowWay holds the embedded set's seeded
// template, restored from its Bazel action's dump, to a database migrated and seeded as
// seededTemplateOf does without a dump: the two schema dumps, every table's row count, and the made
// keys, the restored template's by oid read back by name, each with the statement that made it. A
// comparison that passes the restored keys with one left out fails the test.
func TestAddedMigrationsRestoredTemplateEqualsOneMigratedTheSlowWay(t *testing.T) {
	t.Parallel()
	if os.Getenv(embeddedSeededTemplate) == "" {
		testdb.SkipOutsideCI(t, "%s is unset: bazel test gives this test's part the embedded set's seeded template (BUILD.bazel)", embeddedSeededTemplate)
	}
	ctx := context.Background()
	template := seededEmbeddedTemplate(t)
	restored := openTemplateCopy(t, adminDatabaseURL(t), template.name)
	slow := openEmptyTestStore(t)
	slowMade, _, _ := migrateAndSeed(t, ctx, slow, migrationFiles)
	slowURL := slow.Pool.Config().ConnString()
	slowSchema, restoredSchema := schemaDump(t, slowURL), schemaDump(t, restored.Pool.Config().ConnString())
	// A restore reads each trigger's when clause back from its text, and that flattens the nested
	// ors PostgreSQL builds for a row comparison such as (a, b) is distinct from (c, d). So the slow
	// way's schema is compared after a dump and restore of its own; and its own dump, read without
	// parentheses, is held to the restored one, so that nothing both restores leave out escapes.
	archive := filepath.Join(t.TempDir(), "slow.dump")
	dumpDatabase(t, slowURL, archive)
	admin := adminDatabaseURL(t)
	canonical := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	restoreDump(t, canonical, archive)
	if diff := schemaDiff(schemaDump(t, canonical), restoredSchema); diff != "" {
		t.Errorf("the restored template's schema differs from the slow way's after its own dump and restore (- slow way, + restored):\n%s", diff)
	}
	unparenthesized := strings.NewReplacer("(", "", ")", "")
	if diff := schemaDiff(unparenthesized.Replace(slowSchema), unparenthesized.Replace(restoredSchema)); diff != "" {
		t.Errorf("the restored template's schema read without parentheses differs from the slow way's (- slow way, + restored):\n%s", diff)
	}
	// The seed writes a row into every table, so a table that one side lacks counts no row there.
	slowRows, restoredRows := tableRowCounts(t, slow), tableRowCounts(t, restored)
	tables := maps.Clone(slowRows)
	maps.Copy(tables, restoredRows)
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if slowRows[table] != restoredRows[table] {
			t.Errorf("%s holds %d rows the slow way and %d in the restored template", table, slowRows[table], restoredRows[table])
		}
	}
	want := madeKeysByName(t, slow, slowMade)
	if got := madeKeysByName(t, restored, template.made); !slices.Equal(got, want) {
		t.Errorf("the restored template's made keys are\n%v\nwant the slow way's\n%v", got, want)
	}
	missing := maps.Clone(template.made)
	left := slices.Min(slices.Collect(maps.Keys(missing)))
	delete(missing, left)
	if slices.Equal(madeKeysByName(t, restored, missing), want) {
		t.Errorf("the comparison of the made keys passes the restored ones with the key of oid %d left out", left)
	}
}

func madeKeysByName(t *testing.T, store *Store, made map[uint32]string) []madeKey {
	t.Helper()
	keys, err := madeKeyNames(context.Background(), store.Pool, made)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// dumpDatabase writes pg_dump's custom-format dump of the database databaseURL names, with no
// owner, to path.
func dumpDatabase(t *testing.T, databaseURL, path string) {
	t.Helper()
	program, err := exec.LookPath("pg_dump")
	if err != nil {
		t.Fatalf("%v: a dump takes PostgreSQL 18's client (the postgresql tool)", err)
	}
	var stderr bytes.Buffer
	dump := exec.CommandContext(t.Context(), program, "--format=custom", "--compress=0", "--no-owner", "--file="+path, "--dbname="+databaseURL)
	dump.Stderr = &stderr
	if err := dump.Run(); err != nil {
		// pg_dump's message names the server and the database, never the URL's password.
		t.Fatalf("pg_dump of the database: %v\n%s", err, stderr.String())
	}
}

// tableRowCounts is the count of the rows of each table dbcompare.TableNames lists.
func tableRowCounts(t *testing.T, store *Store) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	tables, err := dbcompare.TableNames(ctx, store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int64, len(tables))
	for _, table := range tables {
		var count int64
		if err := store.Pool.QueryRow(ctx, "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		counts[table] = count
	}
	return counts
}
