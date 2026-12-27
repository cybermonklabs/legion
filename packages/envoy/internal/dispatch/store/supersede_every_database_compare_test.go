package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type supersedePairCase struct {
	old, next pgmigrate.Migration
	entry     supersedecases.Entry
}

type supersedeDatabase struct {
	store   *Store
	history string
}

type supersedeHistoryResult struct {
	history  string
	complete bool
	err      error
}

func (r *supersedeHistoryResult) fail(err error) {
	if err != nil {
		r.err = err
	}
}

type supersedeCopies struct {
	admin url.URL
	pool  *pgxpool.Pool
	mu    sync.Mutex
	names map[string]*testing.T
}

func newSupersedeCopies(t *testing.T) *supersedeCopies {
	t.Helper()
	admin := adminDatabaseURL(t)
	config, err := pgxpool.ParseConfig(admin.String())
	if err != nil {
		t.Fatal("the supersede database admin connection settings are invalid")
	}
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the supersede database admin pool: %v", err)
	}
	copies := &supersedeCopies{admin: admin, pool: pool, names: map[string]*testing.T{}}
	t.Cleanup(func() {
		copies.drop(t, nil)
		testwait.Returns(t, "every connection of the supersede admin pool to come back, so the pool closes", pool.Close)
	})
	return copies
}

func compareSupersededDatabases(t *testing.T, ctx context.Context, files fs.FS, entries map[string]supersedecases.Entry, copies *supersedeCopies) error {
	t.Helper()
	t.Cleanup(func() { copies.drop(t, t) })
	set, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		return err
	}
	texts := pgmigrate.EarlierTexts{FirstText: true, Versions: map[int]string{}}
	for _, m := range set {
		if applied, ok := earlierTexts.Versions[m.Version]; ok {
			texts.Versions[m.Version] = applied
		}
	}
	if err := pgmigrate.RecordEarlierTexts(set, texts); err != nil {
		return err
	}
	var newest *pgmigrate.Migration
	for i := range set {
		if set[i].Baseline != nil {
			newest = &set[i]
		}
	}
	covered := map[int]bool{}
	if newest != nil {
		for _, c := range newest.Baseline.Covers {
			covered[c.Version] = true
		}
	}
	var pairs []supersedePairCase
	for _, n := range set {
		if n.Supersedes == nil || covered[n.Version] {
			continue
		}
		at := slices.IndexFunc(set, func(m pgmigrate.Migration) bool {
			return m.Name == n.Supersedes.Name || slices.Contains(m.Replaces, *n.Supersedes)
		})
		if at < 0 {
			return fmt.Errorf("%s: superseded migration %s is absent", n.Name, n.Supersedes.Name)
		}
		entry, ok := entries[n.Name]
		if !ok {
			return fmt.Errorf("%s supersedes %s but has no supersedecases entry", n.Name, set[at].Name)
		}
		if err := validateSupersedeEntry(n.Name, entry); err != nil {
			return err
		}
		pairs = append(pairs, supersedePairCase{set[at], n, entry})
	}
	if len(pairs) == 0 {
		t.Log("supersede: newest baseline covers every superseding migration; no uncovered pair")
		return nil
	}
	slices.SortFunc(pairs, func(a, b supersedePairCase) int { return a.old.Version - b.old.Version })
	lowest := pairs[0].old.Version
	prefixVersions := map[int]bool{}
	for _, m := range set {
		prefixVersions[m.Version] = m.Version < lowest || covered[m.Version] || m.Baseline != nil
	}
	prefix := migrationSubset(t, files, func(v int) bool { return prefixVersions[v] })
	seeded := supersedeSeededDatabase(t, ctx, prefix)
	mixes := supersedeMixes(pairs)

	databases := make([]supersedeDatabase, len(mixes))
	runResults := make([]supersedeHistoryResult, len(mixes))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, skipped := range mixes {
		result := &runResults[i]
		result.history = supersedeHistoryName(pairs, skipped)
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			store, err := openSupersedeStore(t, ctx, copies, seeded)
			if err != nil {
				result.fail(err)
				result.complete = true
				return
			}
			databases[i].store = store
			history, err := runSupersedeHistory(t, ctx, copies, store, set, pairs, skipped, result)
			result.fail(err)
			result.complete = true
			if err != nil {
				return
			}
			databases[i].history = history
			result.history = history
		})
	}
	wg.Wait()
	var historyErrors []error
	for _, result := range runResults {
		if result.err != nil {
			historyErrors = append(historyErrors, fmt.Errorf("supersede %s: %w", result.history, result.err))
		}
		if !result.complete {
			historyErrors = append(historyErrors, fmt.Errorf("supersede %s: history incomplete before publishing its comparison database", result.history))
		}
	}
	if err := errors.Join(historyErrors...); err != nil {
		return err
	}
	if t.Failed() {
		return fmt.Errorf("a supersede history failed before publishing its comparison database")
	}

	allowed := make([]supersedecases.Entry, len(pairs))
	for i, pair := range pairs {
		allowed[i] = pair.entry
	}
	for _, database := range databases {
		pooled, err := database.store.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		err = dbcompare.NormalizeSuperseded(ctx, pooled.Conn(), allowed)
		pooled.Release()
		if err != nil {
			return fmt.Errorf("%s normalization: %w", database.history, err)
		}
	}
	schemas := make([]string, len(databases))
	schemaErrors := make([]error, len(databases))
	var reading sync.WaitGroup
	for i, database := range databases {
		reading.Go(func() {
			schemas[i], schemaErrors[i] = dbcompare.SchemaDump(ctx, database.store.Pool.Config().ConnString())
		})
	}
	reading.Wait()
	if err := errors.Join(schemaErrors...); err != nil {
		return err
	}
	for i, database := range databases[1:] {
		if diff := dbcompare.SchemaDiff(schemas[0], schemas[i+1]); diff != "" {
			return fmt.Errorf("schema differs for %s against %s: %s", databases[0].history, database.history, diff)
		}
	}
	return nil
}

