package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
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

type addedRun struct {
	refusals []string
	apply    time.Duration
	reads    time.Duration
}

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

func migrateAndSeed(t *testing.T, ctx context.Context, store *Store, base fs.FS) (map[uint32]string, time.Duration, time.Duration) {
	t.Helper()
	made, migrated, seeded, err := migrateAndSeedSet(ctx, store, base, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	return made, migrated, seeded
}

func migrateAndSeedSet(ctx context.Context, store *Store, set fs.FS, logf func(format string, args ...any)) (map[uint32]string, time.Duration, time.Duration, error) {
	made, migrated, err := migrateRecordingKeys(ctx, store, set)
	if err != nil {
		return nil, 0, 0, err
	}
	seeded, err := seedStore(ctx, store, logf)
	if err != nil {
		return nil, 0, 0, err
	}
	return made, migrated, seeded, nil
}

func migrateRecordingKeys(ctx context.Context, store *Store, set fs.FS) (map[uint32]string, time.Duration, error) {
	start := time.Now()
	keys := &madeKeys{}
	store.statementCheck = keys
	err := store.migrate(ctx, set)
	store.statementCheck = nil
	if err != nil {
		return nil, 0, fmt.Errorf("migrate the database through the base: %w", err)
	}
	migrated := time.Since(start)
	made, err := keys.keys(ctx, store.Pool)
	if err != nil {
		return nil, 0, err
	}
	return made, migrated, nil
}

func seedStore(ctx context.Context, store *Store, logf func(format string, args ...any)) (time.Duration, error) {
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		return 0, fmt.Errorf("connect to seed the database: %w", err)
	}
	start := time.Now()
	err = seedEveryTable(logf)(ctx, conn)
	_ = conn.Close(ctx)
	if err != nil {
		return 0, fmt.Errorf("seed the database migrated through the base: %w", err)
	}
	return time.Since(start), nil
}

type seededTemplate struct {
	built  chan struct{}
	failed bool
	name   string
	admin  url.URL
	server *templateServer
	made   map[uint32]string
}

var seededTemplates = struct {
	sync.Mutex
	sets map[string]*seededTemplate
}{sets: map[string]*seededTemplate{}}

func seededTemplateOf(t *testing.T, what string, set fs.FS, dumpVariable string) seededTemplate {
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
	dump := runfilesPath(t, dumpVariable)
	template.admin = adminDatabaseURL(t)
	isolated := false
	if dump != "" {
		written := readSeededTemplateMade(t, dump)
		if written.Set != key {
			t.Fatalf("%s is the seeded template of the set %s, not of %s", dump, written.Set, key)
		}
		isolated = written.Isolated
	} else {
		isolated = templateSetNeedsIsolation(t, set)
	}
	if isolated {
		template.server = startTemplateServer(t)
		template.admin = template.server.admin
	}
	adminExec(t, template.admin, "create database "+template.name+" strategy file_copy")
	if template.server == nil {
		migratedTemplates.mu.Lock()
		migratedTemplates.made = append(migratedTemplates.made, template.name)
		migratedTemplates.mu.Unlock()
	}
	adminExec(t, template.admin, testdb.WithoutJIT(template.name))
	if dump != "" && !isolated {
		start := time.Now()
		var migrated, seeded time.Duration
		template.made, migrated, seeded = restoreSeededTemplate(t, template.admin, template.name, set, dump)
		t.Logf("added migrations: the seeded template of %s (%s): its restore took %v; its Bazel action's migration took %v, its seed %v", what, key, time.Since(start), migrated, seeded)
	} else {
		ctx := context.Background()
		store, err := Open(ctx, databaseOn(template.admin, template.name))
		if err != nil {
			t.Fatalf("open the seeded template of %s: %v", what, err)
		}
		withTestDeadline(t, store)
		defer store.Pool.Close()
		var migrated, seeded time.Duration
		template.made, migrated, seeded = migrateAndSeed(t, ctx, store, set)
		t.Logf("added migrations: the seeded template of %s (%s): its migration took %v, its seed %v; isolated=%t", what, key, migrated, seeded, isolated)
		store.Pool.Close()
	}
	adminExec(t, template.admin, "alter database "+template.name+" with allow_connections false")
	template.failed = false
	return *template
}

