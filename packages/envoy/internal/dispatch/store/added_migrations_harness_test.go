package store

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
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

func seededBase(t *testing.T, ctx context.Context, base fs.FS, admitted pgmigrate.AdmittedTexts) (*Store, time.Duration, time.Duration) {
	t.Helper()
	store := openEmptyTestStore(t)
	store.admitted = admitted
	_, migrated, seeded := migrateAndSeed(t, ctx, store, base)
	return store, migrated, seeded
}

func migrateAndSeed(t *testing.T, ctx context.Context, store *Store, base fs.FS) (map[uint32]string, time.Duration, time.Duration) {
	t.Helper()
	start := time.Now()
	made, err := migrateMakingKeys(ctx, store, base)
	if err != nil {
		t.Fatalf("migrate the database through the base: %v", err)
	}
	migrated := time.Since(start)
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

// A statement check makes the runner send each statement alone, and each runner call has a setup
// of its own, so the steps apply one call each, and only those that make a table are checked.
func migrateMakingKeys(ctx context.Context, store *Store, set fs.FS) (map[uint32]string, error) {
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		return nil, err
	}
	plan := pgmigrate.PlanRun(migrations, nil, func(int) bool { return true })
	if plan.Baseline != nil {
		baseline := map[int]bool{plan.Baseline.Version: true}
		for _, covered := range plan.Baseline.Baseline.Covers {
			baseline[covered.Version] = true
		}
		for _, m := range migrations {
			if m.Baseline != nil && m.Version < plan.Baseline.Version {
				baseline[m.Version] = true
			}
		}
		if err := store.applyPending(ctx, migrations, func(version int) bool { return baseline[version] }); err != nil {
			return nil, err
		}
	} else if _, err := store.prepareVersionTable(ctx, migrations); err != nil {
		return nil, err
	}
	keys := &madeKeys{}
	if err := keys.baseline(ctx, store.Pool); err != nil {
		return nil, err
	}
	superseded := store.supersededByVersion()
	defer func() { store.statementCheck = nil }()
	for _, m := range plan.Steps {
		if entry, ok := superseded[m.Version]; ok {
			if err := store.recordSupersededMigration(ctx, store.locking, migrations, m, entry); err != nil {
				return nil, fmt.Errorf("record superseded migration %d: %w", m.Version, err)
			}
			continue
		}
		store.statementCheck = nil
		if makesTable(m) {
			store.statementCheck = keys
		}
		if err := store.applyMigration(ctx, migrations, m); err != nil {
			return nil, fmt.Errorf("apply migration %d: %w", m.Version, err)
		}
	}
	return keys.made, nil
}

func makesTable(m pgmigrate.Migration) bool {
	for piece := range readLater(m.SQL).pieces {
		if createsTable(m.SQL, piece) {
			return true
		}
	}
	return false
}

// migrateMakingKeys reads, by table and name, the keys madeKeys reads when it checks every
// migration: the baseline's, those of the tables a migration below the baseline that it does not
// cover creates, and those a create table makes after it, and not a key an alter table adds, in
// the migration that creates its table or a later one, and not one dropped and added again.
func TestAddedMigrationsReadTheMadeKeysOnlyWhereATableIsMade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const covered = "create table t (id int primary key, k int unique)"
	set := craftedSet(map[string]string{
		"0001_t.up.sql":        covered,
		"0002_u.up.sql":        "create table u (id int primary key)",
		"0003_baseline.up.sql": baselineCovering(t, func(int) string { return "0001_t.up.sql" }, []string{covered}, covered+";\n"),
		"0004_t.up.sql":        "alter table t add constraint t_id_k unique (id, k)",
		"0005_v.up.sql":        "create table v (a int primary key, b int, unique (b));\nalter table v add constraint v_a_b unique (a, b)",
		"0006_v.up.sql":        "-- pgmigrate:non-transactional\ncreate index concurrently if not exists v_b_idx on v (b)",
		"0007_x.up.sql":        "create table x (a int primary key)",
		"0008_x.up.sql":        "alter table x drop constraint x_pkey;\nalter table x add constraint x_pkey primary key (a)",
	})
	names := func(store *Store, made map[uint32]string) []string {
		t.Helper()
		oids := slices.Collect(maps.Keys(made))
		var got []string
		if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(conrelid::regclass::text || '.' || conname), '{}') from pg_constraint where oid = any($1::oid[])`, oids).Scan(&got); err != nil {
			t.Fatalf("read the made keys' names: %v", err)
		}
		slices.Sort(got)
		return got
	}
	everyMigration := openEmptyTestStore(t)
	keys := &madeKeys{}
	everyMigration.statementCheck = keys
	if err := everyMigration.migrate(ctx, set); err != nil {
		t.Fatalf("migrate with the check on every migration: %v", err)
	}
	everyMigration.statementCheck = nil
	made, err := keys.keys(ctx, everyMigration.Pool)
	if err != nil {
		t.Fatal(err)
	}
	want := names(everyMigration, made)
	onlyWhereMade := openEmptyTestStore(t)
	made, err = migrateMakingKeys(ctx, onlyWhereMade, set)
	if err != nil {
		t.Fatalf("migrate with the check only where a table is made: %v", err)
	}
	if got := names(onlyWhereMade, made); !slices.Equal(got, want) {
		t.Errorf("the made keys with the check only where a table is made are %q, want %q, those of the check on every migration", got, want)
	}
	for _, key := range []string{"t.t_pkey", "t.t_k_key", "u.u_pkey", "v.v_pkey", "v.v_b_key"} {
		if !slices.Contains(want, key) {
			t.Errorf("the check on every migration reads no made key %s: %q", key, want)
		}
	}
	for _, key := range []string{"t.t_id_k", "v.v_a_b", "x.x_pkey"} {
		if slices.Contains(want, key) {
			t.Errorf("the check on every migration reads %s as made: %q", key, want)
		}
	}
}

type seededTemplate struct {
	built    chan struct{}
	failed   bool
	name     string
	made     map[uint32]string
	migrated time.Duration
	seeded   time.Duration
}

var seededTemplates = struct {
	sync.Mutex
	sets map[string]*seededTemplate
}{sets: map[string]*seededTemplate{}}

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

func seededChangeBaseTemplate(t *testing.T) seededTemplate {
	t.Helper()
	base, _, _, _ := applyOrderSets(t)
	return seededTemplateOf(t, "the change base", migrationSubset(t, base, func(int) bool { return true }))
}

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

type addedRow struct {
	name     string
	added    map[string]string
	admitted pgmigrate.AdmittedTexts
	count    int
	refused  []string
}

type fixtureBase struct {
	name     string
	files    fstest.MapFS
	migrated time.Duration
	seeded   time.Duration
}

func newFixtureBase(t *testing.T, base fstest.MapFS, admitted pgmigrate.AdmittedTexts) fixtureBase {
	t.Helper()
	store, migrated, seeded := seededBase(t, context.Background(), base, admitted)
	name := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	return fixtureBase{name: name, files: base, migrated: migrated, seeded: seeded}
}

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
	store, err := Open(context.Background(), testdb.DatabaseOn(t, admin.String(), template, "dispatch_test", startup...))
	if err != nil {
		t.Fatalf("open the copy of %s: %v", template, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
	})
	return store
}

func fsFiles(files fstest.MapFS) map[string]string {
	texts := make(map[string]string, len(files))
	for name, file := range files {
		texts[strings.TrimPrefix(name, "migrations/")] = string(file.Data)
	}
	return texts
}
