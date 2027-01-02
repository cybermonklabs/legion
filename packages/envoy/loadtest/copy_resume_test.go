package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestCopyResumesWhereItStopped stops a copy after a few of its replicate steps, runs it again
// under the same copy id, and finds each kind exactly three times, the census the first run
// counted, and every step of public.loadtest_copy_progress written once.
func TestCopyResumesWhereItStopped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writeResumeCopySource(t, database)
	ctx := context.Background()
	before := map[string]int64{}
	for _, kind := range append(slices.Clone(copyTestKinds), copyKindWorkflowNodes, copyKindWorkflowTuples) {
		before[kind] = countTable(t, ctx, database.Pool, kind)
	}
	opts := copyOptions{CopyID: "resume-test", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 40, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the first run of the copy ended with %v, want errCopyStopped", err)
	}
	var stepsDone int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.loadtest_copy_progress where copy_id = 'resume-test' and step = 'replicate'`).Scan(&stepsDone); err != nil {
		t.Fatal(err)
	}
	if stepsDone != 40 {
		t.Fatalf("the stopped copy wrote %d replicate steps, want 40", stepsDone)
	}
	opts.StopAfterSteps = 0
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	for _, k := range rec.Kinds {
		if k.Clone != before[k.Kind] {
			t.Errorf("the resumed copy's census counts %d %s, the clone held %d", k.Clone, k.Kind, before[k.Kind])
		}
	}
	for _, kind := range copyTestKinds {
		if after := countTable(t, ctx, database.Pool, kind); after != copyTestMultiple*before[kind] {
			t.Errorf("%s after the resumed copy: %d, want %d", kind, after, copyTestMultiple*before[kind])
		}
	}
	var twice int
	if err := database.Pool.QueryRow(ctx, `select count(*) from (select step, table_name, replica from public.loadtest_copy_progress where copy_id = 'resume-test' group by 1, 2, 3 having count(*) > 1) d`).Scan(&twice); err != nil {
		t.Fatal(err)
	}
	if twice != 0 {
		t.Errorf("%d steps of the copy are written twice", twice)
	}
}

// TestACopyStopsBeforeAReplicaThatWouldEndItAfterItsEndBy copies at multiple 3 with an -end-by
// already passed: once replica 1 is written, the one replica left would end the multiply after
// it, so the copy stops naming -end-by, and replica 2 has no replicate step.
func TestACopyStopsBeforeAReplicaThatWouldEndItAfterItsEndBy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writeResumeCopySource(t, database)
	ctx := context.Background()
	opts := copyOptions{CopyID: "end-by-test", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: time.Now().UTC(), EndBy: time.Now().Add(-time.Minute)}
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err == nil || !strings.Contains(err.Error(), "after -end-by") {
		t.Fatalf("a copy whose -end-by has passed ended with %v, want a stop before replica 2 naming -end-by", err)
	}
	steps := map[int]int{}
	rows, err := database.Pool.Query(ctx, `select replica, count(*)::int from public.loadtest_copy_progress
		where copy_id = 'end-by-test' and step = 'replicate' group by replica`)
	if err != nil {
		t.Fatal(err)
	}
	var replica, n int
	if _, err := pgx.ForEachRow(rows, []any{&replica, &n}, func() error {
		steps[replica] = n
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if steps[1] == 0 || steps[2] != 0 {
		t.Errorf("the stopped copy wrote replicate steps by replica %v, want replica 1's and none of replica 2", steps)
	}
}

func embeddingsHNSWIndexes(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `select i.relname::text, pg_get_indexdef(i.oid)
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'`)
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	indexes := map[string]string{}
	var name, definition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
		indexes[name] = definition
		return nil
	}); err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	return indexes
}

func migratedHNSWIndexes(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	indexes := embeddingsHNSWIndexes(t, ctx, pool)
	if len(indexes) == 0 {
		t.Fatal("the migrated database holds no HNSW index on embeddings, so the copy rebuilds none")
	}
	return indexes
}

func requireHNSWIndexesRebuilt(t *testing.T, ctx context.Context, pool *store.Pool, before map[string]string) {
	t.Helper()
	after := embeddingsHNSWIndexes(t, ctx, pool)
	for name, definition := range before {
		got, ok := after[name]
		switch {
		case !ok:
			t.Errorf("the copy left no HNSW index %s on embeddings", name)
		case got != definition:
			t.Errorf("the copy rebuilt %s as %q, the migrations built it as %q", name, got, definition)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("the copy left an HNSW index %s on embeddings that the migrated database did not hold", name)
		}
	}
}