func stopSeededTemplateServers() error {
	var failures []error
	for _, template := range seededTemplates.sets {
		if template.server != nil {
			if err := template.server.stop(); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

// seededChangeBaseTemplate is the change base's seeded template. A base a person names by hand
// (DISPATCH_MIGRATION_BASE) is read with git, not from the Bazel action's input, so its template is
// migrated and seeded in the binary.
func seededChangeBaseTemplate(t *testing.T) seededTemplate {
	t.Helper()
	base, _, _, _ := applyOrderSets(t)
	dumpVariable := changeBaseSeededTemplate
	if os.Getenv("DISPATCH_MIGRATION_BASE") != "" {
		dumpVariable = ""
	}
	return seededTemplateOf(t, "the change base", migrationSubset(t, base, func(int) bool { return true }), dumpVariable)
}

func seededEmbeddedTemplate(t *testing.T) seededTemplate {
	t.Helper()
	return seededTemplateOf(t, "the embedded set", migrationFiles, embeddedSeededTemplate)
}

// TestAddedMigrationsPassTheRuleOverTheChangeBase holds the migrations the run's head adds to its
// change base to addedRule, over a copy of the change base's seeded template: the base and the head
// are those TestTheAddedAndMergedMigrationsAgreeInBothOrders compares (applyOrderSets). A head
// that adds no migration passes at once. The log gives the time of the template's build, of the
// added migrations and of the rule's reads apart.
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
	store := openCountingCopy(t, template.admin, template.name)
	run := runAdded(t, ctx, store, headMigrations)
	t.Logf("added migrations: the added migrations took %v, of which the rule's catalog reads %v", run.apply, run.reads)
	for _, refusal := range run.refusals {
		t.Error(refusal)
	}
}

type addedRow struct {
	name     string
	added    map[string]string
	admitted pgmigrate.AdmittedTexts
	count    int
	refused  []string
}

type fixtureBase struct {
	name     string
	admin    url.URL
	files    fstest.MapFS
	migrated time.Duration
	seeded   time.Duration
}

func newFixtureBase(t *testing.T, base fstest.MapFS, admitted pgmigrate.AdmittedTexts) fixtureBase {
	t.Helper()
	admin := adminDatabaseURL(t)
	if templateSetNeedsIsolation(t, base) {
		admin = isolatedTemplateAdmin(t)
	}
	store, err := Open(t.Context(), testdb.DatabaseOn(t, admin.String(), "", "dispatch_test"))
	if err != nil {
		t.Fatal(err)
	}
	withTestDeadline(t, store)
	defer store.Pool.Close()
	store.admitted = admitted
	_, migrated, seeded := migrateAndSeed(t, t.Context(), store, base)
	return fixtureBase{name: store.Pool.Config().ConnConfig.Database, admin: admin, files: base, migrated: migrated, seeded: seeded}
}

func requireAddedRows(t *testing.T, base fixtureBase, rows []addedRow) {
	t.Helper()
	t.Logf("added migrations: the fixture base's migration took %v, its seed %v", base.migrated, base.seeded)
	admin := base.admin
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAddedRow(t, admin, base, row)
		})
	}
}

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

type pinnedSetting struct {
	name, value string
	startup     bool
}

var pinnedSettings = []pinnedSetting{
	{name: "enable_partition_pruning", value: "off", startup: true},
	{name: "constraint_exclusion", value: "off", startup: true},
	{name: "max_parallel_workers_per_gather", value: "0", startup: true},
	{name: "debug_parallel_query", value: "off", startup: true},
	{name: "track_counts", value: "on"},
}

func openCountingCopy(t *testing.T, admin url.URL, template string) *Store {
	t.Helper()
	var startup []string
	for _, pinned := range pinnedSettings {
		if pinned.startup {
			startup = append(startup, pinned.name+"="+pinned.value)
		}
	}
	store, err := Open(context.Background(), copyOfTemplate(t, admin, template, startup...))
	if err != nil {
		t.Fatalf("open the copy of %s: %v", template, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
	})
	return withTestDeadline(t, store)
}

func fsFiles(files fstest.MapFS) map[string]string {
	texts := make(map[string]string, len(files))
	for name, file := range files {
		texts[strings.TrimPrefix(name, "migrations/")] = string(file.Data)
	}
	return texts
}
