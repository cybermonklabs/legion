package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	proof     supersedeTest
}
type supersedeDatabase struct {
	store   *Store
	history string
	ran     map[string]bool
}

type supersedeHistoryResult struct {
	history         string
	complete        bool
	impossible      bool
	beforeL, afterL map[int]dbcompare.Catalog
	err             error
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

func compareSupersededDatabases(t *testing.T, ctx context.Context, files fs.FS, entries map[string]supersedecases.Entry, proofs map[string]supersedeTest, copies *supersedeCopies) error {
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
		proof, ok := proofs[n.Name]
		if !ok {
			return fmt.Errorf("L %s N %s: missing N's own test", set[at].Name, n.Name)
		}
		if proof.rows == nil {
			return fmt.Errorf("L %s N %s: test needs final rows and write assertions", set[at].Name, n.Name)
		}
		if proof.oldRows == nil && strings.TrimSpace(proof.noOldRows) == "" {
			return fmt.Errorf("L %s N %s: test needs oldRows (old-form rows) or a reason why there are none", set[at].Name, n.Name)
		}
		if proof.oldReader == nil && strings.TrimSpace(proof.noOldReader) == "" {
			return fmt.Errorf("L %s N %s: test needs the older release's statements or a reason why it uses nothing L made or changed", set[at].Name, n.Name)
		}
		for _, name := range slices.Sorted(maps.Keys(proof.changes)) {
			if !slices.ContainsFunc(entry.Changes, func(change supersedecases.Change) bool { return change.Name == name }) {
				return fmt.Errorf("retention for L %s N %s: older-release statement assertion for %s is absent from Changes", set[at].Name, n.Name, name)
			}
		}
		pairs = append(pairs, supersedePairCase{set[at], n, entry, proof})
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
	seedStarted := time.Now()
	seeded := supersedeSeededDatabase(t, ctx, prefix)
	t.Logf("supersede: seeded start in %s", time.Since(seedStarted))
	mixes := supersedeMixes(pairs)

	for _, pair := range pairs {
		for _, need := range pair.entry.Needs {
			landed := slices.IndexFunc(pairs, func(p supersedePairCase) bool { return p.old.Name == need.Landed })
			required := slices.IndexFunc(pairs, func(p supersedePairCase) bool { return p.old.Name == need.Requires })
			if landed < 0 || required < 0 || pairs[required].old.Version >= pairs[landed].old.Version {
				return fmt.Errorf("impossible mix declaration in N %s: L %s must require a lower superseded L %s", pair.next.Name, need.Landed, need.Requires)
			}
			later := pairs[landed].next.Version
			if pairs[required].next.Version > later {
				later = pairs[required].next.Version
			}
			if pair.next.Version != later {
				return fmt.Errorf("impossible mix declaration for L %s without L %s belongs to their later N", need.Landed, need.Requires)
			}
		}
	}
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
			started := time.Now()
			defer func() {
				t.Logf("supersede: mix %s finished in %s (impossible=%t error=%v)", result.history, time.Since(started), result.impossible, result.err)
			}()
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
			databases[i].ran = map[string]bool{}
			for j, pair := range pairs {
				databases[i].ran[pair.old.Name] = !skipped[j]
			}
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
	reachable := databases[:0]
	var reachableResults []supersedeHistoryResult
	for i, result := range runResults {
		if result.impossible {
			continue
		}
		reachable = append(reachable, databases[i])
		reachableResults = append(reachableResults, result)
	}
	databases = reachable
	for _, database := range databases {
		ran := func(name string) bool { return database.ran[name] }
		for _, pair := range pairs {
			probe, err := supersedeCopy(t, ctx, copies, database.store, &supersedeHistoryResult{})
			if err != nil {
				return err
			}
			err = pair.proof.rows(ctx, probe.Pool.pool, ran)
			supersedeDiscard(t, probe)
			if err != nil {
				return fmt.Errorf("rows and writes after whole set for L %s N %s %s: %w", pair.old.Name, pair.next.Name, database.history, err)
			}
		}
	}
	return compareSupersedeSchemas(t, ctx, copies, databases, pairs, reachableResults)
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
		key := fmt.Sprint(skipped)
		if !seen[key] {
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
	beforeL, afterL := map[int]dbcompare.Catalog{}, map[int]dbcompare.Catalog{}
	result.beforeL, result.afterL = beforeL, afterL
	for _, m := range steps {
		li := slices.IndexFunc(pairs, func(pair supersedePairCase) bool { return pair.old.Version == m.Version })
		ni := slices.IndexFunc(pairs, func(pair supersedePairCase) bool { return pair.next.Version == m.Version })
		if li >= 0 {
			if beforeL[m.Version], err = dbcompare.ReadCatalog(ctx, store.Pool); err != nil {
				return history, err
			}
		}
		var preN *Store
		var preCatalog dbcompare.Catalog
		if ni >= 0 {
			if !skipped[ni] && pairs[ni].proof.oldRows != nil {
				if err := pairs[ni].proof.oldRows(ctx, store.Pool.pool); err != nil {
					return history, fmt.Errorf("old-form rows right before N %s for L %s: %w", m.Name, pairs[ni].old.Name, err)
				}
			}
			if !skipped[ni] {
				if preCatalog, err = dbcompare.ReadCatalog(ctx, store.Pool); err != nil {
					return history, err
				}
			}
			if m.DownName != "" || !skipped[ni] && (pairs[ni].proof.oldReader != nil || len(pairs[ni].entry.Changes) > 0) {
				preN, err = supersedeCopy(t, ctx, copies, store, result)
				if err != nil {
					return history, err
				}
			}
		}
		var requiredSkipped string
		if li >= 0 {
			for _, declaring := range pairs {
				for _, need := range declaring.entry.Needs {
					j := slices.IndexFunc(pairs, func(p supersedePairCase) bool { return p.old.Name == need.Requires })
					if need.Landed == m.Name && skipped[j] {
						requiredSkipped = need.Requires
						break
					}
				}
			}
		}
		apply := (*Store).applyMigration
		if li < 0 && ni < 0 && m.Supersedes == nil {
			apply = applyForTemplate
		}
		if err := apply(store, ctx, set, m); err != nil {
			if requiredSkipped != "" && supersedeImpossibleError(m.Name, err) {
				result.impossible = true
				t.Logf("supersede: impossible mix %s: L %s itself fails without L %s: %v", history, m.Name, requiredSkipped, err)
				return history, nil
			}
			err = fmt.Errorf("apply %s: %w", m.Name, err)
			result.fail(err)
			if preN != nil {
				supersedeDiscard(t, preN)
			}
			return history, err
		}
		if requiredSkipped != "" {
			return history, fmt.Errorf("impossible mix declaration is false: L %s ran with L %s skipped; N %s must support that history", m.Name, requiredSkipped, pairs[li].next.Name)
		}
		if li >= 0 {
			if afterL[m.Version], err = dbcompare.ReadCatalog(ctx, store.Pool); err != nil {
				return history, err
			}
			if proof := pairs[li].proof; proof.oldRows != nil {
				if err := proof.oldRows(ctx, store.Pool.pool); err != nil {
					return history, fmt.Errorf("old-form rows immediately after L %s for N %s: %w", m.Name, pairs[li].next.Name, err)
				}
			}
		}
		if ni < 0 {
			continue
		}
		pair := pairs[ni]
		if !skipped[ni] {
			post, err := dbcompare.ReadCatalog(ctx, store.Pool)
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
			if pair.proof.oldReader != nil || len(pair.entry.Changes) > 0 {
				if err := runSupersedeOldReaders(t, ctx, copies, preN, pair, "pre-N", result); err != nil {
					supersedeDiscard(t, preN)
					return history, err
				}
				if err := runSupersedeOldReaders(t, ctx, copies, store, pair, "post-N", result); err != nil {
					supersedeDiscard(t, preN)
					return history, err
				}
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
func runSupersedeOldReaders(t *testing.T, ctx context.Context, copies *supersedeCopies, original *Store, pair supersedePairCase, phase string, result *supersedeHistoryResult) error {
	t.Helper()
	if pair.proof.oldReader != nil {
		probe, err := supersedeCopy(t, ctx, copies, original, result)
		if err != nil {
			return err
		}
		err = pair.proof.oldReader(ctx, probe.Pool.pool)
		supersedeDiscard(t, probe)
		if err != nil {
			when := "before N"
			if phase == "post-N" {
				when = "after N"
			}
			return fmt.Errorf("%s (%s) older-release statements for L %s N %s: %w", phase, when, pair.old.Name, pair.next.Name, err)
		}
	}
	for _, change := range pair.entry.Changes {
		probe, err := supersedeCopy(t, ctx, copies, original, result)
		if err != nil {
			return err
		}
		err = pair.proof.changes[change.Name](ctx, probe.Pool.pool)
		supersedeDiscard(t, probe)
		if err != nil {
			when := "before N"
			if phase == "post-N" {
				when = "after N"
			}
			return fmt.Errorf("%s (%s) older-release statement for L %s N %s object %s: %w", phase, when, pair.old.Name, pair.next.Name, change.Name, err)
		}
	}
	return nil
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
	beforeRows, err := supersedeVersionRows(ctx, copy, pair.next.Version)
	if err != nil {
		return err
	}
	pooled, err := copy.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	err = applySupersedeRollback(ctx, pooled.Conn(), pair.next.Down)
	pooled.Release()
	if err != nil {
		return fmt.Errorf("rollback %s of %s after %s: %w", pair.next.DownName, pair.next.Name, pair.old.Name, err)
	}
	afterRows, err := supersedeVersionRows(ctx, copy, pair.next.Version)
	if err != nil {
		return err
	}
	for _, migration := range set {
		if migration.Version == pair.next.Version {
			continue
		}
		if beforeRows[migration.Version] != afterRows[migration.Version] {
			return fmt.Errorf("rollback %s of N %s changed version row of %s (L %s): before %s after %s", pair.next.DownName, pair.next.Name, migration.Name, pair.old.Name, beforeRows[migration.Version], afterRows[migration.Version])
		}
	}
	if len(beforeRows) != len(afterRows) {
		return fmt.Errorf("rollback %s of N %s changed the version rows besides N (L %s)", pair.next.DownName, pair.next.Name, pair.old.Name)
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

func supersedeVersionRows(ctx context.Context, store *Store, except int) (map[int]string, error) {
	rows, err := store.Pool.Query(ctx, "select version, to_jsonb(m)::text from schema_migrations m where version <> $1", except)
	if err != nil {
		return nil, err
	}
	versions := map[int]string{}
	var version int
	var row string
	_, err = pgx.ForEachRow(rows, []any{&version, &row}, func() error {
		versions[version] = row
		return nil
	})
	return versions, err
}

func supersedeImpossibleError(migration string, err error) bool {
	if supersedeHasJoinedError(err) {
		return false
	}
	var execution executeError
	if !errors.As(err, &execution) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var lockErr *pgmigrate.LockTimeoutError
	if errors.As(err, &lockErr) {
		return false
	}
	state := ReadSQLState(execution)
	pgErr := state.PgError()
	if pgErr == nil {
		return false
	}
	if state.OperatorIntervention() || state.ConnectionException() ||
		state.InsufficientResources() || state.SystemError() ||
		state.TransactionRollback() || state.Is(pgerrcode.LockNotAvailable) {
		return false
	}
	return supersedeIsStatementRefusal(migration, execution.err, pgErr)
}

func supersedeIsStatementRefusal(migration string, err error, pgErr *pgconn.PgError) bool {
	want := "migration " + migration + ": " + pgErr.Error()
	if errors.Unwrap(err) == pgErr && err.Error() == want {
		return true
	}
	inner := errors.Unwrap(err)
	return inner != nil && pgErr.Code == pgerrcode.UniqueViolation && errors.Unwrap(inner) == pgErr && inner.Error() == want
}

func supersedeHasJoinedError(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := joined.Unwrap()
		if len(parts) > 1 {
			return true
		}
		for _, part := range parts {
			if supersedeHasJoinedError(part) {
				return true
			}
		}
		return false
	}
	return supersedeHasJoinedError(errors.Unwrap(err))
}

func checkSupersedeImpossibleErrorCases(t *testing.T) {
	t.Helper()
	const name = "0003_old_idx.up.sql"
	statementErr := func(code string) error {
		pgErr := &pgconn.PgError{Code: code, Message: "refused"}
		return executeError{fmt.Errorf("migration %s: %w", name, pgErr)}
	}
	uniqueWrapped := executeError{fmt.Errorf("%w: The build left the index \"idx\" INVALID", fmt.Errorf("migration %s: %w", name, &pgconn.PgError{Code: pgerrcode.UniqueViolation, Message: "duplicate"}))}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"undefined column refusal", statementErr(pgerrcode.UndefinedColumn), true},
		{"undefined table refusal", statementErr(pgerrcode.UndefinedTable), true},
		{"unique concurrent index refusal", uniqueWrapped, true},
		{"lock timeout", executeError{&pgmigrate.LockTimeoutError{Migration: name, Err: &pgconn.PgError{Code: pgerrcode.LockNotAvailable}}}, false},
		{"lock not available sqlstate", statementErr(pgerrcode.LockNotAvailable), false},
		{"cancelled statement", statementErr(pgerrcode.QueryCanceled), false},
		{"context canceled", executeError{context.Canceled}, false},
		{"context deadline exceeded", executeError{context.DeadlineExceeded}, false},
		{"lost connection EOF", executeError{fmt.Errorf("migration %s: %w", name, io.EOF)}, false},
		{"connection exception sqlstate", statementErr(pgerrcode.ConnectionFailure), false},
		{"joined cleanup error", errors.Join(statementErr(pgerrcode.UndefinedColumn), errors.New("unlock advisory key")), false},
		{"setup wrapper error", executeError{fmt.Errorf("migration %s: read session settings: %w", name, &pgconn.PgError{Code: pgerrcode.UndefinedColumn, Message: "refused"})}, false},
		{"restore wrapper error", executeError{fmt.Errorf("migration %s: restore session settings: %w", name, &pgconn.PgError{Code: pgerrcode.UndefinedColumn, Message: "refused"})}, false},
		{"non-execution error", fmt.Errorf("migration %s: %w", name, &pgconn.PgError{Code: pgerrcode.UndefinedColumn, Message: "refused"}), false},
	}
	for _, tc := range cases {
		if got := supersedeImpossibleError(name, tc.err); got != tc.want {
			t.Errorf("%s: supersedeImpossibleError(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}