// TestCopyRebuildsTheEmbeddingsIndex copies a small source and finds every HNSW index of
// embeddings the migrated database held before the copy present after it with the same
// definition, and checkCopyComplete refusing a copy whose buildindex step is missing. A check
// constraint refuses timestamp updates and replica writes while any HNSW index remains live, so the
// copy must drop every index before the shift, not merely before writing replicas.
func TestCopyRebuildsTheEmbeddingsIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "HNSW", 2)
	before := migratedHNSWIndexes(t, ctx, database.Pool)
	if _, err := database.Pool.Exec(ctx, `
		create function public.loadtest_hnsw_dropped() returns boolean language sql stable as 'select true';
		alter table public.issues add constraint loadtest_hnsw_dropped check (public.loadtest_hnsw_dropped());
		create or replace function public.loadtest_hnsw_dropped() returns boolean language sql stable as $$
			select not exists (
				select 1 from pg_index x
				join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
				where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'
			)
		$$
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "update public.issues set updated_at = updated_at + interval '1 second'"); err == nil {
		t.Fatal("the timestamp-update control passed with live HNSW indexes")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "loadtest_hnsw_dropped" {
			t.Fatalf("the timestamp-update control returned %v, want the live-index constraint refusal", err)
		}
		t.Log("control: a timestamp update with live HNSW indexes was refused by loadtest_hnsw_dropped (23514)")
	}
	opts := copyOptions{
		CopyID: "hnsw-test", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	requireHNSWIndexesRebuilt(t, ctx, database.Pool, before)
	requireValidConstraint(t, ctx, database.Pool, "loadtest_hnsw_dropped")
	if err := checkCopyComplete(ctx, database, "hnsw-test", nil); err != nil {
		t.Fatalf("checkCopyComplete on a finished copy: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = 'hnsw-test' and step = $1`, copyStepBuildIndex); err != nil {
		t.Fatal(err)
	}
	if err := checkCopyComplete(ctx, database, "hnsw-test", nil); err == nil {
		t.Fatal("checkCopyComplete passed a copy whose buildindex step is missing")
	}
}

// TestCopyResumedAfterTheIndexDropRebuildsEveryHNSWIndex stops a copy at its first replicate step,
// after its dropindex step and before its buildindex step (StopAfterSteps counts replicate
// steps and index builds), finds no HNSW index of embeddings there, then resumes the copy under the same copy id
// and finds every HNSW index the migrated database held back with the same definition: the
// resumed copy rebuilds them from the definitions the drop step recorded, since the catalog no
// longer holds them.
func TestCopyResumedAfterTheIndexDropRebuildsEveryHNSWIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "HNSW", 2)
	before := migratedHNSWIndexes(t, ctx, database.Pool)
	opts := copyOptions{CopyID: "hnsw-resume", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the first run of the copy ended with %v, want errCopyStopped", err)
	}
	for step, want := range map[string]bool{copyStepDropIndex: true, copyStepBuildIndex: false} {
		var done bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from public.loadtest_copy_progress where copy_id = 'hnsw-resume' and step = $1)`, step).Scan(&done); err != nil {
			t.Fatal(err)
		}
		if done != want {
			t.Fatalf("the stopped copy's %s step done = %t, want %t", step, done, want)
		}
	}
	if left := embeddingsHNSWIndexes(t, ctx, database.Pool); len(left) > 0 {
		t.Fatalf("after the copy's dropindex step embeddings still holds the HNSW indexes %v", slices.Sorted(maps.Keys(left)))
	}
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	requireHNSWIndexesRebuilt(t, ctx, database.Pool, before)
}

type indexFile struct{ OID, Filenode uint32 }

func embeddingsHNSWFiles(t *testing.T, ctx context.Context, pool *store.Pool) map[string]indexFile {
	t.Helper()
	rows, err := pool.Query(ctx, `select i.relname::text, i.oid, i.relfilenode
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'`)
	if err != nil {
		t.Fatalf("read the files of embeddings' HNSW indexes: %v", err)
	}
	files := map[string]indexFile{}
	var name string
	var file indexFile
	if _, err := pgx.ForEachRow(rows, []any{&name, &file.OID, &file.Filenode}, func() error {
		files[name] = file
		return nil
	}); err != nil {
		t.Fatalf("read the files of embeddings' HNSW indexes: %v", err)
	}
	return files
}

