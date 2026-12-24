package store

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file holds the harness that runs addedRule: the run of a change's added migrations
// (runAdded), the seeded databases and templates it runs over, and the rows of its tests.

// addedRun is what runAdded found: each refusal, in the order found, once, and the time the
// migrations took to apply and the part of it the rule's catalog reads took.
type addedRun struct {
	refusals []string
	apply    time.Duration
	reads    time.Duration
}

// runAdded applies to store's database each migration of head it has not recorded, the change's
// added migrations, under addedRule. One run applies them all, so the guard reads them together
// first, as at the step, at the store's real bound. Each *LargeTableRefusal the guard or its
// measure gives is a refusal; where the run stopped at one, each added migration it neither
// refused nor applied is then applied alone, so the rule judges every migration it can, and one
// that then fails to apply is a refusal too.
func runAdded(t *testing.T, ctx context.Context, store *Store, head []pgmigrate.Migration) addedRun {
	t.Helper()
	recorded := map[int]bool{}
	for _, version := range recordedVersions(t, store) {
		recorded[version] = true
	}
	var added []pgmigrate.Migration
	for _, migration := range head {
		if !recorded[migration.Version] {
			added = append(added, migration)
		}
	}
	rule, err := newAddedRule(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	store.statementCheck, store.markedBuildBytes = rule, rule.markedBuildBytes
	start := time.Now()
	refused := map[string]bool{}
	var guardRefusals []string
	note := func(err error) bool {
		refusals := largeTableRefusals(err)
		for _, refusal := range refusals {
			refused[refusal.Migration] = true
			guardRefusals = append(guardRefusals, refusal.Error())
		}
		return len(refusals) > 0
	}
	if err := store.applyPending(ctx, head, func(version int) bool { return !recorded[version] }); err != nil {
		noted := note(err)
		var failures []string
		applied := recordedVersions(t, store)
		for _, migration := range added {
			if refused[migration.Name] || slices.Contains(applied, migration.Version) {
				continue
			}
			if err := store.applyPending(ctx, head, func(version int) bool { return version == migration.Version }); err != nil && !note(err) {
				failures = append(failures, fmt.Sprintf("%s does not apply over the database migrated from the base with the added migrations before it that apply: %v", migration.Name, err))
			}
		}
		if !noted && len(failures) == 0 {
			failures = append(failures, fmt.Sprintf("the added migrations do not apply over the database migrated from the base: %v", err))
		}
		rule.refusals = append(rule.refusals, failures...)
	}
	run := addedRun{apply: time.Since(start), reads: rule.reads}
	for _, refusal := range slices.Concat(guardRefusals, rule.refusals) {
		if !slices.Contains(run.refusals, refusal) {
			run.refusals = append(run.refusals, refusal)
		}
	}
	return run
}

// largeTableRefusals is each *LargeTableRefusal err holds, through every wrap and join.
func largeTableRefusals(err error) []*LargeTableRefusal {
	if refusal, ok := err.(*LargeTableRefusal); ok {
		return []*LargeTableRefusal{refusal}
	}
	var refusals []*LargeTableRefusal
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			refusals = append(refusals, largeTableRefusals(each)...)
		}
	case interface{ Unwrap() error }:
		refusals = largeTableRefusals(wrapped.Unwrap())
	}
	return refusals
}

// seededBase is a database of the test's own, migrated by the runner through base's migrations,
// under admitted (nil for AdmittedAnySize), with a row in every table (migrateAndSeed), and a store
// on it. It answers the time the migrations took and the time the seed took.
func seededBase(t *testing.T, ctx context.Context, base fs.FS, admitted pgmigrate.AdmittedTexts) (*Store, time.Duration, time.Duration) {
	t.Helper()
	store := openEmptyTestStore(t)
	store.admitted = admitted
	_, migrated, seeded := migrateAndSeed(t, ctx, store, base)
	return store, migrated, seeded
}

// migrateAndSeed migrates store's database through base's migrations by the runner, with madeKeys
// reading which statement made each key, then writes a row into every table (seedEveryTable), and
// answers each key that holds its key for sure, by oid, with the statement that made it, and the
// time the migration and the seed took.
func migrateAndSeed(t *testing.T, ctx context.Context, store *Store, base fs.FS) (map[uint32]string, time.Duration, time.Duration) {
	t.Helper()
	start := time.Now()
	keys := &madeKeys{}
	store.statementCheck = keys
	if err := store.migrate(ctx, base); err != nil {
		t.Fatalf("migrate the database through the base: %v", err)
	}
	store.statementCheck = nil
	migrated := time.Since(start)
	made, err := keys.keys(ctx, store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to seed the database: %v", err)
	}
	start = time.Now()
	seeded := seedEveryTable(t.Logf)(ctx, conn)
	_ = conn.Close(ctx)
	if seeded != nil {
		t.Fatalf("seed the database migrated through the base: %v", seeded)
	}
	return made, migrated, time.Since(start)
}

