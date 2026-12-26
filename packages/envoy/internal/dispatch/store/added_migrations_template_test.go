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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	seededTemplateDatabase   = "DISPATCH_SEEDED_TEMPLATE_DATABASE"
	seededTemplateKeys       = "DISPATCH_SEEDED_TEMPLATE_KEYS"
	seededTemplateBase       = "DISPATCH_SEEDED_TEMPLATE_BASE"
	seededTemplateFixture    = "DISPATCH_SEEDED_TEMPLATE_FIXTURE"
	embeddedSeededTemplate   = "DISPATCH_EMBEDDED_SEEDED_TEMPLATE"
	changeBaseSeededTemplate = "DISPATCH_CHANGE_BASE_SEEDED_TEMPLATE"
	rolePolicySeededTemplate = "DISPATCH_ROLE_POLICY_SEEDED_TEMPLATE"
)

type madeKey struct {
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	Constraint string `json:"constraint"`
	Statement  string `json:"statement"`
}

type seededTemplateMade struct {
	Set             string                   `json:"set"`
	Keys            []madeKey                `json:"keys"`
	Isolated        bool                     `json:"isolated,omitempty"`
	Settings        []templateSetting        `json:"settings,omitempty"`
	IndexAttributes *templateIndexAttributes `json:"index_attributes"`
	Migrated        time.Duration            `json:"migrated"`
	Seeded          time.Duration            `json:"seeded"`
}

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
	database := os.Getenv(seededTemplateDatabase)
	if database == "" {
		return fmt.Errorf("%s names no database", seededTemplateDatabase)
	}
	set := fs.FS(migrationFiles)
	if fixture := os.Getenv(seededTemplateFixture); fixture != "" {
		if fixture != "role-policy" {
			return fmt.Errorf("%s names an unknown fixture %q", seededTemplateFixture, fixture)
		}
		if os.Getenv(seededTemplateBase) != "" {
			return fmt.Errorf("%s and %s name different migration sets", seededTemplateFixture, seededTemplateBase)
		}
		set = rolePolicyTemplateSet()
	}
	if stateFile := os.Getenv(seededTemplateBase); stateFile != "" {
		state, err := changeBaseState(stateFile)
		if err != nil {
			return err
		}
		if state != "base" {
			log.Printf("the change base's state is %s, which names no set: no database, and an empty keys file", state)
			return os.WriteFile(keys, nil, 0o644)
		}
		if set, err = changeBaseMigrationsIn(filepath.Dir(stateFile)); err != nil {
			return fmt.Errorf("read the change base's migrations: %w", err)
		}
	}
	digest, err := setDigest(set)
	if err != nil {
		return err
	}
	for _, statement := range []string{"create database " + database, testdb.WithoutJIT(database)} {
		if err := execOnAdmin(ctx, *admin, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	store, err := Open(ctx, databaseOn(*admin, database))
	if err != nil {
		return fmt.Errorf("open %s: %w", database, err)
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
	written, err := templateRoleDependencies(ctx, store.Pool)
	if err != nil {
		return err
	}
	written.Set, written.Keys, written.Migrated, written.Seeded = digest, named, migrated, seeded
	text, err := json.Marshal(written)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keys, text, 0o644); err != nil {
		return err
	}
	log.Printf("the set (%s): its migration took %v, its seed %v; %d made keys; isolated=%t", digest, migrated, seeded, len(named), written.Isolated)
	return nil
}

func restoreSeededTemplate(t *testing.T, admin url.URL, name string, set fs.FS, dump string) (made map[uint32]string, migrated, seeded time.Duration) {
	t.Helper()
	made, migrated, seeded, err := restoreSeededTemplateError(t, admin, name, set, dump)
	if err != nil {
		t.Fatal(err)
	}
	return made, migrated, seeded
}

func restoreSeededTemplateError(t *testing.T, admin url.URL, name string, set fs.FS, dump string) (map[uint32]string, time.Duration, time.Duration, error) {
	t.Helper()
	written := readSeededTemplateMade(t, dump)
	if digest := migrationSetDigest(t, set); written.Set != digest {
		return nil, 0, 0, fmt.Errorf("%s is the seeded template of the set %s, not of %s", dump, written.Set, digest)
	}
	if written.Isolated {
		return nil, 0, 0, errors.New("a role-dependent template requires an isolated migration, not a dump restore")
	}
	databaseURL := databaseOn(admin, name)
	if err := restoreDumpError(t, databaseURL, dump); err != nil {
		return nil, 0, 0, err
	}
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("connect to the template restored from %s: %w", dump, err)
	}
	defer conn.Close(context.Background())
	if err := restoreTemplateIndexAttributes(t.Context(), conn, written.IndexAttributes); err != nil {
		return nil, 0, 0, err
	}
	if err := applyTemplateSettings(t.Context(), conn, name, written.Settings); err != nil {
		return nil, 0, 0, fmt.Errorf("restore the seeded template's database-specific defaults: %w", err)
	}
	made, err := madeKeyOIDs(t.Context(), conn, written.Keys)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("the template restored from %s: %w", dump, err)
	}
	return made, written.Migrated, written.Seeded, nil
}

