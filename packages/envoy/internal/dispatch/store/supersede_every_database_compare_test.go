package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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

func compareSupersededDatabases(t *testing.T, ctx context.Context, files fs.FS, entries map[string]supersedecases.Entry) error {
	t.Helper()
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
	admin := adminDatabaseURL(t)
	copies, err := testdb.OpenAdminPool(admin.String())
	if err != nil {
		return fmt.Errorf("open the supersede database admin pool: %w", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the supersede admin pool to come back, so the pool closes", copies.Close)
	})
	mixes := supersedeMixes(pairs)
	mixes = append(mixes, slices.Clone(mixes[0]))

	databases := make([]supersedeDatabase, len(mixes))
	runErrors := make([]error, len(mixes))
	for i := range mixes {
		databases[i].store = openSupersedeStore(t, copies, seeded)
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, skipped := range mixes {
		wg.Add(1)
		go func(i int, skipped []bool) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			history, err := runSupersedeHistory(t, ctx, admin, copies, &databases[i], set, pairs, skipped, i == len(mixes)-1)
			if err != nil {
				runErrors[i] = fmt.Errorf("supersede %s: %w", history, err)
				return
			}
			if i == len(mixes)-1 {
				history += " repeated"
			}
			databases[i].history = history
		}(i, skipped)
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

	allowed := make([]supersedecases.Entry, len(pairs))
	for i, pair := range pairs {
		allowed[i] = pair.entry
	}
	schema, err := readSupersedeSchemaFacts(ctx, databases[0].store.Pool)
	if err != nil {
		return err
	}
	varying, err := supersedeVaryingColumns(ctx, schema, databases[0].store.Pool, databases[len(databases)-1].store.Pool)
	if err != nil {
		return err
	}
	sequences := runVaryingColumns{}
	if err := addSequenceVarying(ctx, databases[0].store.Pool, sequences, allowed); err != nil {
		return err
	}
	if err := supersedeEndWrites(t, ctx, databases, varying); err != nil {
		return err
	}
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
	if err := supersedeCompareValues(ctx, set, databases, snapshots, sequences); err != nil {
		return err
	}
	for i, database := range databases[1:] {
		if err := supersedeDatabaseDifference(databases[0], snapshots[0], database, snapshots[i+1]); err != nil {
			return err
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
			defer func() {
				published := supersedeSeedStage(t, template.name, "template_publication")
				close(template.built)
				published(template.err)
			}()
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

func buildSupersedeSeed(t *testing.T, ctx context.Context, admin url.URL, prefix fs.FS) (seed string, err error) {
	t.Helper()
	name := "dispatch_template_" + randomDatabaseSuffix(t)
	built := supersedeSeedStage(t, name, "build")
	defer func() { built(err) }()
	connected := supersedeSeedStage(t, name, "admin_connect")
	conn, err := pgx.Connect(ctx, admin.String())
	connected(err)
	if err != nil {
		return "", fmt.Errorf("connect to make the supersede seed: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	created := supersedeSeedStage(t, name, "create_database")
	if _, err := conn.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		created(err)
		return "", fmt.Errorf("create the supersede seed: %w", err)
	}
	created(nil)
	migratedTemplates.mu.Lock()
	migratedTemplates.made = append(migratedTemplates.made, name)
	migratedTemplates.mu.Unlock()
	configured := supersedeSeedStage(t, name, "disable_jit")
	if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" set jit = off"); err != nil {
		configured(err)
		return "", fmt.Errorf("disable JIT on the supersede seed: %w", err)
	}
	configured(nil)
	opened := supersedeSeedStage(t, name, "open_store")
	store, err := Open(ctx, databaseOn(admin, name))
	opened(err)
	if err != nil {
		return "", fmt.Errorf("open the supersede seed: %w", err)
	}
	defer func() { store.Pool.Close() }()
	withTestDeadline(t, store)
	migrated := supersedeSeedStage(t, name, "migrate_exact_prefix")
	stopObserver := observeSupersedeSeed(t, ctx, admin, name)
	defer stopObserver()
	if err := store.migrate(ctx, prefix); err != nil {
		migrated(err)
		stopObserver()
		return "", fmt.Errorf("migrate the supersede seed through its exact prefix: %w", err)
	}
	migrated(nil)
	stopObserver()
	acquired := supersedeSeedStage(t, name, "acquire_seed_connection")
	seedConn, err := store.Pool.Acquire(ctx)
	acquired(err)
	if err != nil {
		return "", fmt.Errorf("acquire the supersede seed connection: %w", err)
	}
	populated := supersedeSeedStage(t, name, "seed_every_table")
	seeded := seedEveryTable(t.Logf)(ctx, seedConn.Conn())
	populated(seeded)
	seedConn.Release()
	if seeded != nil {
		return "", fmt.Errorf("seed every table of the supersede prefix: %w", seeded)
	}
	closed := supersedeSeedStage(t, name, "close_seed_pool")
	store.Pool.Close()
	closed(nil)
	published := supersedeSeedStage(t, name, "disable_template_connections")
	if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" with allow_connections false"); err != nil {
		published(err)
		return "", fmt.Errorf("close the supersede seed to new connections: %w", err)
	}
	published(nil)
	return name, nil
}

func supersedeSeedDiagnostic(t *testing.T, database, format string, args ...any) {
	fmt.Fprintf(os.Stderr, "supersede-seed-diagnostic at=%s test=%q database=%q %s\n",
		time.Now().UTC().Format(time.RFC3339Nano), t.Name(), database, fmt.Sprintf(format, args...))
}

func supersedeSeedDiagnosticError(err error) string {
	if err == nil {
		return "none"
	}
	var sqlError interface{ SQLState() string }
	var state string
	if errors.As(err, &sqlError) {
		state = sqlError.SQLState()
	}
	return fmt.Sprintf("type=%T sqlstate=%q canceled=%t deadline_exceeded=%t",
		err, state, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded))
}

func supersedeSeedStage(t *testing.T, database, stage string) func(error) {
	started := time.Now()
	supersedeSeedDiagnostic(t, database, "stage=%s event=begin", stage)
	return func(err error) {
		supersedeSeedDiagnostic(t, database, "stage=%s event=end elapsed=%s error={%s}",
			stage, time.Since(started), supersedeSeedDiagnosticError(err))
	}
}

func observeSupersedeSeed(t *testing.T, ctx context.Context, admin url.URL, database string) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		connected := supersedeSeedStage(t, database, "observer_connect")
		connectCtx, connectCancel := context.WithTimeout(ctx, time.Second)
		conn, err := pgx.Connect(connectCtx, admin.String())
		connectCancel()
		connected(err)
		if err != nil {
			return
		}
		defer func() {
			closed := supersedeSeedStage(t, database, "observer_close")
			closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer closeCancel()
			closed(conn.Close(closeCtx))
		}()
		availableCtx, availableCancel := context.WithTimeout(ctx, 750*time.Millisecond)
		var progressAvailable bool
		err = conn.QueryRow(availableCtx, "select to_regclass('pg_catalog.pg_stat_progress_create_index') is not null").Scan(&progressAvailable)
		availableCancel()
		supersedeSeedDiagnostic(t, database, "stage=migrate_exact_prefix event=observer_progress_available available=%t error={%s}",
			progressAvailable, supersedeSeedDiagnosticError(err))
		if err != nil {
			return
		}
		query := `select clock_timestamp(),
			coalesce((select jsonb_agg(to_jsonb(a) order by a.pid) from (
				select pid, backend_type, application_name, state, xact_start, query_start,
					backend_xid::text, backend_xmin::text, wait_event_type, wait_event,
					pg_blocking_pids(pid) as blockers, left(query, 1024) as query
				from pg_stat_activity
				where datname = $1 and pid <> pg_backend_pid()
				order by pid limit 8
			) a), '[]'::jsonb)::text, `
		if progressAvailable {
			query += `coalesce((select jsonb_agg(to_jsonb(p) order by p.pid) from (
				select * from pg_stat_progress_create_index
				where datname = $1 order by pid limit 8
			) p), '[]'::jsonb)::text`
		} else {
			query += `'unavailable'::text`
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for sample := 1; sample <= 60; sample++ {
			if ctx.Err() != nil {
				return
			}
			started := time.Now()
			sampleCtx, sampleCancel := context.WithTimeout(ctx, 750*time.Millisecond)
			var databaseAt time.Time
			var activity, progress string
			err := conn.QueryRow(sampleCtx, query, database).Scan(&databaseAt, &activity, &progress)
			sampleCancel()
			supersedeSeedDiagnostic(t, database,
				"stage=migrate_exact_prefix event=sample sample=%d started=%s elapsed=%s database_at=%s activity=%s progress_create_index=%s error={%s}",
				sample, started.UTC().Format(time.RFC3339Nano), time.Since(started),
				databaseAt.UTC().Format(time.RFC3339Nano), activity, progress, supersedeSeedDiagnosticError(err))
			if err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		supersedeSeedDiagnostic(t, database, "stage=migrate_exact_prefix event=observer_sample_limit samples=60")
	}()
	return sync.OnceFunc(func() {
		cancel()
		<-done
	})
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

func runSupersedeHistory(t *testing.T, ctx context.Context, admin url.URL, copies *testdb.AdminPool, database *supersedeDatabase, set []pgmigrate.Migration, pairs []supersedePairCase, skipped []bool, repeated bool) (string, error) {
	t.Helper()
	store := database.store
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
		if li >= 0 && !repeated {
			if beforeL[m.Version], err = readSupersedeCatalog(ctx, store.Pool); err != nil {
				return history, err
			}
		}
		var preN *Store
		var preCatalog supersedeCatalog
		if ni >= 0 {
			pair := pairs[ni]
			if !skipped[ni] && !repeated {
				if preCatalog, err = readSupersedeCatalog(ctx, store.Pool); err != nil {
					return history, err
				}
			}
			if !skipped[ni] && pair.entry.OldRows != "" {
				if err := supersedeEntryWrite(ctx, database, pair.next.Name, pair.entry.OldRows); err != nil {
					return history, fmt.Errorf("%s old-form rows before %s: %w", pair.old.Name, m.Name, err)
				}
			}
			if !repeated && (m.DownName != "" || !skipped[ni] && len(pair.entry.Exceptions) != 0) {
				preN, err = supersedeCopy(t, ctx, admin, copies, store)
				if err != nil {
					return history, err
				}
			}
		}
		if err := store.applyMigration(ctx, set, m); err != nil {
			if preN != nil {
				supersedeDiscard(t, admin, preN)
			}
			return history, fmt.Errorf("apply %s: %w", m.Name, err)
		}
		label := m.Name
		for _, pair := range pairs {
			if m.Version == pair.old.Version {
				label = pair.next.Name
			}
		}
		event, err := supersedeMigrationEvent(ctx, store.Pool, m.Version, label)
		if err != nil {
			return history, err
		}
		database.events = append(database.events, event)
		if li >= 0 && !repeated {
			if afterL[m.Version], err = readSupersedeCatalog(ctx, store.Pool); err != nil {
				return history, err
			}
		}
		if ni < 0 {
			continue
		}
		pair := pairs[ni]
		if !skipped[ni] && !repeated {
			post, err := readSupersedeCatalog(ctx, store.Pool)
			if err != nil {
				if preN != nil {
					supersedeDiscard(t, admin, preN)
				}
				return history, err
			}
			changes := supersedeRetentionChanges(beforeL[pair.old.Version], afterL[pair.old.Version], preCatalog, post)
			if err := checkSupersedeRetention(pair, changes); err != nil {
				if preN != nil {
					supersedeDiscard(t, admin, preN)
				}
				return history, err
			}
			if len(pair.entry.Exceptions) != 0 {
				postState, err := readSupersedeState(ctx, store)
				if err != nil {
					supersedeDiscard(t, admin, preN)
					return history, err
				}
				postN, err := supersedeCopy(t, ctx, admin, copies, store)
				if err != nil {
					supersedeDiscard(t, admin, preN)
					return history, err
				}
				probeBefore := preN
				if m.DownName != "" {
					probeBefore, err = supersedeCopy(t, ctx, admin, copies, preN)
					if err != nil {
						supersedeDiscard(t, admin, preN)
						supersedeDiscard(t, admin, postN)
						return history, err
					}
				}
				probeErr := supersedeProbe(ctx, probeBefore, pair, "pre-N")
				if probeErr == nil {
					probeErr = supersedeProbe(ctx, postN, pair, "post-N")
				}
				supersedeDiscard(t, admin, probeBefore)
				supersedeDiscard(t, admin, postN)
				if probeErr != nil {
					supersedeDiscard(t, admin, preN)
					return history, probeErr
				}
				if err := requireSupersedeState(ctx, store, postState, pair, "original after compatibility probes"); err != nil {
					supersedeDiscard(t, admin, preN)
					return history, err
				}
			}
		}
		if !repeated && m.DownName != "" {
			if err := supersedeRollback(t, ctx, preN, set, pair); err != nil {
				supersedeDiscard(t, admin, preN)
				return history, err
			}
			t.Logf("supersede: %s %s restores pre-N schema and N reapplies on disposable copy; %s", pair.old.Name, m.DownName, history)
		}
		if preN != nil {
			supersedeDiscard(t, admin, preN)
		}
		if skipped[ni] && pair.entry.NewRows != "" {
			if err := supersedeEntryWrite(ctx, database, pair.next.Name, pair.entry.NewRows); err != nil {
				return history, fmt.Errorf("%s new-form rows after %s: %w", pair.old.Name, m.Name, err)
			}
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

func openSupersedeStore(t *testing.T, copies *testdb.AdminPool, template string) *Store {
	t.Helper()
	store, err := Open(context.Background(), copies.DatabaseOn(t, template, "dispatch_test"))
	if err != nil {
		t.Fatalf("open the copy of %s: %v", template, err)
	}
	t.Cleanup(func() {
		if store.Pool != nil {
			testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
		}
	})
	return withTestDeadline(t, store)
}

func supersedeCopy(t *testing.T, ctx context.Context, admin url.URL, copies *testdb.AdminPool, store *Store) (*Store, error) {
	t.Helper()
	dsn := store.Pool.Config().ConnString()
	dbName := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	store.Pool = nil
	clone := openSupersedeStore(t, copies, dbName)
	reopened, err := Open(ctx, dsn)
	if err != nil {
		supersedeDiscard(t, admin, clone)
		return nil, fmt.Errorf("reopen %s after cloning: %w", dbName, err)
	}
	store.Pool = reopened.Pool
	return clone, nil
}

func supersedeDiscard(t *testing.T, admin url.URL, store *Store) {
	t.Helper()
	if store == nil || store.Pool == nil {
		return
	}
	name := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	store.Pool = nil
	adminExec(t, admin, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)")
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

func readSupersedeFinalSnapshot(ctx context.Context, schema supersedeSchemaFacts, database supersedeDatabase, sequenceColumns runVaryingColumns, allowed []supersedecases.Entry) (supersedeFinalSnapshot, error) {
	dump, err := dbcompare.SchemaDump(ctx, database.store.Pool.Config().ConnString())
	if err != nil {
		return supersedeFinalSnapshot{}, err
	}
	schema, err = readSupersedeSchemaFacts(ctx, database.store.Pool)
	if err != nil {
		return supersedeFinalSnapshot{}, err
	}
	rows, err := supersedeRowDigests(ctx, database.store.Pool, schema, sequenceColumns, allowed)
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