// seededTemplate is a template database of this test binary: a set migrated by the runner from an
// empty database at the store's real bound and seeded (migrateAndSeed), closed to connections, each
// key of it that holds its key for sure, by oid, with the statement that made it (madeKeys; a
// file_copy clone keeps the oids), and the time its migration and its seed took. It is made once
// per binary for each set's files (migrationSetDigest), by the first test that asks, so a change
// base that holds the embedded set's files shares its template. It is dropped with the template
// ladder's (migratedTemplates.dropAll), since the tests that copy it outlive the one that made it.
type seededTemplate struct {
	built    chan struct{}
	failed   bool
	name     string
	made     map[uint32]string
	migrated time.Duration
	seeded   time.Duration
}

// seededTemplates holds this binary's seeded templates by the digest of the set each holds.
var seededTemplates = struct {
	sync.Mutex
	sets map[string]*seededTemplate
}{sets: map[string]*seededTemplate{}}

// seededTemplateOf is the seeded template of set, which what names: the one an earlier test made
// of the same files, once its build ends, or one it makes on t's goroutine.
func seededTemplateOf(t *testing.T, what string, set fs.FS) seededTemplate {
	t.Helper()
	key := migrationSetDigest(t, set)
	seededTemplates.Lock()
	if made, ok := seededTemplates.sets[key]; ok {
		seededTemplates.Unlock()
		testwait.Receive(t, "the build of the seeded template of "+what, made.built)
		if made.failed {
			t.Fatalf("the build of the seeded template of %s (%s) failed in the test that started it", what, key)
		}
		return *made
	}
	template := &seededTemplate{built: make(chan struct{}), failed: true, name: "dispatch_template_" + randomDatabaseSuffix(t)}
	seededTemplates.sets[key] = template
	seededTemplates.Unlock()
	defer close(template.built)
	admin := adminDatabaseURL(t)
	adminExec(t, admin, "create database "+template.name+" strategy file_copy")
	migratedTemplates.mu.Lock()
	migratedTemplates.made = append(migratedTemplates.made, template.name)
	migratedTemplates.mu.Unlock()
	adminExec(t, admin, testdb.WithoutJIT(template.name))
	ctx := context.Background()
	store, err := Open(ctx, databaseOn(admin, template.name))
	if err != nil {
		t.Fatalf("open the seeded template of %s: %v", what, err)
	}
	defer store.Pool.Close()
	template.made, template.migrated, template.seeded = migrateAndSeed(t, ctx, store, set)
	t.Logf("added migrations: the seeded template of %s (%s): its migration took %v, its seed %v", what, key, template.migrated, template.seeded)
	store.Pool.Close()
	adminExec(t, admin, "alter database "+template.name+" with allow_connections false")
	template.failed = false
	return *template
}

// seededChangeBaseTemplate is the seeded template of the change base (applyOrderSets), which the
// head's added migrations are applied over.
func seededChangeBaseTemplate(t *testing.T) seededTemplate {
	t.Helper()
	base, _, _, _ := applyOrderSets(t)
	return seededTemplateOf(t, "the change base", migrationSubset(t, base, func(int) bool { return true }))
}

// seededEmbeddedTemplate is the seeded template of the embedded set. Each marked build stands,
// since the runner built it on a small table, and index_build_declarations holds the step's rows.
func seededEmbeddedTemplate(t *testing.T) seededTemplate {
	t.Helper()
	return seededTemplateOf(t, "the embedded set", migrationFiles)
}

// TestAddedMigrationsPassTheRuleOverTheChangeBase holds the migrations the run's head adds to its
// change base to addedRule, over a copy of the change base's seeded template: the base and the head
// are those TestTheAddedAndMergedMigrationsAgreeInBothOrders compares (applyOrderSets). A head
// that adds no migration passes at once. The log gives the time of the base's migration, of the
// seed and of the rule's reads apart.
func TestAddedMigrationsPassTheRuleOverTheChangeBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	baseSet, base, headSet, head := applyOrderSets(t)
	t.Logf("added migrations: base %s (%s); head %s (%s)", base, migrationSetDigest(t, baseSet), head, migrationSetDigest(t, headSet))
	baseMigrations, err := pgmigrate.LoadBuilt(baseSet, "migrations")
	if err != nil {
		t.Fatalf("load the base's set: %v", err)
	}
	headMigrations, err := pgmigrate.LoadBuilt(headSet, "migrations")
	if err != nil {
		t.Fatalf("load the head's set: %v", err)
	}
	inBase := map[int]bool{}
	for _, migration := range baseMigrations {
		inBase[migration.Version] = true
	}
	var added []string
	for _, migration := range headMigrations {
		if !inBase[migration.Version] {
			added = append(added, migration.Name)
		}
	}
	if len(added) == 0 {
		t.Log("added migrations: the head adds no migration to the base")
		return
	}
	t.Logf("added migrations: the head adds %d: %s", len(added), strings.Join(added, ", "))
	template := seededChangeBaseTemplate(t)
	store := openCountingCopy(t, adminDatabaseURL(t), template.name)
	run := runAdded(t, ctx, store, headMigrations)
	t.Logf("added migrations: the base's migration took %v, the seed %v, the added migrations %v, of which the rule's catalog reads %v", template.migrated, template.seeded, run.apply, run.reads)
	for _, refusal := range run.refusals {
		t.Error(refusal)
	}
}

