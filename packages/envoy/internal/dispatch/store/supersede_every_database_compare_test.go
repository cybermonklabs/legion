package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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
	store       *Store
	history     string
	events      []supersedeValueEvent
	writes      map[string][]supersedeWriteOutcome
	writeTables []*seedTable
}

type supersedeCopies struct {
	admin url.URL
	pool  *pgxpool.Pool
	mu    sync.Mutex
	names map[string]*testing.T
}

func newSupersedeCopies(t *testing.T) *supersedeCopies {
	t.Helper()
	doneLabel := supersedeStage(t, "label_total", "")
	doneSetup := supersedeStage(t, "setup", "")
	defer doneSetup(errSupersedeTraceInterrupted)
	admin := adminDatabaseURL(t)
	stopObserver := supersedeTraceObserve(admin)
	t.Cleanup(func() {
		defer doneLabel(errSupersedeTraceInterrupted)
		stopObserver()
		doneLabel()
	})
	config, err := pgxpool.ParseConfig(admin.String())
	if err != nil {
		t.Fatal("the supersede database admin connection settings are invalid")
	}
	config.MaxConns = 4
	config.ConnConfig.Tracer = supersedeAdminTracer{}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the supersede database admin pool: %v", err)
	}
	copies := &supersedeCopies{admin: admin, pool: pool, names: map[string]*testing.T{}}
	t.Cleanup(func() {
		doneCleanup := supersedeStage(t, "parent_cleanup", "")
		defer doneCleanup(errSupersedeTraceInterrupted)
		copies.drop(t, nil)
		doneClose := supersedeStage(t, "parent_pool_close", "")
		defer doneClose(errSupersedeTraceInterrupted)
		testwait.Returns(t, "every connection of the supersede admin pool to come back, so the pool closes", pool.Close)
		doneClose()
		doneCleanup()
	})
	doneSetup()
	return copies
}

func compareSupersededDatabases(t *testing.T, ctx context.Context, files fs.FS, entries map[string]supersedecases.Entry, copies *supersedeCopies) (result error) {
	t.Helper()
	doneCase := supersedeStage(t, "case_total", "")
	t.Cleanup(func() { doneCase() })
	doneCompare := supersedeStage(t, "compare_total", "")
	defer supersedeTraceReturned(doneCompare, &result)
	doneSetup := supersedeStage(t, "compare_setup", "")
	defer supersedeTraceReturned(doneSetup, &result)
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
		doneSetup()
		doneCompare()
		return nil
	}
	donePrefix := supersedeStage(t, "exact_prefix_selection", "")
	defer supersedeTraceReturned(donePrefix, &result)
	slices.SortFunc(pairs, func(a, b supersedePairCase) int { return a.old.Version - b.old.Version })
	lowest := pairs[0].old.Version
	prefixVersions := map[int]bool{}
	for _, m := range set {
		prefixVersions[m.Version] = m.Version < lowest || covered[m.Version] || m.Baseline != nil
	}
	prefix := migrationSubset(t, files, func(v int) bool { return prefixVersions[v] })
	donePrefix()
	doneSetup()
	doneSeed := supersedeStage(t, "seed_wait", "")
	defer supersedeTraceReturned(doneSeed, &result)
	seeded := supersedeSeededDatabase(t, ctx, prefix)
	doneSeed()
	mixes := supersedeMixes(pairs)
	mixes = append(mixes, slices.Clone(mixes[0]))

	databases := make([]supersedeDatabase, len(mixes))
	runErrors := make([]error, len(mixes))
	sem := make(chan struct{}, 4)
	doneHistories := supersedeStage(t, "histories_wall", fmt.Sprintf("n=%d", len(mixes)))
	defer supersedeTraceReturned(doneHistories, &result)
	var wg sync.WaitGroup
	for i, skipped := range mixes {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			doneCreate := supersedeStage(t, "history_create", fmt.Sprintf("%s repeated=%t", supersedeHistoryName(pairs, skipped), i == len(mixes)-1))
			defer doneCreate(errSupersedeTraceInterrupted)
			store, err := openSupersedeStore(t, ctx, copies, seeded)
			doneCreate(err)
			if err != nil {
				runErrors[i] = fmt.Errorf("supersede %s: %w", supersedeHistoryName(pairs, skipped), err)
				return
			}
			databases[i].store = store
			history, err := runSupersedeHistory(t, ctx, copies, &databases[i], set, pairs, skipped, i == len(mixes)-1)
			if err != nil {
				runErrors[i] = fmt.Errorf("supersede %s: %w", history, err)
				return
			}
			if i == len(mixes)-1 {
				history += " repeated"
			}
			databases[i].history = history
		})
	}
	wg.Wait()
	if t.Failed() {
		return fmt.Errorf("a supersede history failed before publishing its comparison database")
	}
	for _, err := range runErrors {
		if err != nil {
			return err
		}
	}
	doneHistories()

	allowed := make([]supersedecases.Entry, len(pairs))
	for i, pair := range pairs {
		allowed[i] = pair.entry
	}
	doneSchema := supersedeStage(t, "schema_facts", "")
	defer supersedeTraceReturned(doneSchema, &result)
	schema, err := readSupersedeSchemaFacts(ctx, databases[0].store.Pool)
	if err != nil {
		return err
	}
	doneSchema()
	doneVarying := supersedeStage(t, "varying_cols", "")
	defer supersedeTraceReturned(doneVarying, &result)
	varying, err := supersedeVaryingColumns(ctx, schema, databases[0].store.Pool, databases[len(databases)-1].store.Pool)
	if err != nil {
		return err
	}
	sequences := runVaryingColumns{}
	if err := addSequenceVarying(ctx, databases[0].store.Pool, sequences, allowed); err != nil {
		return err
	}
	doneVarying()
	doneWrites := supersedeStage(t, "end_writes", "")
	defer supersedeTraceReturned(doneWrites, &result)
	if err := supersedeEndWrites(t, ctx, databases, varying); err != nil {
		return err
	}
	doneWrites()
	doneNorm := supersedeStage(t, "normalize", "")
	defer supersedeTraceReturned(doneNorm, &result)
	for _, database := range databases {
		pooled, err := database.store.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		conn := pooled.Conn()
		err = dbcompare.CheckSupersededSequences(ctx, conn, allowed)
		if err == nil {
			objectsOnly := make([]supersedecases.Entry, len(allowed))
			for i, entry := range allowed {
				objectsOnly[i].Objects = entry.Objects
			}
			err = dbcompare.NormalizeSuperseded(ctx, conn, objectsOnly)
		}
		pooled.Release()
		if err != nil {
			return fmt.Errorf("%s normalization: %w", database.history, err)
		}
	}
	doneNorm()
	doneSnaps := supersedeStage(t, "final_snapshots", fmt.Sprintf("n=%d", len(databases)))
	defer supersedeTraceReturned(doneSnaps, &result)
	if schema, err = readSupersedeSchemaFacts(ctx, databases[0].store.Pool); err != nil {
		return err
	}
	snapshots := make([]supersedeFinalSnapshot, len(databases))
	snapshotErrors := make([]error, len(databases))
	var reading sync.WaitGroup
	for i, database := range databases {
		reading.Add(1)
		go func(i int, database supersedeDatabase) {
			defer reading.Done()
			snapshots[i], snapshotErrors[i] = readSupersedeFinalSnapshot(ctx, schema, database, sequences, allowed)
		}(i, database)
	}
	reading.Wait()
	for _, err := range snapshotErrors {
		if err != nil {
			return err
		}
	}
	for i, database := range databases {
		requireEveryTable(t, ctx, database.store.Pool, snapshots[i].tables)
	}
	doneSnaps()
	doneValues := supersedeStage(t, "compare_values", "")
	defer supersedeTraceReturned(doneValues, &result)
	if err := supersedeCompareValues(ctx, set, databases, snapshots, sequences); err != nil {
		return err
	}
	doneValues()
	doneDifference := supersedeStage(t, "database_differences", "")
	defer supersedeTraceReturned(doneDifference, &result)
	for i, database := range databases[1:] {
		if err := supersedeDatabaseDifference(databases[0], snapshots[0], database, snapshots[i+1]); err != nil {
			return err
		}
	}
	doneDifference()
	doneCompare()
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
	doneSeed := supersedeStage(t, "seed_ready", "")
	defer doneSeed(errSupersedeTraceInterrupted)
	admin := adminDatabaseURL(t)
	key := testDatabaseURL(t) + "\x00" + migrationSetDigest(t, prefix)
	candidate := &supersedeSeedTemplate{built: make(chan struct{})}
	found, loaded := supersedeSeedTemplates.LoadOrStore(key, candidate)
	template := found.(*supersedeSeedTemplate)
	supersedeTraceWrite(map[string]any{"k": "seed_selection", "case": supersedeTraceCase(t), "owner": t.Name(), "cached": loaded})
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
	supersedeTraceWrite(map[string]any{"k": "seed_ready", "case": supersedeTraceCase(t), "owner": t.Name(), "database": template.name})
	doneSeed()
	return template.name
}