func writeSourceOfTwoHNSWIndexes(t *testing.T, ctx context.Context, database *store.Store) map[string]string {
	t.Helper()
	writeSmallCopySource(t, database, "HNSW", 2)
	for name := range migratedHNSWIndexes(t, ctx, database.Pool) {
		if _, err := database.Pool.Exec(ctx, `drop index public.`+quoteIdent(name)); err != nil {
			t.Fatal(err)
		}
	}
	// A recorded migration whose index is absent makes the copy build that index before its multiply.
	owed, err := database.OwedIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range owed {
		if _, err := database.Pool.Exec(ctx, `delete from public.schema_migrations where version = $1`, int64(index.Version)); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"issue", "comment"} {
		if _, err := database.Pool.Exec(ctx, `create index loadtest_hnsw_`+kind+` on public.embeddings
			using hnsw (embedding vector_cosine_ops) where kind = '`+kind+`' and embedding is not null`); err != nil {
			t.Fatal(err)
		}
	}
	return embeddingsHNSWIndexes(t, ctx, database.Pool)
}

// TestACopyStoppedBetweenTwoIndexBuildsBuildsOnlyTheOneLeft stops a copy once the first of two
// HNSW indexes of embeddings is built and resumes it: the first keeps its oid and its file, the
// second is there with its definition, and -check-complete refuses the stopped copy and passes the
// resumed one.
func TestACopyStoppedBetweenTwoIndexBuildsBuildsOnlyTheOneLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeSourceOfTwoHNSWIndexes(t, ctx, database)
	opts := copyOptions{CopyID: "index-resume", Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the first run of the copy ended with %v, want errCopyStopped after its first index", err)
	}
	first := embeddingsHNSWFiles(t, ctx, database.Pool)
	if len(first) != 1 {
		t.Fatalf("the copy stopped after its first index holds the HNSW indexes %v, want one", slices.Sorted(maps.Keys(first)))
	}
	if err := checkCopyComplete(ctx, database, "index-resume", nil); err == nil {
		t.Error("checkCopyComplete passed a copy with one of its two indexes built")
	}
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	requireHNSWIndexesRebuilt(t, ctx, database.Pool, before)
	after := embeddingsHNSWFiles(t, ctx, database.Pool)
	for name, file := range first {
		if after[name] != file {
			t.Errorf("the resumed copy built %s again: %+v before it, %+v after", name, file, after[name])
		}
	}
	if err := checkCopyComplete(ctx, database, "index-resume", nil); err != nil {
		t.Errorf("checkCopyComplete on the resumed copy: %v", err)
	}
}