type supersedeSeedTemplate struct {
	built chan struct{}
	name  string
	err   error
}

var supersedeSeedTemplates sync.Map

func supersedeSeededDatabase(t *testing.T, ctx context.Context, prefix fs.FS) string {
	t.Helper()
	admin := adminDatabaseURL(t)
	key := testDatabaseURL(t) + "\x00" + migrationSetDigest(t, prefix)
	candidate := &supersedeSeedTemplate{built: make(chan struct{})}
	found, loaded := supersedeSeedTemplates.LoadOrStore(key, candidate)
	template := found.(*supersedeSeedTemplate)
	if !loaded {
		template.err = fmt.Errorf("the test building the supersede seed ended before publishing it")
		func() {
			defer close(template.built)
			template.name, template.err = buildSupersedeSeed(t, ctx, admin, prefix)
		}()
	} else {
		select {
		case <-template.built:
		case <-ctx.Done():
			t.Fatalf("wait for the exact-prefix supersede seed: %v", ctx.Err())
		}
	}
	if template.err != nil {
		t.Fatalf("build the exact-prefix supersede seed: %v", template.err)
	}
	t.Logf("supersede: seed template %s matches %s", template.name, migrationSetDigest(t, prefix))
	return template.name
}

func buildSupersedeSeed(t *testing.T, ctx context.Context, admin url.URL, prefix fs.FS) (string, error) {
	t.Helper()
	name := "dispatch_template_" + randomDatabaseSuffix(t)
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		return "", fmt.Errorf("connect to make the supersede seed: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		return "", fmt.Errorf("create the supersede seed: %w", err)
	}
	migratedTemplates.mu.Lock()
	migratedTemplates.made = append(migratedTemplates.made, name)
	migratedTemplates.mu.Unlock()
	if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" set jit = off"); err != nil {
		return "", fmt.Errorf("disable JIT on the supersede seed: %w", err)
	}
	store, err := Open(ctx, databaseOn(admin, name))
	if err != nil {
		return "", fmt.Errorf("open the supersede seed: %w", err)
	}
	defer func() { store.Pool.Close() }()
	withTestDeadline(t, store)
	if err := migrateSupersedeSeed(ctx, store, prefix); err != nil {
		return "", fmt.Errorf("migrate the supersede seed through its exact prefix: %w", err)
	}
	seedConn, err := store.Pool.Acquire(ctx)
	if err != nil {
		return "", fmt.Errorf("acquire the supersede seed connection: %w", err)
	}
	seeded := seedEveryTable(t.Logf)(ctx, seedConn.Conn())
	seedConn.Release()
	if seeded != nil {
		return "", fmt.Errorf("seed every table of the supersede prefix: %w", seeded)
	}
	store.Pool.Close()
	if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" with allow_connections false"); err != nil {
		return "", fmt.Errorf("close the supersede seed to new connections: %w", err)
	}
	return name, nil
}

