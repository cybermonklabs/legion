package store

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	keyTriggersOut = 20261231014500
	keyTriggerNote = "-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them\n" +
		"-- with 20261231014500_key_triggers_out.\n"
	// A trigger under another name that runs one of the functions costs a save as much.
	keyTriggersOfDatabase = `select installed.tgrelid::regclass::text || ' ' || installed.tgname from pg_catalog.pg_trigger installed
		join pg_catalog.pg_proc run on run.oid = installed.tgfoid
		where installed.tgname like 'zz\_row\_security\_%' or run.proname ~ '_row_security_(stamp|propagate)$'`
)

var (
	keyTrigger    = regexp.MustCompile(`(?m)^create or replace trigger zz_row_security_[^;]*;\n`)
	keyTriggerEra = regexp.MustCompile(`\A-- [^\n]* are stamped [^\n]*\n`)
	tablesLocked  = regexp.MustCompile(`(?m)^lock table [^;]*? in share row exclusive mode nowait;\n`)
	replacesLines = regexp.MustCompile(`\A(?:-- replaces: [^\n]*\n)*`)
)

// withoutKeyTriggers is the text that the migration at path holds in place of rendered, its first text.
func withoutKeyTriggers(path, rendered string) string {
	if !keyTrigger.MatchString(rendered) {
		return rendered
	}
	body := keyTriggerEra.ReplaceAllString(keyTrigger.ReplaceAllString(rendered, ""), "")
	body = tablesLocked.ReplaceAllStringFunc(body, func(string) string {
		var tables []string
		for _, trigger := range installedTrigger.FindAllStringSubmatch(body, -1) {
			tables = append(tables, trigger[1])
		}
		if len(tables) == 0 {
			return ""
		}
		return lockAtOnce("share row exclusive", tables)
	})
	first := pgmigrate.Identity{Name: strings.TrimPrefix(path, "migrations/"), Checksum: pgmigrate.Checksum([]byte(rendered))}
	return "-- replaces: " + first.String() + "\n" + keyTriggerNote + body
}

var keyTriggerTexts struct {
	sync.Mutex
	first map[string]string
}

// firstKeyTriggerTexts holds, by path, the first text of each migration that made triggers of the keys.
func firstKeyTriggerTexts(t *testing.T) map[string]string {
	t.Helper()
	keyTriggerTexts.Lock()
	defer keyTriggerTexts.Unlock()
	if keyTriggerTexts.first == nil {
		first := map[string]string{}
		eachContentMigration(t, func(path, rendered string) {
			if keyTrigger.MatchString(rendered) {
				first[path] = rendered
			}
		})
		keyTriggerTexts.first = first
	}
	return keyTriggerTexts.first
}

// installKeyTriggers puts back the triggers of the first texts of the migrations up to version.
func installKeyTriggers(t *testing.T, database *Store, version int) {
	t.Helper()
	first := firstKeyTriggerTexts(t)
	var statements strings.Builder
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= version {
			statements.WriteString(strings.Join(keyTrigger.FindAllString(first["migrations/"+migration.Name], -1), ""))
		}
	}
	if _, err := database.Pool.Exec(context.Background(), statements.String(), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("put the triggers of the keys back: %v", err)
	}
}

// openStampedTestStore is openTestStore with the triggers that write the keys. No server's database has them: the tests of
// their functions, and of the key fill that compares its keys with theirs, bring them.
func openStampedTestStore(t *testing.T) *Store {
	t.Helper()
	return openStampedMigratedTestStore(t, latestVersion)
}

func openStampedMigratedTestStore(t *testing.T, version int) *Store {
	t.Helper()
	database := openMigratedTestStore(t, version)
	installKeyTriggers(t, database, version)
	return database
}

func TestNoTriggerWritesTheKeysOfARow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if left := readNames(t, database.Pool, keyTriggersOfDatabase); len(left) != 0 {
		t.Errorf("%d triggers write the keys of rows, so each save pays for them: %s", len(left), strings.Join(left, ", "))
	}
	for _, name := range []string{"zz_row_security_stamp", "another_name"} {
		changeRow(t, database, `create trigger `+name+` before insert on public.comments for each row execute function public.comments_row_security_stamp()`)
	}
	if left, want := readNames(t, database.Pool, keyTriggersOfDatabase), []string{"comments another_name", "comments zz_row_security_stamp"}; !slices.Equal(left, want) {
		t.Errorf("control: with two triggers put back the catalog names %q, want %q", left, want)
	}
}

// TestTheFirstTextsOfTheKeyTriggersEndAlike: a database that ran the migrations with their triggers holds after the last one
// what a database holds that never had them.
func TestTheFirstTextsOfTheKeyTriggersEndAlike(t *testing.T) {
	t.Parallel()
	first := firstKeyTriggerTexts(t)
	before := migrationBefore(t, 20261229080211)
	migrations := slices.Clone(shippedMigrations(t))
	count := 0
	for index := range migrations {
		if text, found := first["migrations/"+migrations[index].Name]; found {
			migrations[index].SQL = text
			count += len(keyTrigger.FindAllString(text, -1))
		}
	}
	if len(first) != 14 || count != 261 {
		t.Fatalf("the first texts make %d triggers in %d migrations, want 261 in 14", count, len(first))
	}
	dumps := map[string]string{}
	for name, set := range map[string][]pgmigrate.Migration{"with the first texts": migrations, "as the files stand": shippedMigrations(t)} {
		database := openMigratedTestStore(t, before)
		applyAbove(t, database, set, before, keyTriggersOut-1)
		had := readNames(t, database.Pool, keyTriggersOfDatabase)
		if want := map[bool]int{true: count, false: 0}[name == "with the first texts"]; len(had) != want {
			t.Fatalf("%s: %d triggers before the last migration, want %d", name, len(had), want)
		}
		applyAbove(t, database, set, keyTriggersOut-1, latestVersion)
		if left := readNames(t, database.Pool, keyTriggersOfDatabase); len(left) != 0 {
			t.Errorf("%s: %d triggers are left: %s", name, len(left), strings.Join(left, ", "))
		}
		dumps[name] = schemaDump(t, database.Pool.Config().ConnString())
	}
	if diff := dbcompare.SchemaDiff(dumps["as the files stand"], dumps["with the first texts"]); diff != "" {
		t.Errorf("a database that ran the first texts ends in another schema:\n%s", diff)
	}
}

// TestTheDropOfTheKeyTriggersLocksOnlyTablesThatHaveOne holds a table without a trigger against it.
func TestTheDropOfTheKeyTriggersLocksOnlyTablesThatHaveOne(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, keyTriggersOut-1)
	text, err := os.ReadFile(fmt.Sprintf("migrations/%d_key_triggers_out.up.sql", keyTriggersOut))
	if err != nil {
		t.Fatal(err)
	}
	locked := func(trigger string) []string {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := tx.Exec(t.Context(), trigger+string(text), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		return readNames(t, tx, `select held.relation::regclass::text from pg_catalog.pg_locks held join pg_catalog.pg_class c on c.oid = held.relation
			where held.pid = pg_backend_pid() and held.mode = 'AccessExclusiveLock' and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`)
	}
	if got := locked(""); len(got) != 0 {
		t.Errorf("without a trigger to drop the migration locks %q, want no table", got)
	}
	if got, want := locked("create trigger zz_row_security_stamp before insert on public.comments for each row execute function public.comments_row_security_stamp();\n"),
		[]string{"comments"}; !slices.Equal(got, want) {
		t.Errorf("with one trigger the migration locks %q, want %q", got, want)
	}
}