// addedRow is one row of a test of addedRule: a head that adds added to its test's fixture base,
// under admitted, the store's list of landed texts (nil for AdmittedAnySize, empty for none), and
// the refusals it gives: none where refused is empty; else count of them (1 where count is 0, at
// least one where it is negative), whose lines together hold each of refused.
type addedRow struct {
	name     string
	added    map[string]string
	admitted pgmigrate.AdmittedTexts
	count    int
	refused  []string
}

// fixtureBase is a seeded database migrated through base, under admitted, for rows to copy: its
// name, its files, and the time its migration and its seed took.
type fixtureBase struct {
	name     string
	files    fstest.MapFS
	migrated time.Duration
	seeded   time.Duration
}

// newFixtureBase migrates and seeds base (seededBase) and closes every connection to it, since
// Postgres copies no database a session is connected to.
func newFixtureBase(t *testing.T, base fstest.MapFS, admitted pgmigrate.AdmittedTexts) fixtureBase {
	t.Helper()
	store, migrated, seeded := seededBase(t, context.Background(), base, admitted)
	name := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	return fixtureBase{name: name, files: base, migrated: migrated, seeded: seeded}
}

// requireAddedRows runs each row over a copy of base, in parallel, and logs the time base's
// migration and seed took.
func requireAddedRows(t *testing.T, base fixtureBase, rows []addedRow) {
	t.Helper()
	t.Logf("added migrations: the fixture base's migration took %v, its seed %v", base.migrated, base.seeded)
	admin := adminDatabaseURL(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAddedRow(t, admin, base, row)
		})
	}
}

// requireAddedRow runs row over a copy of base and holds its refusals to row's.
func requireAddedRow(t *testing.T, admin url.URL, base fixtureBase, row addedRow) {
	t.Helper()
	store := openCountingCopy(t, admin, base.name)
	store.admitted = row.admitted
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base.files), row.added), "migrations")
	if err != nil {
		t.Fatalf("load the head: %v", err)
	}
	run := runAdded(t, context.Background(), store, head)
	t.Logf("added migrations: applied in %v, of which the rule's catalog reads %v; refusals:\n%s", run.apply, run.reads, strings.Join(run.refusals, "\n"))
	count := row.count
	if count == 0 && len(row.refused) > 0 {
		count = 1
	}
	switch got := len(run.refusals); {
	case count < 0 && got == 0:
		t.Errorf("the rule refused nothing; want a refusal")
	case count >= 0 && got != count:
		t.Errorf("the rule gave %d refusals; want %d", got, count)
	}
	all := strings.Join(run.refusals, "\n")
	for _, want := range row.refused {
		if !strings.Contains(all, want) {
			t.Errorf("the refusals do not say %q", want)
		}
	}
}

// pinnedSetting is a setting each statement of a run of the target runs under, with its value: one
// that is a startup parameter of each connection the run applies through, the runner's own
// included, which a discard all or a reset keeps, or the server's own.
type pinnedSetting struct {
	name, value string
	startup     bool
}

// pinnedSettings hold the scans of each statement in the transaction's counts: partition pruning
// and constraint exclusion off, so each partition and child a statement reads is scanned, no
// parallel worker, whose scans another backend counts, and track_counts on, which only a superuser
// sets, so it is the server's, on by default. The statement reader refuses at any size each form
// that sets one of them that it can see; a query a pg_catalog function runs from a value, or a
// write through a view of pg_settings, can set one too, so the rule reads them all after each
// statement and refuses one after which a setting differs from its pin (movedSetting).
var pinnedSettings = []pinnedSetting{
	{name: "enable_partition_pruning", value: "off", startup: true},
	{name: "constraint_exclusion", value: "off", startup: true},
	{name: "max_parallel_workers_per_gather", value: "0", startup: true},
	{name: "debug_parallel_query", value: "off", startup: true},
	{name: "track_counts", value: "on"},
}

// openCountingCopy is a store on a copy of template under a name of the test's own, each of whose
// connections starts with the startup parameters of pinnedSettings.
func openCountingCopy(t *testing.T, admin url.URL, template string) *Store {
	t.Helper()
	var startup []string
	for _, pinned := range pinnedSettings {
		if pinned.startup {
			startup = append(startup, pinned.name+"="+pinned.value)
		}
	}
	store, err := Open(context.Background(), testdb.DatabaseOn(t, admin.String(), template, "dispatch_test", startup...))
	if err != nil {
		t.Fatalf("open the copy of %s: %v", template, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
	})
	return store
}

// fsFiles is the text of each migration of files, by its name under migrations/.
func fsFiles(files fstest.MapFS) map[string]string {
	texts := make(map[string]string, len(files))
	for name, file := range files {
		texts[strings.TrimPrefix(name, "migrations/")] = string(file.Data)
	}
	return texts
}