// TestAResumedCopyTakesTheSingleIndexStepAsBuilt gives a copy whose indexes are all built the
// progress an earlier build of loadgen left, one buildindex row for them all, and resumes it: the
// copy ends, and each index keeps its oid and its file.
func TestAResumedCopyTakesTheSingleIndexStepAsBuilt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSourceOfTwoHNSWIndexes(t, ctx, database)
	opts := copyOptions{CopyID: "index-single", Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 2, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the first run of the copy ended with %v, want errCopyStopped after its second index", err)
	}
	built := embeddingsHNSWFiles(t, ctx, database.Pool)
	if len(built) != 2 {
		t.Fatalf("the stopped copy holds the HNSW indexes %v, want two", slices.Sorted(maps.Keys(built)))
	}
	if _, err := database.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = 'index-single' and step like 'buildindex%'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica) values ('index-single', 'buildindex', '', 0)`); err != nil {
		t.Fatal(err)
	}
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	if after := embeddingsHNSWFiles(t, ctx, database.Pool); !maps.Equal(after, built) {
		t.Errorf("the resumed copy holds the indexes %+v, want them as they were built: %+v", after, built)
	}
}

// TestACopyPastItsEndByStillBuildsItsIndexes copies at multiple 1, which has no replica to stop after,
// with an -end-by already passed: the copy builds each index and ends, since a stop there would throw
// away the replicas of a larger one.
func TestACopyPastItsEndByStillBuildsItsIndexes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeSourceOfTwoHNSWIndexes(t, ctx, database)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{CopyID: "index-end-by", Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: time.Now().UTC(), EndBy: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatalf("a copy with no replica left whose -end-by has passed ended with %v, want its indexes built", err)
	}
	requireHNSWIndexesRebuilt(t, ctx, database.Pool, before)
}

// TestTheIndexesLeftAreForecastByTheirSizes holds the forecast that the copy logs before an index build
// to the sizes of the indexes left, one after the other, at the slowest time for a byte so far and at
// most at the longest build. In each case the builds end just at -end-by, and the log says so.
func TestTheIndexesLeftAreForecastByTheirSizes(t *testing.T) {
	t.Parallel()
	const gb = 1_000_000_000
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	small := []int64{gb, gb, gb, gb, gb, gb, gb, gb, gb}
	for _, tc := range []struct {
		name string
		done []int64
		took []time.Duration
		left []int64
		need time.Duration
	}{
		{"nine small ones after one as large as all of them", []int64{9 * gb}, []time.Duration{9 * time.Hour}, small, 9 * time.Hour},
		{"two as large as the longest", []int64{9 * gb}, []time.Duration{9 * time.Hour}, []int64{9 * gb, 9 * gb}, 18 * time.Hour},
		{"one at the pace of a build that was slower for its size", []int64{9 * gb, gb}, []time.Duration{9 * time.Hour, 2 * time.Hour}, []int64{3 * gb}, 6 * time.Hour},
		{"one that the slowest pace would take past the longest", []int64{9 * gb, 1}, []time.Duration{9 * time.Hour, time.Hour}, []int64{8 * gb}, 9 * time.Hour},
		{"one without a size beside a small one", []int64{9 * gb}, []time.Duration{9 * time.Hour}, []int64{0, gb}, 10 * time.Hour},
		{"one after builds without a size", []int64{0, 0}, []time.Duration{3 * time.Hour, time.Hour}, []int64{gb}, 3 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var done []copyIndexRun
			for i, bytes := range tc.done {
				done = append(done, copyIndexRun{build: copyIndexBuild{bytes: bytes}, took: tc.took[i]})
			}
			var left []copyIndexBuild
			for _, bytes := range tc.left {
				left = append(left, copyIndexBuild{bytes: bytes})
			}
			requireIndexForecast(t, done, nil, left, 1, now, tc.need)
		})
	}
}

func requireIndexForecast(t *testing.T, done, running []copyIndexRun, left []copyIndexBuild, sessions int, now time.Time, need time.Duration) {
	t.Helper()
	logged := func(done []copyIndexRun, endBy time.Time) string {
		var line strings.Builder
		logIndexForecast(newLogger("copy", &line), done, running, left, sessions, now, endBy)
		return line.String()
	}
	at := func(end time.Time, against string) string {
		return fmt.Sprintf("the %d index builds left and the %d running need about %s on %d sessions, so these indexes are built at about %s, %s -end-by %s;",
			len(left), len(running), need, sessions, now.Add(need).UTC().Format(time.RFC3339), against, end.UTC().Format(time.RFC3339))
	}
	if end := now.Add(need); !strings.Contains(logged(done, end), at(end, "not after")) {
		t.Errorf("with -end-by %s away the copy logs %q, want %q", need, logged(done, end), at(end, "not after"))
	}
	if end := now.Add(need - time.Second); !strings.Contains(logged(done, end), at(end, "after")) {
		t.Errorf("with -end-by one second less than %s away the copy logs %q, want %q", need, logged(done, end), at(end, "after"))
	}
	if line := logged(nil, now) + logged(done, time.Time{}); line != "" {
		t.Errorf("before a build is measured, and with no -end-by, the copy logs %q, want nothing", line)
	}
}

// TestTheIndexesLeftAreForecastOnTheSessionsThatBuildThem forecasts the builds left on two sessions
// from the ones that ran and the ones that run: each build left goes to the session that is free first.
func TestTheIndexesLeftAreForecastOnTheSessionsThatBuildThem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const gb = int64(1) << 30
	btree := func(gigabytes int64) copyIndexBuild {
		return copyIndexBuild{name: "a_btree", definition: "CREATE INDEX a_btree ON public.t USING btree (id)", bytes: gigabytes * gb}
	}
	hnsw := func(gigabytes int64) copyIndexBuild {
		return copyIndexBuild{name: "a_graph", definition: "CREATE INDEX a_graph ON public.t USING hnsw (v)", bytes: gigabytes * gb}
	}
	ran := func(build copyIndexBuild, took time.Duration) copyIndexRun {
		return copyIndexRun{build: build, took: took, began: now.Add(-took)}
	}
	for _, tc := range []struct {
		name          string
		done, running []copyIndexRun
		left          []copyIndexBuild
		need          time.Duration
	}{
		{"one beside a running one of its size", []copyIndexRun{ran(btree(9), 9*time.Hour)}, []copyIndexRun{ran(btree(9), 4*time.Hour)}, []copyIndexBuild{btree(9)}, 9 * time.Hour},
		{"a second one after that running one", []copyIndexRun{ran(btree(9), 9*time.Hour)}, []copyIndexRun{ran(btree(9), 4*time.Hour)}, []copyIndexBuild{btree(9), btree(9)}, 14 * time.Hour},
		{"one while a running one has taken longest", []copyIndexRun{ran(btree(1), time.Hour)}, []copyIndexRun{ran(btree(20), 20*time.Hour)}, []copyIndexBuild{btree(15)}, 15 * time.Hour},
		{"a btree after a graph", []copyIndexRun{ran(hnsw(1), 10*time.Hour)}, nil, []copyIndexBuild{btree(2)}, 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireIndexForecast(t, tc.done, tc.running, tc.left, 2, now, tc.need)
		})
	}
}

// TestTheReplicasLeftAreForecastWithTheIndexBuildsAllowance holds the check after a replica to the
// replicas left at its time and the index builds' allowance after them.
func TestTheReplicasLeftAreForecastWithTheIndexBuildsAllowance(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		allowance time.Duration
		endBy     time.Time
		stops     bool
	}{
		{"both end at -end-by", 3 * time.Hour, now.Add(5 * time.Hour), false},
		{"both end after -end-by", 3 * time.Hour, now.Add(5*time.Hour - time.Second), true},
		{"no allowance, the replicas end at -end-by", 0, now.Add(2 * time.Hour), false},
		{"no allowance, the replicas end after -end-by", 0, now.Add(2*time.Hour - time.Second), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := copyReplicaEndCheck(newLogger("copy", io.Discard), 1, time.Hour, 2, tc.allowance, now, tc.endBy); (err != nil) != tc.stops {
				t.Errorf("the check after the replica answered %v, want a stop: %t", err, tc.stops)
			}
		})
	}
}

// The end that is posted counts each replica left as long as the last one, and the index builds' allowance after them.
func TestTheForecastAfterAReplicaIsPostedAndStopsOnlyACopyWithAnEnd(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, endBy := range []time.Time{{}, now.Add(24 * time.Hour)} {
		var posted strings.Builder
		err := copyReplicaEndCheck(newLogger("copy", &posted), 1, 2*time.Hour, 8, 15*time.Hour, now, endBy)
		if want := "8 replicas left, so the multiply ends at about 2026-12-02T07:00:00Z"; !strings.Contains(posted.String(), want) {
			t.Errorf("the check posts %q, want %q", &posted, want)
		}
		if stopped := err != nil; stopped == endBy.IsZero() {
			t.Errorf("with -end-by %s the check after replica 1 answered %v, want a stop only with one", endBy, err)
		}
	}
}

// TestACopyStopsBeforeItsIndexBuildsWhenTheirAllowanceEndsAfterItsEndBy copies at multiple 2 with
// an -end-by an hour away. An allowance of two hours stops the copy after its one replica, with no
// index built; the copy resumed with half an hour ends; and one run again with two hours, its
// indexes now built, is not held to them.
func TestACopyStopsBeforeItsIndexBuildsWhenTheirAllowanceEndsAfterItsEndBy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeSourceOfTwoHNSWIndexes(t, ctx, database)
	opts := copyOptions{CopyID: "index-allowance", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: time.Now().UTC(), EndBy: time.Now().Add(time.Hour), IndexAllowance: 2 * time.Hour}
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err == nil || !strings.Contains(err.Error(), "after -end-by") {
		t.Fatalf("a copy whose index builds are allowed past its -end-by ended with %v, want a stop naming -end-by", err)
	}
	if built := embeddingsHNSWIndexes(t, ctx, database.Pool); len(built) != 0 {
		t.Errorf("the stopped copy built the HNSW indexes %v, want none", slices.Sorted(maps.Keys(built)))
	}
	opts.IndexAllowance = 30 * time.Minute
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the copy resumed with an allowance that ends before its -end-by: %v", err)
	}
	requireHNSWIndexesRebuilt(t, ctx, database.Pool, before)
	opts.IndexAllowance = 2 * time.Hour
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Errorf("the copy run again with its indexes built: %v", err)
	}
}

// TestTheCopyFlagTakesTheIndexBuildsAllowance parses -index-allowance: a duration reaches the
// copy's options, and one below zero, which would bring the forecast's end forward, is refused.
func TestTheCopyFlagTakesTheIndexBuildsAllowance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsn, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parse := func(allowance string) (copyOptions, error) {
		_, opts, err := parseCopyCLI([]string{
			"-dsn-file", dsn, "-target", "cloudsql", "-instance", "loadtest-clone-1",
			"-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-",
			"-multiple", "1", "-out", dir, "-private-projects", "none", "-index-allowance", allowance,
		})
		return opts, err
	}
	if opts, err := parse("90m"); err != nil || opts.IndexAllowance != 90*time.Minute {
		t.Errorf("-index-allowance 90m gave %s, %v; want 1h30m0s", opts.IndexAllowance, err)
	}
	if _, err := parse("-1h"); err == nil || !strings.Contains(err.Error(), "-index-allowance") {
		t.Errorf("-index-allowance -1h answered %v, want a refusal naming the flag", err)
	}
}

// TestEachReplicaTakesARankOfItsOwnInOrder copies two projects at m = 3 and verifies that every
// issue in each project holds a distinct base-62 rank, every replica's rank sits strictly between
// its source's rank and the next source's rank (and after the last source's rank for the project's
// last issue), and a server built at the head moves a replica issue between two others with no error.
func TestEachReplicaTakesARankOfItsOwnInOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "RNKA", 4)
	writeSmallCopySource(t, database, "RNKB", 3)

	type rankedIssue struct {
		key  string
		rank string
	}
	readProjectRanks := func(project string) []rankedIssue {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select key, rank from issues where project_key = $1 order by rank collate "C", key`, project)
		if err != nil {
			t.Fatalf("read ranks for %s: %v", project, err)
		}
		defer rows.Close()
		var out []rankedIssue
		for rows.Next() {
			var r rankedIssue
			if err := rows.Scan(&r.key, &r.rank); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	srcByProject := map[string][]rankedIssue{
		"RNKA": readProjectRanks("RNKA"),
		"RNKB": readProjectRanks("RNKB"),
	}
	np := map[string]int{"RNKA": 4, "RNKB": 3}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        copyTestMultiple,
		PrivateProjects: []string{},
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	for _, project := range []string{"RNKA", "RNKB"} {
		after := readProjectRanks(project)
		src := srcByProject[project]
		if len(after) != len(src)*copyTestMultiple {
			t.Fatalf("%s holds %d issues after copy, want %d", project, len(after), len(src)*copyTestMultiple)
		}
		byKey := map[string]string{}
		for i, r := range after {
			byKey[r.key] = r.rank
			if i > 0 && after[i-1].rank >= r.rank {
				t.Errorf("%s ranks not strictly increasing: %s (%q) >= %s (%q)", project, after[i-1].key, after[i-1].rank, r.key, r.rank)
			}
		}
		for idx, s := range src {
			prev := s.rank
			next := ""
			if idx+1 < len(src) {
				next = src[idx+1].rank
			}
			if got := byKey[s.key]; got != s.rank {
				t.Errorf("%s source rank changed from %q to %q", s.key, s.rank, got)
			}
			for r := 1; r < copyTestMultiple; r++ {
				rkKey := replicaKey(t, s.key, np[project], r)
				got, ok := byKey[rkKey]
				if !ok {
					t.Fatalf("missing replica %s", rkKey)
				}
				if got <= prev {
					t.Errorf("%s rank %q is not strictly after %q", rkKey, got, prev)
				}
				if next != "" && got >= next {
					t.Errorf("%s rank %q is not strictly before next source %s (%q)", rkKey, got, src[idx+1].key, next)
				}
				prev = got
			}
		}
	}

	handler := newCopyTestServer(t, database)
	afterA := readProjectRanks("RNKA")
	targetKey := replicaKey(t, "RNKA-1", np["RNKA"], 1)
	afterKey := afterA[len(afterA)-2].key
	beforeKey := afterA[len(afterA)-1].key
	patchBody := fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, afterKey, beforeKey)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+targetKey, strings.NewReader(patchBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH rank on replica %s (%s): status=%d body=%s", targetKey, patchBody, rec.Code, rec.Body.String())
	}

	moved := readProjectRanks("RNKA")
	movedByKey := map[string]string{}
	for _, r := range moved {
		movedByKey[r.key] = r.rank
	}
	if movedByKey[afterKey] >= movedByKey[targetKey] || movedByKey[targetKey] >= movedByKey[beforeKey] {
		t.Fatalf("moved replica %s rank %q is not strictly between %s (%q) and %s (%q)",
			targetKey, movedByKey[targetKey], afterKey, movedByKey[afterKey], beforeKey, movedByKey[beforeKey])
	}
}