func buildSupersedeSeed(t *testing.T, ctx context.Context, admin url.URL, prefix fs.FS) (_ string, result error) {
	t.Helper()
	name := "dispatch_template_" + randomDatabaseSuffix(t)
	doneSeedBuild := supersedeDatabaseStage(t, "seed_build", name)
	defer supersedeTraceReturned(doneSeedBuild, &result)
	doneConnect := supersedeDatabaseStage(t, "seed_connect", name)
	defer supersedeTraceReturned(doneConnect, &result)
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		return "", fmt.Errorf("connect to make the supersede seed: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	doneConnect()
	doneSeedCreate := supersedeDatabaseStage(t, "seed_create_db", name)
	defer supersedeTraceReturned(doneSeedCreate, &result)
	if _, err := conn.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		return "", fmt.Errorf("create the supersede seed: %w", err)
	}
	doneSeedCreate()
	migratedTemplates.mu.Lock()
	migratedTemplates.made = append(migratedTemplates.made, name)
	migratedTemplates.mu.Unlock()
	doneJit := supersedeDatabaseStage(t, "seed_without_jit", name)
	defer supersedeTraceReturned(doneJit, &result)
	if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" set jit = off"); err != nil {
		return "", fmt.Errorf("disable JIT on the supersede seed: %w", err)
	}
	doneJit()
	doneOpen := supersedeDatabaseStage(t, "seed_open_store", name)
	defer supersedeTraceReturned(doneOpen, &result)
	store, err := Open(ctx, databaseOn(admin, name))
	if err != nil {
		return "", fmt.Errorf("open the supersede seed: %w", err)
	}
	defer func() { store.Pool.Close() }()
	withTestDeadline(t, store)
	doneOpen()
	doneSeedMigrate := supersedeDatabaseStage(t, "seed_migrate", name)
	defer supersedeTraceReturned(doneSeedMigrate, &result)
	if err := store.migrate(ctx, prefix); err != nil {
		return "", fmt.Errorf("migrate the supersede seed through its exact prefix: %w", err)
	}
	doneSeedMigrate()
	doneAcquire := supersedeDatabaseStage(t, "seed_acquire", name)
	defer supersedeTraceReturned(doneAcquire, &result)
	seedConn, err := store.Pool.Acquire(ctx)
	if err != nil {
		return "", fmt.Errorf("acquire the supersede seed connection: %w", err)
	}
	doneAcquire()
	doneSeedRows := supersedeDatabaseStage(t, "seed_rows", name)
	defer supersedeTraceReturned(doneSeedRows, &result)
	seeded := seedEveryTable(t.Logf)(ctx, seedConn.Conn())
	seedConn.Release()
	if seeded != nil {
		return "", fmt.Errorf("seed every table of the supersede prefix: %w", seeded)
	}
	doneSeedRows()
	doneClose := supersedeDatabaseStage(t, "seed_pool_close", name)
	defer supersedeTraceReturned(doneClose, &result)
	store.Pool.Close()
	doneClose()
	doneReady := supersedeDatabaseStage(t, "seed_allow_connections_false", name)
	defer supersedeTraceReturned(doneReady, &result)
	if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" with allow_connections false"); err != nil {
		return "", fmt.Errorf("close the supersede seed to new connections: %w", err)
	}
	doneReady()
	doneSeedBuild()
	return name, nil
}

