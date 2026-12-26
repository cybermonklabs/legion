package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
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
	if _, err := store.applyPending(ctx, head, func(version int) bool { return !recorded[version] }); err != nil {
		noted := note(err)
		var failures []string
		applied := recordedVersions(t, store)
		for _, migration := range added {
			if refused[migration.Name] || slices.Contains(applied, migration.Version) {
				continue
			}
			if _, err := store.applyPending(ctx, head, func(version int) bool { return version == migration.Version }); err != nil && !note(err) {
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
	built    chan struct{}
	failed   bool
	name     string
	admin    url.URL
	made     map[uint32]string
	isolated bool
	restored bool
	metadata string
}

var seededTemplates = struct {
	sync.Mutex
	sets map[string]*seededTemplate
}{sets: map[string]*seededTemplate{}}

func seededTemplateOf(t *testing.T, what string, set fs.FS, dumpVariable string, executable []pgmigrate.Migration) seededTemplate {
	t.Helper()
	key := migrationSetDigest(t, set)
	dump := dumpVariable
	if !filepath.IsAbs(dump) {
		dump = runfilesPath(t, dumpVariable)
	}
	base, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	route := templateMigrationsRoute(base, executable)
	isolated := route.isolated
	metadata := ""
	if dump != "" {
		written := readSeededTemplateMade(t, dump)
		if written.Set != key {
			t.Fatalf("%s is the seeded template of the set %s, not of %s", dump, written.Set, key)
		}
		isolated = isolated || written.Isolated
		if !isolated {
			encoded, err := json.Marshal(written.IndexAttributes)
			if err != nil {
				t.Fatal(err)
			}
			metadata = string(encoded)
		}
	}
	if isolated {
		dump = ""
	}
	if isolated {
		template := seededTemplate{name: "dispatch_template_" + randomDatabaseSuffix(t), admin: isolatedTemplateAdmin(t), isolated: true}
		buildSeededTemplate(t, &template, what, set, key, dump)
		return template
	}
	seededTemplates.Lock()
	if made, ok := seededTemplates.sets[key]; ok {
		seededTemplates.Unlock()
		testwait.Receive(t, "the build of the seeded template of "+what, made.built)
		if made.failed {
			t.Fatalf("the build of the seeded template of %s (%s) failed in the test that started it", what, key)
		}
		if metadata != "" && made.metadata != metadata {
			t.Fatalf("the supplied seeded template's metadata differs from the cached template of %s (%s)", what, key)
		}
		return *made
	}
	template := &seededTemplate{built: make(chan struct{}), failed: true, name: "dispatch_template_" + randomDatabaseSuffix(t), admin: adminDatabaseURL(t), metadata: metadata}
	seededTemplates.sets[key] = template
	seededTemplates.Unlock()
	defer close(template.built)
	buildSeededTemplate(t, template, what, set, key, dump)
	template.failed = false
	return *template
}

func buildSeededTemplate(t *testing.T, template *seededTemplate, what string, set fs.FS, key, dump string) {
	t.Helper()
	adminExec(t, template.admin, "create database "+template.name+" strategy file_copy")
	if !template.isolated {
		migratedTemplates.mu.Lock()
		migratedTemplates.made = append(migratedTemplates.made, template.name)
		migratedTemplates.mu.Unlock()
	}
	adminExec(t, template.admin, testdb.WithoutJIT(template.name))
	if dump != "" {
		start := time.Now()
		made, migrated, seeded, err := restoreSeededTemplateError(t, template.admin, template.name, set, dump)
		var topology *templateIndexTopologyError
		switch {
		case err == nil:
			template.made, template.restored = made, true
			t.Logf("added migrations: the seeded template of %s (%s): its restore took %v; its Bazel action's migration took %v, its seed %v", what, key, time.Since(start), migrated, seeded)
		case errors.As(err, &topology):
			t.Logf("added migrations: the seeded template of %s (%s) requires database-local replay: %v", what, key, topology)
			adminExec(t, template.admin, "drop database "+template.name)
			adminExec(t, template.admin, "create database "+template.name+" strategy file_copy")
			adminExec(t, template.admin, testdb.WithoutJIT(template.name))
		default:
			t.Fatal(err)
		}
	}
	if !template.restored {
		ctx := context.Background()
		store, err := Open(ctx, databaseOn(template.admin, template.name))
		if err != nil {
			t.Fatalf("open the seeded template of %s: %v", what, err)
		}
		withTestDeadline(t, store)
		defer store.Pool.Close()
		var migrated, seeded time.Duration
		template.made, migrated, seeded = migrateAndSeed(t, ctx, store, set)
		t.Logf("added migrations: the seeded template of %s (%s): its migration took %v, its seed %v; isolated=%t", what, key, migrated, seeded, template.isolated)
		store.Pool.Close()
	}
	adminExec(t, template.admin, "alter database "+template.name+" with allow_connections false")
}

func seededChangeBaseTemplate(t *testing.T) seededTemplate {
	t.Helper()
	base, _, head, _ := applyOrderSets(t)
	executable, err := pgmigrate.LoadBuilt(head, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	dumpVariable := changeBaseSeededTemplate
	if os.Getenv("DISPATCH_MIGRATION_BASE") != "" {
		dumpVariable = ""
	}
	return seededTemplateOf(t, "the change base", migrationSubset(t, base, func(int) bool { return true }), dumpVariable, executable)
}

func seededEmbeddedTemplate(t *testing.T, executable []pgmigrate.Migration) seededTemplate {
	t.Helper()
	return seededTemplateOf(t, "the embedded set", migrationFiles, embeddedSeededTemplate, executable)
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
	admitted pgmigrate.AdmittedTexts
	isolated bool
}

func newFixtureBase(t *testing.T, base fstest.MapFS, admitted pgmigrate.AdmittedTexts) fixtureBase {
	t.Helper()
	admin := adminDatabaseURL(t)
	isolated := templateSetRoute(t, base).isolated
	if isolated {
		admin = isolatedTemplateAdmin(t)
	}
	return newFixtureBaseOn(t, admin, base, admitted, isolated)
}

func newFixtureBaseOn(t *testing.T, admin url.URL, base fstest.MapFS, admitted pgmigrate.AdmittedTexts, isolated bool) fixtureBase {
	t.Helper()
	store, err := Open(t.Context(), testdb.DatabaseOn(t, admin.String(), "", "dispatch_test"))
	if err != nil {
		t.Fatal(err)
	}
	withTestDeadline(t, store)
	defer store.Pool.Close()
	store.admitted = admitted
	_, migrated, seeded := migrateAndSeed(t, t.Context(), store, base)
	return fixtureBase{name: store.Pool.Config().ConnConfig.Database, admin: admin, files: base, migrated: migrated, seeded: seeded, admitted: admitted, isolated: isolated}
}

func requireAddedRows(t *testing.T, base fixtureBase, rows []addedRow) {
	t.Helper()
	t.Logf("added migrations: the fixture base's migration took %v, its seed %v", base.migrated, base.seeded)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAddedRow(t, base, row)
		})
	}
}

func requireAddedRow(t *testing.T, base fixtureBase, row addedRow) *Store {
	t.Helper()
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base.files), row.added), "migrations")
	if err != nil {
		t.Fatalf("load the head: %v", err)
	}
	baseSet, err := pgmigrate.LoadBuilt(base.files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if base.isolated || templateMigrationsRoute(baseSet, head).isolated {
		base = newFixtureBaseOn(t, isolatedTemplateAdmin(t), base.files, base.admitted, true)
	}
	store := openCountingCopy(t, base.admin, base.name)
	store.admitted = row.admitted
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
	return store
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