// TestCopyReplicatesSearchTextVersions proves that search_text_versions is kept and replicated
// (not emptied and rebuilt with FillToHorizon), holding m times the source's rows with each
// replica's keys, ids and search vectors, even when the event log holds an event payload that
// FillToHorizon cannot read. STV-1's spec is edited once and its first version stored as a delta,
// so each replica's rows that name that version hold the words only its text has.
func TestCopyReplicatesSearchTextVersions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "STV", 3)
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'STV-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatalf("read the spec of STV-1: %v", err)
	}
	t.Run("edit STV-1's spec", func(t *testing.T) {
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/artifacts/"+spec+"/edits",
			`{"ops":[{"op":"replace","find":"Copied text.","with":"Edited text."}]}`)
	})
	storeVersionAsDelta(t, ctx, database.Pool, spec, 1)

	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("FillToHorizon before copy: %v", err)
	}
	before := countTable(t, ctx, database.Pool, "search_text_versions")
	if before == 0 {
		t.Fatal("search_text_versions held 0 rows before copy")
	}
	if _, err := database.Pool.Exec(ctx, `
		update events set payload = '{}'::jsonb where id = (select min(id) from events)
	`); err != nil {
		t.Fatalf("corrupt first event payload: %v", err)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        copyTestMultiple,
		PrivateProjects: []string{},
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	after := countTable(t, ctx, database.Pool, "search_text_versions")
	if after != before*copyTestMultiple {
		t.Fatalf("search_text_versions holds %d rows after copy, want %d (%d * %d)", after, before*copyTestMultiple, before, copyTestMultiple)
	}
	for r := range copyTestMultiple {
		key := replicaKey(t, "STV-1", 3, r)
		var n int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from search_text_versions
			where kind = 'issue' and id = $1 and issue_key = $1 and project_key = 'STV'
			  and search @@ plainto_tsquery('english', $1)
		`, key).Scan(&n); err != nil {
			t.Fatalf("check search_text_versions for %s: %v", key, err)
		}
		if n == 0 {
			t.Errorf("search_text_versions holds no matching issue row for %s", key)
		}
		var commentRows int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from search_text_versions v
			join comments c on c.id::text = v.id
			where v.kind = 'comment' and v.issue_key = $1 and c.issue_key = $1
		`, key).Scan(&commentRows); err != nil {
			t.Fatalf("check comment search_text_versions for %s: %v", key, err)
		}
		if commentRows == 0 {
			t.Errorf("search_text_versions holds no matching comment row for %s", key)
		}
		for _, named := range []struct {
			number int
			holds  bool
		}{{1, true}, {2, false}} {
			var rows, matched int
			if err := database.Pool.QueryRow(ctx, `
				select count(*), count(*) filter (where search @@ plainto_tsquery('english', 'copied'))
				from search_text_versions
				where kind = 'issue' and id = $1 and spec_version = $2
			`, key, named.number).Scan(&rows, &matched); err != nil {
				t.Fatalf("read the rows of %s that name version %d of its spec: %v", key, named.number, err)
			}
			want := 0
			if named.holds {
				want = rows
			}
			if rows == 0 || matched != want {
				t.Errorf("%d of the %d rows of %s that name version %d of its spec hold the word \"copied\", want %d", matched, rows, key, named.number, want)
			}
		}
	}
	var cursorID, maxEventID int64
	if err := database.Pool.QueryRow(ctx, `select (select event_id from search_text_versions_fill where id = 1), (select max(id) from events)`).Scan(&cursorID, &maxEventID); err != nil {
		t.Fatal(err)
	}
	if cursorID != maxEventID {
		t.Errorf("search_text_versions_fill.event_id = %d, want max(events.id) = %d", cursorID, maxEventID)
	}
}