func restoreDump(t *testing.T, databaseURL, path string) {
	t.Helper()
	if err := restoreDumpError(t, databaseURL, path); err != nil {
		t.Fatal(err)
	}
}

func restoreDumpError(t *testing.T, databaseURL, path string) error {
	t.Helper()
	program, err := exec.LookPath("pg_restore")
	if err != nil {
		return fmt.Errorf("%v: a restore takes PostgreSQL 18's pg_restore from the declared postgresql_server tool", err)
	}
	listed, err := exec.CommandContext(t.Context(), program, "--list", path).Output()
	if err != nil {
		return fmt.Errorf("pg_restore --list %s: %w", path, err)
	}
	var kept strings.Builder
	for line := range strings.Lines(string(listed)) {
		if !templateExtensionCommentEntry(line) {
			kept.WriteString(line)
		}
	}
	list := filepath.Join(t.TempDir(), "restore.list")
	if err := os.WriteFile(list, []byte(kept.String()), 0o644); err != nil {
		return err
	}
	var stderr bytes.Buffer
	restore := exec.CommandContext(t.Context(), program, "--no-owner", "--single-transaction", "--use-list="+list, "--dbname="+databaseURL, path)
	restore.Stderr = &stderr
	if err := restore.Run(); err != nil {
		return fmt.Errorf("pg_restore of %s: %w\n%s", path, err, stderr.String())
	}
	return nil
}

func templateExtensionCommentEntry(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, ";") {
		return false
	}
	for i := range 3 {
		field, rest, ok := strings.Cut(line, " ")
		if !ok || field == "" {
			return false
		}
		if i == 0 {
			if !strings.HasSuffix(field, ";") {
				return false
			}
			field = strings.TrimSuffix(field, ";")
		}
		for _, digit := range field {
			if digit < '0' || digit > '9' {
				return false
			}
		}
		line = strings.TrimLeft(rest, " ")
	}
	return strings.HasPrefix(line, "COMMENT - EXTENSION ")
}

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