func migrateSupersedeSeed(ctx context.Context, store *Store, prefix fs.FS) error {
	set, err := store.loadSet(func() ([]pgmigrate.Migration, error) {
		return pgmigrate.LoadBuilt(prefix, "migrations")
	})
	if err != nil {
		return err
	}
	store.locking = store.locking.ForRun()
	recorded, err := store.prepareVersionTableWith(ctx, store.locking, set)
	if err != nil {
		return err
	}
	selected := func(int) bool { return true }
	plan := pgmigrate.PlanRun(set, recorded, selected, pgmigrate.NormalRun)
	for plan.Baseline != nil {
		baseline := *plan.Baseline
		rewritten, _, err := store.executeBaselineWith(ctx, store.locking, set, baseline)
		if err != nil {
			return fmt.Errorf("apply migration %d: %w", baseline.Version, err)
		}
		if err := store.vacuumRewritten(ctx, store.locking, baseline, rewritten); err != nil {
			return fmt.Errorf("apply migration %d: %w", baseline.Version, err)
		}
		if recorded, err = store.prepareVersionTableWith(ctx, store.locking, set); err != nil {
			return err
		}
		plan = pgmigrate.PlanRun(set, recorded, selected, pgmigrate.NormalRun)
	}
	for _, migration := range plan.Steps {
		if err := applyForTemplate(store, ctx, set, migration); err != nil {
			return fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
	}
	return nil
}

func validateSupersedeEntry(name string, entry supersedecases.Entry) error {
	for _, object := range entry.Objects {
		if object.Name == "" || strings.TrimSpace(object.RemoveSQL) == "" || strings.TrimSpace(object.Reason) == "" {
			return fmt.Errorf("%s: listed object %q needs a name, removal statement and reason", name, object.Name)
		}
		if object.PurposefulDrop && strings.TrimSpace(object.LockReason) == "" {
			return fmt.Errorf("%s: purposeful drop %s needs a lock reason", name, object.Name)
		}
	}
	return nil
}

func supersedeMixes(pairs []supersedePairCase) [][]bool {
	n := len(pairs)
	var candidates [][]bool
	if n <= 3 {
		for bits := range 1 << n {
			skipped := make([]bool, n)
			for i := range n {
				skipped[i] = bits&(1<<i) != 0
			}
			candidates = append(candidates, skipped)
		}
	} else {
		candidates = append(candidates, make([]bool, n))
		all := make([]bool, n)
		for i := range n {
			all[i] = true
		}
		candidates = append(candidates, all)
		for i := range n {
			one, except := make([]bool, n), slices.Clone(all)
			one[i], except[i] = true, false
			candidates = append(candidates, one, except)
		}
	}
	seen := map[string]bool{}
	var mixes [][]bool
	for _, skipped := range candidates {
		possible := true
		for i, pair := range pairs {
			if skipped[i] {
				continue
			}
			for _, required := range pair.entry.Requires {
				for j, other := range pairs {
					if other.old.Name == required && skipped[j] {
						possible = false
					}
				}
			}
		}
		key := fmt.Sprint(skipped)
		if possible && !seen[key] {
			seen[key] = true
			mixes = append(mixes, skipped)
		}
	}
	return mixes
}

func supersedeHistoryName(pairs []supersedePairCase, skipped []bool) string {
	var appliedNames, skippedNames []string
	for i, pair := range pairs {
		if skipped[i] {
			skippedNames = append(skippedNames, pair.old.Name)
		} else {
			appliedNames = append(appliedNames, pair.old.Name)
		}
	}
	return fmt.Sprintf("applied=%v skipped=%v", appliedNames, skippedNames)
}

func runSupersedeHistory(t *testing.T, ctx context.Context, copies *supersedeCopies, store *Store, set []pgmigrate.Migration, pairs []supersedePairCase, skipped []bool, result *supersedeHistoryResult) (string, error) {
	t.Helper()
	history := supersedeHistoryName(pairs, skipped)
	recorded, err := store.prepareVersionTable(ctx, set)
	if err != nil {
		return history, err
	}
	excluded := map[int]bool{}
	for i, pair := range pairs {
		excluded[pair.next.Version] = !skipped[i]
	}
	plan := pgmigrate.PlanRun(set, recorded, func(v int) bool { return !excluded[v] }, pgmigrate.NormalRun)
	if plan.Baseline != nil {
		return history, fmt.Errorf("comparison clone unexpectedly planned baseline %s", plan.Baseline.Name)
	}
	steps := slices.Clone(plan.Steps)
	for _, pair := range pairs {
		if excluded[pair.next.Version] {
			steps = append(steps, pair.next)
		}
	}
	slices.SortFunc(steps, func(a, b pgmigrate.Migration) int { return a.Version - b.Version })
	beforeL, afterL := map[int]supersedeCatalog{}, map[int]supersedeCatalog{}
	for _, m := range steps {
		li := slices.IndexFunc(pairs, func(pair supersedePairCase) bool { return pair.old.Version == m.Version })
		ni := slices.IndexFunc(pairs, func(pair supersedePairCase) bool { return pair.next.Version == m.Version })
		if li >= 0 {
			if beforeL[m.Version], err = readSupersedeCatalog(ctx, store.Pool); err != nil {
				return history, err
			}
		}
		var preN *Store
		var preCatalog supersedeCatalog
		if ni >= 0 {
			if !skipped[ni] {
				if preCatalog, err = readSupersedeCatalog(ctx, store.Pool); err != nil {
					return history, err
				}
			}
			if m.DownName != "" {
				preN, err = supersedeCopy(t, ctx, copies, store, result)
				if err != nil {
					return history, err
				}
			}
		}
		apply := (*Store).applyMigration
		if li < 0 && ni < 0 && m.Supersedes == nil {
			apply = applyForTemplate
		}
		if err := apply(store, ctx, set, m); err != nil {
			err = fmt.Errorf("apply %s: %w", m.Name, err)
			result.fail(err)
			if preN != nil {
				supersedeDiscard(t, preN)
			}
			return history, err
		}
		if li >= 0 {
			if afterL[m.Version], err = readSupersedeCatalog(ctx, store.Pool); err != nil {
				return history, err
			}
		}
		if ni < 0 {
			continue
		}
		pair := pairs[ni]
		if !skipped[ni] {
			post, err := readSupersedeCatalog(ctx, store.Pool)
			if err != nil {
				result.fail(err)
				if preN != nil {
					supersedeDiscard(t, preN)
				}
				return history, err
			}
			changes := supersedeRetentionChanges(beforeL[pair.old.Version], afterL[pair.old.Version], preCatalog, post)
			if err := checkSupersedeRetention(pair, changes); err != nil {
				result.fail(err)
				if preN != nil {
					supersedeDiscard(t, preN)
				}
				return history, err
			}
		}
		if m.DownName != "" {
			if err := supersedeRollback(t, ctx, preN, set, pair); err != nil {
				result.fail(err)
				supersedeDiscard(t, preN)
				return history, err
			}
			t.Logf("supersede: %s %s restores pre-N schema and N reapplies on disposable copy; %s", pair.old.Name, m.DownName, history)
		}
		if preN != nil {
			supersedeDiscard(t, preN)
		}
	}
	rows, err := pgmigrate.ReadRecorded(ctx, store.Pool, versionTable)
	if err != nil {
		return history, err
	}
	byVersion := map[int]pgmigrate.Recorded{}
	for _, row := range rows {
		byVersion[row.Version] = row
	}
	for _, m := range set {
		row, ok := byVersion[m.Version]
		if !ok || row.Identity != m.RecordedIdentity() {
			return history, fmt.Errorf("version table does not record %s with its identity", m.Name)
		}
	}
	actual := make([]bool, len(pairs))
	for i, pair := range pairs {
		row := byVersion[pair.old.Version]
		actual[i] = row.Applied == pair.next.AppliedChecksum()
		if actual[i] != skipped[i] {
			return history, fmt.Errorf("version row for %s has applied checksum %s: wanted skipped=%t", pair.old.Name, row.Applied, skipped[i])
		}
		if !actual[i] && row.Applied != pair.old.AppliedChecksum() {
			return history, fmt.Errorf("version row for applied %s records wrong text %s", pair.old.Name, row.Applied)
		}
	}
	history = supersedeHistoryName(pairs, actual)
	t.Logf("supersede: actual version rows %s", history)
	return history, nil
}

func (copies *supersedeCopies) drop(t *testing.T, owner *testing.T) {
	copies.mu.Lock()
	var names []string
	for name, madeBy := range copies.names {
		if owner == nil || madeBy == owner {
			names = append(names, name)
		}
	}
	copies.mu.Unlock()
	if len(names) == 0 {
		return
	}
	ctx, cancel := testdb.DropContext(t)
	defer cancel()
	workers := min(4, len(names))
	var dropping sync.WaitGroup
	for i := range workers {
		dropping.Go(func() {
			for j := i; j < len(names); j += workers {
				name := names[j]
				pooled, err := copies.pool.Acquire(ctx)
				if err != nil {
					t.Errorf("acquire an admin connection to drop the supersede databases: %v", err)
					return
				}
				err = testdb.Drop(ctx, pooled.Conn(), name)
				pooled.Release()
				if err != nil {
					t.Errorf("drop the supersede database %s: %v", name, err)
					continue
				}
				copies.mu.Lock()
				delete(copies.names, name)
				copies.mu.Unlock()
			}
		})
	}
	dropping.Wait()
}

func openSupersedeStore(t *testing.T, ctx context.Context, copies *supersedeCopies, template string) (*Store, error) {
	t.Helper()
	name, err := testdb.NewDatabaseName("dispatch_test")
	if err != nil {
		return nil, err
	}
	statement := "create database " + pgx.Identifier{name}.Sanitize() +
		" template " + pgx.Identifier{template}.Sanitize() + " strategy file_copy"
	if _, err := copies.pool.Exec(ctx, statement); err != nil {
		return nil, fmt.Errorf("copy the supersede database %s to %s: %w", template, name, err)
	}
	copies.mu.Lock()
	copies.names[name] = t
	copies.mu.Unlock()
	if _, err := copies.pool.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return nil, fmt.Errorf("disable JIT on the supersede database %s: %w", name, err)
	}
	store, err := Open(ctx, testdb.DatabaseURL(copies.admin, name))
	if err != nil {
		return nil, fmt.Errorf("open the copy of %s: %w", template, err)
	}
	t.Cleanup(func() {
		if store.Pool != nil {
			testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
		}
	})
	return withTestDeadline(t, store), nil
}