// TestTheCopyNamesANodeOnTheAsksThatNameOneInTheClone copies a clone whose asks and ask_followers
// rows each name their node, as production's do, and finds the node_kind of every replica set: the
// copy writes it and node_address beside each replica's graph_nodes. Its control copies the same
// source with the ask's node columns null and finds them null on every replica, so the copy neither
// drops a marker the clone holds nor sets one the clone left unset.
func TestTheCopyNamesANodeOnTheAsksThatNameOneInTheClone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const followerSession = "backfill-follower"

	writeSource := func(t *testing.T, database *store.Store, key string) string {
		t.Helper()
		var askID string
		if !t.Run("write "+key, func(t *testing.T) {
			handler := newCopyTestServer(t, database)
			copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+key+`","name":"Decisions backfill"}`)
			for _, title := range copySmallTitles[:2] {
				copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+key+`","title":"`+title+`","spec":"# Spec\n\nCopied text.\n"}`)
			}
			raw := copyTestPost(t, handler, "/api/v1/issues/"+key+"-1/asks", `{"question":"Ship `+key+`-1?","urgency":"low","options":[{"label":"Yes","description":"Ship"}]}`)
			var ask struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &ask); err != nil || ask.ID == "" {
				t.Fatalf("decode the ask from %s: %v", raw, err)
			}
			askID = ask.ID
			req := httptest.NewRequest(http.MethodPut, "/api/v1/asks/"+askID+"/followers/"+followerSession, nil)
			req.Header.Set("X-Dispatch-User", "alice")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("PUT /api/v1/asks/%s/followers/%s -> %d: %s", askID, followerSession, rec.Code, rec.Body.String())
			}
		}) {
			t.FailNow()
		}
		return askID
	}
	type nodeRows struct {
		Asks, AsksUnmarked, Followers, FollowersUnmarked int64
	}
	count := func(t *testing.T, database *store.Store) nodeRows {
		t.Helper()
		var n nodeRows
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from asks), (select count(*) from asks where node_kind is null),
			       (select count(*) from ask_followers), (select count(*) from ask_followers where node_kind is null)
		`).Scan(&n.Asks, &n.AsksUnmarked, &n.Followers, &n.FollowersUnmarked); err != nil {
			t.Fatalf("count the asks and their followers: %v", err)
		}
		return n
	}
	copyAt := func(t *testing.T, database *store.Store, copyID string) {
		t.Helper()
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
			CopyID:          copyID,
			Multiple:        copyTestMultiple,
			PrivateProjects: []string{},
			SkipMigrate:     true,
			RecoveryPoint:   time.Now().UTC(),
		}); err != nil {
			t.Fatalf("copyDatabase: %v", err)
		}
	}

	settled := storetest.Open(t)
	writeSource(t, settled, "SETTLED")
	source := count(t, settled)
	if source.Asks != 1 || source.Followers == 0 || source.AsksUnmarked != 0 || source.FollowersUnmarked != 0 {
		t.Fatalf("the settled source holds %+v, want one ask and at least one follower, each naming its node", source)
	}
	copyAt(t, settled, "settled-backfill")
	want := nodeRows{Asks: copyTestMultiple * source.Asks, Followers: copyTestMultiple * source.Followers}
	if got := count(t, settled); got != want {
		t.Errorf("the copy of the settled source holds %+v, want %+v: %d times the source's asks and followers, each naming its node", got, want, copyTestMultiple)
	}

	unsettled := storetest.Open(t)
	askID := writeSource(t, unsettled, "OWED")
	if _, err := unsettled.Pool.Exec(ctx, `update asks set node_kind = null, node_address = null where id = $1`, askID); err != nil {
		t.Fatalf("unmark the ask %s: %v", askID, err)
	}
	copyAt(t, unsettled, "owed-backfill")
	if got := count(t, unsettled); got.Asks != copyTestMultiple || got.AsksUnmarked != copyTestMultiple {
		t.Errorf("the copy of the source whose ask names no node holds %+v, want %d asks, each naming no node", got, copyTestMultiple)
	}
}