func addSequenceVarying(ctx context.Context, q pgmigrate.Querier, varying runVaryingColumns, allowed []supersedecases.Entry) error {
	for _, entry := range allowed {
		for _, sequence := range entry.Sequences {
			var table string
			if err := q.QueryRow(ctx, "select $1::text::regclass::text", sequence.Table).Scan(&table); err != nil {
				return fmt.Errorf("resolve listed sequence table %s: %w", sequence.Table, err)
			}
			if varying[table] == nil {
				varying[table] = map[string]bool{}
			}
			varying[table][sequence.Column] = true
		}
	}
	return nil
}

func validateSupersedeEntry(name string, entry supersedecases.Entry) error {
	if strings.TrimSpace(entry.NoRowsReason) == "" && (strings.TrimSpace(entry.OldRows) == "" || strings.TrimSpace(entry.NewRows) == "") {
		return fmt.Errorf("%s entry needs rows in L's and N's forms, or a reason there are no rows", name)
	}
	for _, object := range entry.Objects {
		if object.Name == "" || strings.TrimSpace(object.RemoveSQL) == "" || strings.TrimSpace(object.Reason) == "" {
			return fmt.Errorf("%s: listed object %q needs a name, removal statement and reason", name, object.Name)
		}
		if object.PurposefulDrop && strings.TrimSpace(object.LockReason) == "" {
			return fmt.Errorf("%s: purposeful drop %s needs a lock reason", name, object.Name)
		}
	}
	for _, exception := range entry.Exceptions {
		if exception.Object == "" || strings.TrimSpace(exception.Review) == "" || len(exception.Releases) == 0 || len(exception.Statements) == 0 {
			return fmt.Errorf("%s retention exception %q needs releases, a review reference and assertions", name, exception.Object)
		}
		for _, release := range exception.Releases {
			if strings.TrimSpace(release) == "" {
				return fmt.Errorf("%s retention exception %s names an empty release", name, exception.Object)
			}
		}
		for _, statement := range exception.Statements {
			expectations := 0
			for _, want := range []string{statement.WantRows, statement.WantTag, statement.WantSQLState} {
				if want != "" {
					expectations++
				}
			}
			if statement.Name == "" || statement.SQL == "" || statement.SourceFile == "" || statement.SourceSymbol == "" || expectations != 1 {
				return fmt.Errorf("%s retention exception %s assertion %q needs source file/symbol, SQL and exactly one expected result", name, exception.Object, statement.Name)
			}
			if statement.WantRows != "" {
				var rows [][]any
				if err := json.Unmarshal([]byte(statement.WantRows), &rows); err != nil || rows == nil {
					return fmt.Errorf("%s assertion %s WantRows must be a JSON array of row arrays", name, statement.Name)
				}
			}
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

func runSupersedeHistory(t *testing.T, ctx context.Context, copies *supersedeCopies, database *supersedeDatabase, set []pgmigrate.Migration, pairs []supersedePairCase, skipped []bool, repeated bool) (_ string, result error) {
	t.Helper()
	store := database.store
	history := supersedeHistoryName(pairs, skipped)
	doneHistory := supersedeStage(t, "history", fmt.Sprintf("%s repeated=%t", history, repeated))
	defer supersedeTraceReturned(doneHistory, &result)
	totals := newSupersedeTotals(t, fmt.Sprintf("%s repeated=%t", history, repeated))
	defer func() {
		supersedeTraceWrite(map[string]any{"k": "history_totals", "case": supersedeTraceCase(t), "owner": t.Name(), "history": history, "repeated": repeated, "us": totals.us, "calls": totals.calls})
	}()
	donePrepare := totals.add("history_prepare", "")
	recorded, err := store.prepareVersionTable(ctx, set)
	donePrepare(err)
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
	doneReplay := supersedeStage(t, "history_replay", fmt.Sprintf("%s repeated=%t", history, repeated))
	defer supersedeTraceReturned(doneReplay, &result)
	for _, m := range steps {
		li := slices.IndexFunc(pairs, func(pair supersedePairCase) bool { return pair.old.Version == m.Version })
		ni := slices.IndexFunc(pairs, func(pair supersedePairCase) bool { return pair.next.Version == m.Version })
		if li >= 0 && !repeated {
			doneCatalog := totals.add("pre_L_catalog", m.Name)
			if beforeL[m.Version], err = readSupersedeCatalog(ctx, store.Pool); err != nil {
				doneCatalog(err)
				return history, err
			}
			doneCatalog()
		}
		var preN *Store
		var preCatalog supersedeCatalog
		if ni >= 0 {
			pair := pairs[ni]
			if !skipped[ni] && !repeated {
				doneCatalog := totals.add("pre_N_catalog", m.Name)
				if preCatalog, err = readSupersedeCatalog(ctx, store.Pool); err != nil {
					doneCatalog(err)
					return history, err
				}
				doneCatalog()
			}
			if !skipped[ni] && pair.entry.OldRows != "" {
				doneRows := totals.add("old_rows", m.Name)
				if err := supersedeEntryWrite(ctx, database, pair.next.Name, pair.entry.OldRows); err != nil {
					doneRows(err)
					return history, fmt.Errorf("%s old-form rows before %s: %w", pair.old.Name, m.Name, err)
				}
				doneRows()
			}
			if !repeated && (m.DownName != "" || !skipped[ni] && len(pair.entry.Exceptions) != 0) {
				preN, err = supersedeCopy(t, ctx, copies, store)
				if err != nil {
					return history, err
				}
			}
		}
		apply := (*Store).applyMigration
		if li < 0 && ni < 0 && m.Supersedes == nil {
			apply = applyForTemplate
		}
		doneApply := totals.add("apply", m.Name)
		if err := apply(store, ctx, set, m); err != nil {
			doneApply(err)
			if preN != nil {
				supersedeDiscard(t, preN)
			}
			return history, fmt.Errorf("apply %s: %w", m.Name, err)
		}
		doneApply()
		label := m.Name
		for _, pair := range pairs {
			if m.Version == pair.old.Version {
				label = pair.next.Name
			}
		}
		doneEvent := totals.add("event", m.Name)
		event, err := supersedeMigrationEvent(ctx, store.Pool, m.Version, label)
		doneEvent(err)
		if err != nil {
			return history, err
		}
		database.events = append(database.events, event)
		if li >= 0 && !repeated {
			doneCatalog := totals.add("post_L_catalog", m.Name)
			if afterL[m.Version], err = readSupersedeCatalog(ctx, store.Pool); err != nil {
				doneCatalog(err)
				return history, err
			}
			doneCatalog()
		}
		if ni < 0 {
			continue
		}
		pair := pairs[ni]
		if !skipped[ni] && !repeated {
			doneCatalog := totals.add("post_N_catalog", m.Name)
			post, err := readSupersedeCatalog(ctx, store.Pool)
			doneCatalog(err)
			if err != nil {
				if preN != nil {
					supersedeDiscard(t, preN)
				}
				return history, err
			}
			changes := supersedeRetentionChanges(beforeL[pair.old.Version], afterL[pair.old.Version], preCatalog, post)
			if err := checkSupersedeRetention(pair, changes); err != nil {
				if preN != nil {
					supersedeDiscard(t, preN)
				}
				return history, err
			}
			if len(pair.entry.Exceptions) != 0 {
				doneState := totals.add("post_N_state", m.Name)
				postState, err := readSupersedeState(ctx, store)
				doneState(err)
				if err != nil {
					supersedeDiscard(t, preN)
					return history, err
				}
				postN, err := supersedeCopy(t, ctx, copies, store)
				if err != nil {
					supersedeDiscard(t, preN)
					return history, err
				}
				probeBefore := preN
				if m.DownName != "" {
					probeBefore, err = supersedeCopy(t, ctx, copies, preN)
					if err != nil {
						supersedeDiscard(t, preN)
						supersedeDiscard(t, postN)
						return history, err
					}
				}
				doneProbe := totals.add("compatibility_probes", m.Name)
				probeErr := supersedeProbe(ctx, probeBefore, pair, "pre-N")
				if probeErr == nil {
					probeErr = supersedeProbe(ctx, postN, pair, "post-N")
				}
				doneProbe(probeErr)
				supersedeDiscard(t, probeBefore)
				supersedeDiscard(t, postN)
				if probeErr != nil {
					supersedeDiscard(t, preN)
					return history, probeErr
				}
				doneRequire := totals.add("post_probe_state", m.Name)
				if err := requireSupersedeState(ctx, store, postState, pair, "original after compatibility probes"); err != nil {
					doneRequire(err)
					supersedeDiscard(t, preN)
					return history, err
				}
				doneRequire()
			}
		}
		if !repeated && m.DownName != "" {
			doneRollback := totals.add("history_rollback", m.Name)
			if err := supersedeRollback(t, ctx, preN, set, pair); err != nil {
				doneRollback(err)
				supersedeDiscard(t, preN)
				return history, err
			}
			doneRollback()
			t.Logf("supersede: %s %s restores pre-N schema and N reapplies on disposable copy; %s", pair.old.Name, m.DownName, history)
		}
		if preN != nil {
			supersedeDiscard(t, preN)
		}
		if skipped[ni] && pair.entry.NewRows != "" {
			doneRows := totals.add("new_rows", m.Name)
			if err := supersedeEntryWrite(ctx, database, pair.next.Name, pair.entry.NewRows); err != nil {
				doneRows(err)
				return history, fmt.Errorf("%s new-form rows after %s: %w", pair.old.Name, m.Name, err)
			}
			doneRows()
		}
	}
	doneReplay()
	doneRecorded := totals.add("history_recorded_rows", "")
	rows, err := pgmigrate.ReadRecorded(ctx, store.Pool, versionTable)
	doneRecorded(err)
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
	doneHistory()
	return history, nil
}

func (copies *supersedeCopies) drop(t *testing.T, owner *testing.T) {
	cleanup := "case_local"
	if owner == nil {
		cleanup = "parent_fallback"
	}
	doneDrops := supersedeStage(t, cleanup+"_drop", "")
	defer doneDrops(errSupersedeTraceInterrupted)
	owners := map[string]string{}
	copies.mu.Lock()
	var names []string
	for name, madeBy := range copies.names {
		if owner == nil || madeBy == owner {
			names = append(names, name)
			owners[name] = madeBy.Name()
		}
	}
	copies.mu.Unlock()
	giveUp, giveUpBounded := testwait.GiveUpAt(t)
	supersedeTraceWrite(map[string]any{"k": "drop_queue", "case": supersedeTraceCase(t), "owner": t.Name(), "cleanup": cleanup, "queued": len(names), "give_up_at": giveUp, "give_up_bounded": giveUpBounded})
	if len(names) == 0 {
		doneDrops()
		return
	}
	ctx, cancel := testdb.DropContext(t)
	defer cancel()
	deadline, bounded := ctx.Deadline()
	supersedeTraceWrite(map[string]any{"k": "drop_context", "case": supersedeTraceCase(t), "owner": t.Name(), "cleanup": cleanup, "queued": len(names), "give_up_at": giveUp, "give_up_bounded": giveUpBounded, "drop_deadline": deadline, "drop_bounded": bounded})
	dropErrors := make([]error, len(names))
	workers := min(4, len(names))
	var dropping sync.WaitGroup
	for i := range workers {
		dropping.Go(func() {
			for j := i; j < len(names); j += workers {
				name := names[j]
				ctx := context.WithValue(ctx, supersedeTraceIdentityKey{}, supersedeTraceIdentity{worker: i, database: name, owner: owners[name], cleanup: cleanup})
				doneAttempt := supersedeTraceSpan("begin", "stage", map[string]any{"case": supersedeTraceCase(t), "stage": "drop_attempt", "worker": i, "database": name, "owner": owners[name], "cleanup_owner": t.Name(), "cleanup": cleanup, "drop_deadline": deadline, "drop_bounded": bounded}, t)
				doneAcquire := supersedeTraceSpan("begin", "stage", map[string]any{"case": supersedeTraceCase(t), "stage": "drop_acquire", "worker": i, "database": name, "owner": owners[name], "cleanup_owner": t.Name(), "cleanup": cleanup, "drop_deadline": deadline, "drop_bounded": bounded}, t)
				pooled, err := copies.pool.Acquire(ctx)
				doneAcquire(err)
				if err != nil {
					dropErrors[j] = err
					doneAttempt(err)
					t.Errorf("acquire an admin connection to drop the supersede databases: %v", err)
					return
				}
				doneDrop := supersedeTraceSpan("begin", "stage", map[string]any{"case": supersedeTraceCase(t), "stage": "drop_database", "worker": i, "database": name, "owner": owners[name], "cleanup_owner": t.Name(), "cleanup": cleanup, "drop_deadline": deadline, "drop_bounded": bounded}, t)
				err = testdb.Drop(ctx, pooled.Conn(), name)
				doneDrop(err)
				pooled.Release()
				dropErrors[j] = err
				doneAttempt(err)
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
	for _, err := range dropErrors {
		if err != nil {
			doneDrops(err)
		}
	}
	doneDrops()
}

func openSupersedeStore(t *testing.T, ctx context.Context, copies *supersedeCopies, template string) (_ *Store, result error) {
	t.Helper()
	name, err := testdb.NewDatabaseName("dispatch_test")
	if err != nil {
		return nil, err
	}
	statement := "create database " + pgx.Identifier{name}.Sanitize() +
		" template " + pgx.Identifier{template}.Sanitize() + " strategy file_copy"
	doneCopy := supersedeTraceSpan("begin", "stage", map[string]any{"case": supersedeTraceCase(t), "stage": "copy_db", "database": name, "template": template}, t)
	defer supersedeTraceReturned(doneCopy, &result)
	if _, err := copies.pool.Exec(ctx, statement); err != nil {
		return nil, fmt.Errorf("copy the supersede database %s to %s: %w", template, name, err)
	}
	doneCopy()
	copies.mu.Lock()
	copies.names[name] = t
	copies.mu.Unlock()
	supersedeTraceWrite(map[string]any{"k": "drop_registered", "case": supersedeTraceCase(t), "owner": t.Name(), "database": name, "template": template})
	doneJit := supersedeDatabaseStage(t, "without_jit", name)
	defer supersedeTraceReturned(doneJit, &result)
	if _, err := copies.pool.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return nil, fmt.Errorf("disable JIT on the supersede database %s: %w", name, err)
	}
	doneJit()
	doneOpen := supersedeDatabaseStage(t, "open_store", name)
	defer supersedeTraceReturned(doneOpen, &result)
	store, err := Open(ctx, testdb.DatabaseURL(copies.admin, name))
	if err != nil {
		return nil, fmt.Errorf("open the copy of %s: %w", template, err)
	}
	doneOpen()
	t.Cleanup(func() {
		if store.Pool != nil {
			doneClose := supersedeDatabaseStage(t, "cleanup_pool_close", name)
			defer doneClose(errSupersedeTraceInterrupted)
			testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
			doneClose()
		}
	})
	return withTestDeadline(t, store), nil
}

func supersedeCopy(t *testing.T, ctx context.Context, copies *supersedeCopies, store *Store) (*Store, error) {
	t.Helper()
	dsn := store.Pool.Config().ConnString()
	dbName := store.Pool.Config().ConnConfig.Database
	doneClose := supersedeDatabaseStage(t, "source_pool_close", dbName)
	defer doneClose(errSupersedeTraceInterrupted)
	store.Pool.Close()
	doneClose()
	store.Pool = nil
	clone, err := openSupersedeStore(t, ctx, copies, dbName)
	if err != nil {
		return nil, err
	}
	doneReopen := supersedeDatabaseStage(t, "source_reopen", dbName)
	reopened, err := Open(ctx, dsn)
	doneReopen(err)
	if err != nil {
		supersedeDiscard(t, clone)
		return nil, fmt.Errorf("reopen %s after cloning: %w", dbName, err)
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
	doneClose := supersedeDatabaseStage(t, "discard_pool_close", name)
	defer doneClose(errSupersedeTraceInterrupted)
	testwait.Returns(t, "every connection of the disposable supersede database "+name+" to come back, so the pool closes", store.Pool.Close)
	doneClose()
	store.Pool = nil
}

func supersedeRollback(t *testing.T, ctx context.Context, copy *Store, set []pgmigrate.Migration, pair supersedePairCase) (result error) {
	t.Helper()
	doneRollback := supersedeStage(t, "rollback", pair.next.Name)
	defer supersedeTraceReturned(doneRollback, &result)
	database := copy.Pool.Config().ConnConfig.Database
	doneBefore := supersedeDatabaseStage(t, "rollback_before_schema_dump", database)
	defer supersedeTraceReturned(doneBefore, &result)
	before, err := dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
	if err != nil {
		return err
	}
	doneBefore()
	doneApply := supersedeDatabaseStage(t, "rollback_apply", database)
	defer supersedeTraceReturned(doneApply, &result)
	if err := copy.applyMigration(ctx, set, pair.next); err != nil {
		return fmt.Errorf("rollback trial apply %s: %w", pair.next.Name, err)
	}
	doneApply()
	doneAcquire := supersedeDatabaseStage(t, "rollback_acquire", database)
	defer supersedeTraceReturned(doneAcquire, &result)
	pooled, err := copy.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	doneAcquire()
	doneDown := supersedeDatabaseStage(t, "rollback_down", database)
	defer supersedeTraceReturned(doneDown, &result)
	err = applyStatements(ctx, pooled.Conn(), pgmigrate.Statements(pair.next.Down))
	pooled.Release()
	if err != nil {
		return fmt.Errorf("rollback %s of %s after %s: %w", pair.next.DownName, pair.next.Name, pair.old.Name, err)
	}
	doneDown()
	doneAfter := supersedeDatabaseStage(t, "rollback_after_schema_dump", database)
	defer supersedeTraceReturned(doneAfter, &result)
	after, err := dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
	if err != nil {
		return err
	}
	doneAfter()
	doneDifference := supersedeDatabaseStage(t, "rollback_schema_difference", database)
	defer supersedeTraceReturned(doneDifference, &result)
	if diff := dbcompare.SchemaDiff(before, after); diff != "" {
		return fmt.Errorf("rollback %s does not restore schema before %s: %s", pair.next.DownName, pair.next.Name, diff)
	}
	doneDifference()
	doneForget := supersedeDatabaseStage(t, "rollback_forget_version", database)
	defer supersedeTraceReturned(doneForget, &result)
	if _, err := copy.Pool.Exec(ctx, "delete from schema_migrations where version = $1", pair.next.Version); err != nil {
		return err
	}
	doneForget()
	doneReapply := supersedeDatabaseStage(t, "rollback_reapply", database)
	defer supersedeTraceReturned(doneReapply, &result)
	if err := copy.applyMigration(ctx, set, pair.next); err != nil {
		return fmt.Errorf("rollback reapply %s: %w", pair.next.Name, err)
	}
	doneReapply()
	doneRollback()
	return nil
}

func supersedeProbe(ctx context.Context, copy *Store, pair supersedePairCase, phase string) error {
	for _, exception := range pair.entry.Exceptions {
		for _, statement := range exception.Statements {
			failure := func(err error) error {
				return fmt.Errorf("%s compatibility assertion %s for L %s N %s object %s: %w", phase, statement.Name, pair.old.Name, pair.next.Name, exception.Object, err)
			}
			if statement.WantRows != "" {
				rows, err := copy.Pool.Query(ctx, statement.SQL)
				if err != nil {
					return failure(err)
				}
				got := make([][]any, 0)
				for rows.Next() {
					values, err := rows.Values()
					if err != nil {
						rows.Close()
						return failure(err)
					}
					for i, v := range values {
						values[i] = normalizeProbeValue(v)
					}
					got = append(got, values)
				}
				err = rows.Err()
				rows.Close()
				if err != nil {
					return failure(err)
				}
				actual, err := json.Marshal(got)
				if err != nil {
					return failure(err)
				}
				var want, normalized any
				if err := json.Unmarshal([]byte(statement.WantRows), &want); err != nil {
					return failure(err)
				}
				if err := json.Unmarshal(actual, &normalized); err != nil {
					return failure(err)
				}
				if !reflect.DeepEqual(want, normalized) {
					return failure(fmt.Errorf("rows %s, want %s", actual, statement.WantRows))
				}
			} else {
				tag, err := copy.Pool.Exec(ctx, statement.SQL)
				if statement.WantSQLState != "" {
					var state string
					if pg := ReadSQLState(err).PgError(); pg != nil {
						state = pg.Code
					}
					if state != statement.WantSQLState {
						return failure(fmt.Errorf("SQLSTATE %q (%v), want %s", state, err, statement.WantSQLState))
					}
				} else if err != nil {
					return failure(err)
				} else if tag.String() != statement.WantTag {
					return failure(fmt.Errorf("command tag %q, want %q", tag, statement.WantTag))
				}
			}
		}
	}
	return nil
}

func normalizeProbeValue(v any) any {
	switch value := v.(type) {
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16])
	case pgtype.Numeric:
		if !value.Valid {
			return nil
		}
		if f, err := value.Float64Value(); err == nil && f.Valid {
			return f.Float64
		}
		return value
	case time.Time:
		return value.UTC().Format(time.RFC3339Nano)
	default:
		return v
	}
}

type supersedeState struct {
	rows      map[string]rowDigest
	sequences map[string]string
}

func readSupersedeState(ctx context.Context, store *Store) (supersedeState, error) {
	schema, err := readSupersedeSchemaFacts(ctx, store.Pool)
	if err != nil {
		return supersedeState{}, err
	}
	rows, err := supersedeRowDigests(ctx, store.Pool, schema, nil, nil)
	if err != nil {
		return supersedeState{}, err
	}
	sequences, err := supersedeSequenceStates(ctx, store.Pool)
	return supersedeState{rows, sequences}, err
}

func requireSupersedeState(ctx context.Context, store *Store, before supersedeState, pair supersedePairCase, phase string) error {
	after, err := readSupersedeState(ctx, store)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(before, after) {
		return fmt.Errorf("%s: original-state check for L %s N %s: rows or sequence state changed", phase, pair.old.Name, pair.next.Name)
	}
	return nil
}

func supersedeSequenceStates(ctx context.Context, q pgmigrate.Querier) (map[string]string, error) {
	listed, err := q.Query(ctx, `select c.oid::regclass::text, format('%I.%I', n.nspname, c.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'S' and n.nspname <> 'information_schema' and n.nspname !~ '^pg_' order by 1`)
	if err != nil {
		return nil, err
	}
	type sequence struct{ name, sql string }
	sequences, err := pgx.CollectRows(listed, func(row pgx.CollectableRow) (sequence, error) {
		var s sequence
		err := row.Scan(&s.name, &s.sql)
		return s, err
	})
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	if len(sequences) == 0 {
		return states, nil
	}
	reads := make([]string, len(sequences))
	names := make([]any, len(sequences))
	for i, s := range sequences {
		reads[i] = fmt.Sprintf("select $%d::text as name, last_value, is_called from %s", i+1, s.sql)
		names[i] = s.name
	}
	read, err := q.Query(ctx, strings.Join(reads, " union all "), names...)
	if err != nil {
		return nil, err
	}
	var name string
	var last int64
	var called bool
	if _, err := pgx.ForEachRow(read, []any{&name, &last, &called}, func() error {
		states[name] = fmt.Sprintf("%d %t", last, called)
		return nil
	}); err != nil {
		return nil, err
	}
	return states, nil
}

type supersedeFinalSnapshot struct {
	schema    string
	rows      map[string]rowDigest
	tables    []string
	sequences map[string]string
	compared  map[string]string
	columns   map[string][]string
}

func readSupersedeFinalSnapshot(ctx context.Context, schema supersedeSchemaFacts, database supersedeDatabase, sequenceColumns runVaryingColumns, allowed []supersedecases.Entry) (_ supersedeFinalSnapshot, result error) {
	doneSnapshot := supersedeValueStage("snapshot", []supersedeDatabase{database})
	defer supersedeTraceReturned(doneSnapshot, &result)
	doneDump := supersedeValueStage("snapshot_schema_dump", []supersedeDatabase{database})
	dump, err := dbcompare.SchemaDump(ctx, database.store.Pool.Config().ConnString())
	doneDump(err)
	if err != nil {
		return supersedeFinalSnapshot{}, err
	}
	schema, err = readSupersedeSchemaFacts(ctx, database.store.Pool)
	if err != nil {
		return supersedeFinalSnapshot{}, err
	}
	doneRows := supersedeValueStage("snapshot_row_digests", []supersedeDatabase{database})
	rows, err := supersedeRowDigests(ctx, database.store.Pool, schema, sequenceColumns, allowed)
	doneRows(err)
	if err != nil {
		return supersedeFinalSnapshot{}, err
	}
	sequences, err := supersedeSequenceStates(ctx, database.store.Pool)
	if err != nil {
		return supersedeFinalSnapshot{}, err
	}
	for _, entry := range allowed {
		for _, sequence := range entry.Sequences {
			var name string
			if err := database.store.Pool.QueryRow(ctx, "select $1::text::regclass::text", sequence.Name).Scan(&name); err != nil {
				return supersedeFinalSnapshot{}, fmt.Errorf("resolve listed sequence %s: %w", sequence.Name, err)
			}
			delete(sequences, name)
		}
	}
	losses, err := supersedeLosses(ctx, database.store.Pool, schema, allowed)
	if err != nil {
		return supersedeFinalSnapshot{}, err
	}
	compared := make(map[string]string, len(schema.tables))
	for _, table := range schema.tables {
		compared[table] = supersedeComparedRows(table, schema.columns[table], sequenceColumns[table], losses[table])
	}
	doneSnapshot()
	return supersedeFinalSnapshot{schema: dump, rows: rows, tables: schema.tables, sequences: sequences, compared: compared, columns: schema.columns}, nil
}

func supersedeDatabaseDifference(first supersedeDatabase, base supersedeFinalSnapshot, other supersedeDatabase, snap supersedeFinalSnapshot) error {
	if diff := dbcompare.SchemaDiff(base.schema, snap.schema); diff != "" {
		return fmt.Errorf("schema differs for %s against %s: %s", first.history, other.history, diff)
	}
	if !slices.Equal(base.tables, snap.tables) {
		return fmt.Errorf("compared tables differ for %s", other.history)
	}
	for _, table := range base.tables {
		if table == versionTable && base.rows[table] != snap.rows[table] {
			return fmt.Errorf("rows of %s differ for %s against %s: %d rows / %d rows; digest %s / %s", table, first.history, other.history, base.rows[table].rows, snap.rows[table].rows, base.rows[table].md5, snap.rows[table].md5)
		}
	}
	if !maps.Equal(base.sequences, snap.sequences) {
		return fmt.Errorf("sequence state differs for %s against %s: %v / %v", first.history, other.history, base.sequences, snap.sequences)
	}
	return nil
}

type supersedeBatcher interface {
	pgmigrate.Querier
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

type supersedeSchemaFacts struct {
	tables  []string
	columns map[string][]string
}

func readSupersedeSchemaFacts(ctx context.Context, q pgmigrate.Querier) (supersedeSchemaFacts, error) {
	read, err := q.Query(ctx, `select c.oid::regclass::text,
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where a.attnum > 0 and not a.attisdropped), '{}')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_attribute a on a.attrelid = c.oid
		where `+comparedRelations+`
		group by c.oid`)
	if err != nil {
		return supersedeSchemaFacts{}, fmt.Errorf("read the compared tables and their columns: %w", err)
	}
	facts := supersedeSchemaFacts{columns: map[string][]string{}}
	var table string
	var columns []string
	if _, err := pgx.ForEachRow(read, []any{&table, &columns}, func() error {
		facts.tables = append(facts.tables, table)
		facts.columns[table] = slices.Clone(columns)
		return nil
	}); err != nil {
		return supersedeSchemaFacts{}, fmt.Errorf("read the compared tables and their columns: %w", err)
	}
	slices.Sort(facts.tables)
	return facts, nil
}

func supersedeComparedRows(table string, columns []string, sequences map[string]bool, losses []supersedecases.Loss) string {
	selected := make([]string, 0, len(columns))
	for _, column := range columns {
		if table == versionTable && (column == "applied_at" || column == "applied_checksum") {
			continue
		}
		quoted := pgx.Identifier{column}.Sanitize()
		value := quoted
		if sequences[column] {
			value = "(" + quoted + " is null)"
		}
		var masks []string
		for _, loss := range losses {
			if slices.Contains(loss.Columns, column) {
				masks = append(masks, "("+loss.Where+")")
			}
		}
		if len(masks) > 0 {
			value = "case when " + strings.Join(masks, " or ") + " then null else " + value + " end"
		}
		selected = append(selected, value+" as "+quoted)
	}
	sql := "select " + strings.Join(selected, ", ") + " from " + table
	var predicates []string
	for _, loss := range losses {
		if len(loss.Columns) == 0 {
			predicates = append(predicates, "not coalesce(("+loss.Where+"), false)")
		}
	}
	if len(predicates) > 0 {
		sql += " where " + strings.Join(predicates, " and ")
	}
	return sql
}

func supersedeLosses(ctx context.Context, q pgmigrate.Querier, schema supersedeSchemaFacts, entries []supersedecases.Entry) (map[string][]supersedecases.Loss, error) {
	losses := map[string][]supersedecases.Loss{}
	for _, entry := range entries {
		for _, loss := range entry.Losses {
			if loss.Table == "" || strings.TrimSpace(loss.Where) == "" || strings.TrimSpace(loss.Reason) == "" {
				return nil, fmt.Errorf("irrecoverable accidental loss on %q needs a table, predicate and reason", loss.Table)
			}
			var table string
			if err := q.QueryRow(ctx, "select $1::text::regclass::text", loss.Table).Scan(&table); err != nil {
				return nil, fmt.Errorf("resolve accidental loss table %s: %w", loss.Table, err)
			}
			if !slices.Contains(schema.tables, table) {
				return nil, fmt.Errorf("accidental loss names missing table %s", loss.Table)
			}
			for _, column := range loss.Columns {
				if !slices.Contains(schema.columns[table], column) {
					return nil, fmt.Errorf("accidental loss names missing column %s.%s", loss.Table, column)
				}
			}
			losses[table] = append(losses[table], loss)
		}
	}
	return losses, nil
}

func supersedeRowDigests(ctx context.Context, q supersedeBatcher, schema supersedeSchemaFacts, sequences runVaryingColumns, entries []supersedecases.Entry) (map[string]rowDigest, error) {
	losses, err := supersedeLosses(ctx, q, schema, entries)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	for _, table := range schema.tables {
		rows := supersedeComparedRows(table, schema.columns[table], sequences[table], losses[table])
		batch.Queue(`select count(*), md5(coalesce(string_agg(r.*::text, E'\n' order by r.*::text collate "C"), '')) from (` + rows + `) r`)
	}
	results := q.SendBatch(ctx, batch)
	digests := make(map[string]rowDigest, len(schema.tables))
	for _, table := range schema.tables {
		var digest rowDigest
		if err := results.QueryRow().Scan(&digest.rows, &digest.md5); err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("digest the rows of %s: %w", table, err)
		}
		digests[table] = digest
	}
	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("digest the rows of every compared table: %w", err)
	}
	return digests, nil
}

func supersedeVaryingColumns(ctx context.Context, schema supersedeSchemaFacts, first, second supersedeBatcher) (runVaryingColumns, error) {
	var one, other map[string]map[string]string
	var firstErr, otherErr error
	var reading sync.WaitGroup
	reading.Add(1)
	go func() {
		defer reading.Done()
		one, firstErr = supersedeColumnDigests(ctx, schema, first)
	}()
	other, otherErr = supersedeColumnDigests(ctx, schema, second)
	reading.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if otherErr != nil {
		return nil, otherErr
	}
	varying := runVaryingColumns{}
	for _, table := range schema.tables {
		columns := maps.Clone(one[table])
		if columns == nil {
			columns = map[string]string{}
		}
		maps.Copy(columns, other[table])
		for column := range columns {
			if one[table][column] == other[table][column] {
				continue
			}
			if varying[table] == nil {
				varying[table] = map[string]bool{}
			}
			varying[table][column] = true
		}
	}
	return varying, nil
}

func supersedeColumnDigests(ctx context.Context, schema supersedeSchemaFacts, q supersedeBatcher) (map[string]map[string]string, error) {
	batch := &pgx.Batch{}
	var tables []string
	for _, table := range schema.tables {
		if table == versionTable {
			continue
		}
		tables = append(tables, table)
		rows := supersedeComparedRows(table, schema.columns[table], nil, nil)
		batch.Queue(`select e.key, md5(string_agg(e.value::text, E'\n' order by e.value::text collate "C"))
			from (` + rows + `) r cross join lateral jsonb_each(to_jsonb(r)) e group by e.key`)
	}
	results := q.SendBatch(ctx, batch)
	digests := make(map[string]map[string]string, len(tables))
	for _, table := range tables {
		read, err := results.Query()
		if err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read the values of each column of %s: %w", table, err)
		}
		values := map[string]string{}
		var column, digest string
		if _, err := pgx.ForEachRow(read, []any{&column, &digest}, func() error {
			values[column] = digest
			return nil
		}); err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read the values of each column of %s: %w", table, err)
		}
		digests[table] = values
	}
	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("read the values of each column of every compared table: %w", err)
	}
	return digests, nil
}