func supersedeCopy(t *testing.T, ctx context.Context, copies *supersedeCopies, store *Store, result *supersedeHistoryResult) (*Store, error) {
	t.Helper()
	dsn := store.Pool.Config().ConnString()
	dbName := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	store.Pool = nil
	clone, err := openSupersedeStore(t, ctx, copies, dbName)
	if err != nil {
		return nil, err
	}
	reopened, err := Open(ctx, dsn)
	if err != nil {
		err = fmt.Errorf("reopen %s after cloning: %w", dbName, err)
		result.fail(err)
		supersedeDiscard(t, clone)
		return nil, err
	}
	store.Pool = reopened.Pool
	return clone, nil
}

func supersedeDiscard(t *testing.T, store *Store) {
	t.Helper()
	if store == nil || store.Pool == nil {
		return
	}
	name := store.Pool.Config().ConnConfig.Database
	testwait.Returns(t, "every connection of the disposable supersede database "+name+" to come back, so the pool closes", store.Pool.Close)
	store.Pool = nil
}

func supersedeRollback(t *testing.T, ctx context.Context, copy *Store, set []pgmigrate.Migration, pair supersedePairCase) error {
	t.Helper()
	before, err := dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
	if err != nil {
		return err
	}
	if err := copy.applyMigration(ctx, set, pair.next); err != nil {
		return fmt.Errorf("rollback trial apply %s: %w", pair.next.Name, err)
	}
	pooled, err := copy.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	err = applyStatements(ctx, pooled.Conn(), pgmigrate.Statements(pair.next.Down))
	pooled.Release()
	if err != nil {
		return fmt.Errorf("rollback %s of %s after %s: %w", pair.next.DownName, pair.next.Name, pair.old.Name, err)
	}
	after, err := dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
	if err != nil {
		return err
	}
	if diff := dbcompare.SchemaDiff(before, after); diff != "" {
		return fmt.Errorf("rollback %s does not restore schema before %s: %s", pair.next.DownName, pair.next.Name, diff)
	}
	if _, err := copy.Pool.Exec(ctx, "delete from schema_migrations where version = $1", pair.next.Version); err != nil {
		return err
	}
	if err := copy.applyMigration(ctx, set, pair.next); err != nil {
		return fmt.Errorf("rollback reapply %s: %w", pair.next.Name, err)
	}
	return nil
}