// TestAddedMigrationsRestoredTemplateEqualsOneMigratedTheSlowWay compares schemas at the same
// transfer stage because PostgreSQL flattens nested ORs in a restored trigger's WHEN clause.
// Comparing the original schemas without parentheses also catches omissions shared by both restores.
func TestAddedMigrationsRestoredTemplateEqualsOneMigratedTheSlowWay(t *testing.T) {
	t.Parallel()
	if os.Getenv(embeddedSeededTemplate) == "" {
		testdb.SkipOutsideCI(t, "%s is unset: bazel test gives this test's part the embedded set's seeded template (BUILD.bazel)", embeddedSeededTemplate)
	}
	t.Run("role and policy dependencies", testRolePolicyTemplateRestore)
	route := templateSetRoute(t, migrationFiles)
	isolated := route.isolated || readSeededTemplateMade(t, runfilesPath(t, embeddedSeededTemplate)).Isolated
	referenceAdmin := adminDatabaseURL(t)
	if isolated {
		referenceAdmin = isolatedTemplateAdmin(t)
	}
	referenceURL := testdb.DatabaseOn(t, referenceAdmin.String(), "", "dispatch_test")
	reference, err := Open(t.Context(), referenceURL)
	if err != nil {
		t.Fatal(err)
	}
	withTestDeadline(t, reference)
	t.Cleanup(reference.Pool.Close)
	referenceMade, _, err := migrateRecordingKeys(t.Context(), reference, migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	var restored, slow databaseFacts
	var selectedRestored bool
	var leftOut []madeKey
	var left uint32
	var canonicalSchema string
	t.Run("both ways", func(t *testing.T) {
		t.Run("restored", func(t *testing.T) {
			t.Parallel()
			template := seededEmbeddedTemplate(t, nil)
			if runfilesPath(t, embeddedSeededTemplate) != "" && !template.restored {
				t.Fatal("the embedded consumer did not restore its genuine writer dump")
			}
			dump := runfilesPath(t, embeddedSeededTemplate)
			selectedRestored = template.restored
			copied := openTemplateCopy(t, template.admin, template.name)
			if dump != "" {
				written := readSeededTemplateMade(t, dump)
				writerMade, err := madeKeyOIDs(t.Context(), copied.Pool, written.Keys)
				if err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(template.made, writerMade) {
					t.Fatal("the restored consumer did not use the original writer's made-key metadata")
				}
			}
			restored = factsOf(t, copied, databaseOn(template.admin, copied.Pool.Config().ConnConfig.Database), template.made)
			missing := maps.Clone(template.made)
			left = slices.Min(slices.Collect(maps.Keys(missing)))
			delete(missing, left)
			leftOut = madeKeysByName(t, copied, missing)
		})
		t.Run("the slow way", func(t *testing.T) {
			t.Parallel()
			store, made := reference, referenceMade
			t.Run("seeded", func(t *testing.T) {
				t.Parallel()
				if _, err := seedStore(context.Background(), store, t.Logf); err != nil {
					t.Fatal(err)
				}
				slow = factsOf(t, store, referenceURL, made)
			})
			t.Run("its schema after its own dump and restore", func(t *testing.T) {
				t.Parallel()
				archive := filepath.Join(t.TempDir(), "slow.dump")
				dumpSchema(t, referenceURL, archive)
				admin := referenceAdmin
				canonical := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
				restoreDump(t, canonical, archive)
				canonicalSchema = schemaDump(t, canonical)
			})
		})
	})
	if t.Failed() {
		return
	}
	expectedSchema := slow.schema
	if selectedRestored {
		expectedSchema = canonicalSchema
	}
	if diff := schemaDiff(expectedSchema, restored.schema); diff != "" {
		t.Errorf("the selected template's schema differs from the slow way at the same transfer stage (- slow way, + template):\n%s", diff)
	}
	unparenthesized := strings.NewReplacer("(", "", ")", "")
	if diff := schemaDiff(unparenthesized.Replace(slow.schema), unparenthesized.Replace(restored.schema)); diff != "" {
		t.Errorf("the restored template's schema read without parentheses differs from the slow way's (- slow way, + restored):\n%s", diff)
	}
	tables := maps.Clone(slow.rows)
	maps.Copy(tables, restored.rows)
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if slow.rows[table] != restored.rows[table] {
			t.Errorf("%s holds %d rows the slow way and %d in the restored template", table, slow.rows[table], restored.rows[table])
		}
	}
	if !slices.Equal(restored.keys, slow.keys) {
		t.Errorf("the restored template's made keys are\n%v\nwant the slow way's\n%v", restored.keys, slow.keys)
	}
	if slices.Equal(leftOut, slow.keys) {
		t.Errorf("the comparison of the made keys passes the restored ones with the key of oid %d left out", left)
	}
}

type databaseFacts struct {
	schema string
	rows   map[string]int64
	keys   []madeKey
}

func factsOf(t *testing.T, store *Store, dumpURL string, made map[uint32]string) databaseFacts {
	t.Helper()
	return databaseFacts{
		schema: schemaDump(t, dumpURL),
		rows:   tableRowCounts(t, store),
		keys:   madeKeysByName(t, store, made),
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

func dumpSchema(t *testing.T, databaseURL, path string) {
	t.Helper()
	program, err := exec.LookPath("pg_dump")
	if err != nil {
		t.Fatalf("%v: a dump takes PostgreSQL 18's pg_dump from the declared postgresql_server tool", err)
	}
	var stderr bytes.Buffer
	dump := exec.CommandContext(t.Context(), program, "--format=custom", "--compress=0", "--schema-only", "--no-owner", "--file="+path, "--dbname="+databaseURL)
	dump.Stderr = &stderr
	if err := dump.Run(); err != nil {
		t.Fatalf("pg_dump of the database's schema: %v\n%s", err, stderr.String())
	}
}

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
