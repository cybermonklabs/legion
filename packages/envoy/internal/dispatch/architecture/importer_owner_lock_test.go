package architecture

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type importerOwnerAnswer struct {
	source      model.ArchitectureSource
	err         error
	envelopeErr error
	results     int
}

func callImporterOwnerEntry(ctx context.Context, importer *Importer, entry string) importerOwnerAnswer {
	if entry == "Sync" {
		source, err := importer.Sync(ctx, "CORE", archRepo)
		return importerOwnerAnswer{source: source, err: err, results: 1}
	}
	results, err := importer.SyncProject(ctx, "CORE")
	answer := importerOwnerAnswer{envelopeErr: err, results: len(results)}
	if len(results) == 1 {
		answer.source, answer.err = results[0].Source, results[0].Err
	}
	return answer
}

func pinImporterOwnerBackend(t *testing.T, importer *Importer, database *store.Store, tracer pgx.QueryTracer) uint32 {
	t.Helper()
	importer.store = storetest.SingleConnection(t, database)
	if tracer != nil {
		importer.store.Pool = storetest.Traced(t, importer.store.Pool, tracer, nil)
	}
	var pid uint32
	var name, wantName string
	if err := importer.store.Pool.QueryRow(t.Context(), `select pg_backend_pid(), current_database()`).Scan(&pid, &name); err != nil {
		t.Fatalf("identify the importer's own backend: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&wantName); err != nil {
		t.Fatalf("identify the fixture database: %v", err)
	}
	if name != wantName {
		t.Fatalf("importer backend %d is in database %q, want %q", pid, name, wantName)
	}
	return pid
}

func requireImporterOwnerWaitWithoutXID(t *testing.T, holder pgx.Tx, pid uint32, answered <-chan importerOwnerAnswer) {
	t.Helper()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("importer backend %d answered before the project owner was released: %+v", pid, answer)
	}
	if _, err := holder.Exec(t.Context(), `select pg_stat_clear_snapshot()`); err != nil {
		t.Fatalf("clear the holder's activity snapshot: %v", err)
	}
	var holdsID, backendXIDNull bool
	if err := holder.QueryRow(t.Context(), `
		select exists (
			select 1 from pg_locks l
			where l.pid = a.pid and l.locktype = 'transactionid' and l.granted
		), a.backend_xid is null
		from pg_stat_activity a
		where a.pid = $1 and a.datname = current_database()
	`, pid).Scan(&holdsID, &backendXIDNull); err != nil {
		t.Fatalf("read importer backend %d's transaction identity in current_database(): %v", pid, err)
	}
	if holdsID || !backendXIDNull {
		t.Errorf("importer backend %d waits for the project owner with a transaction id: granted transactionid=%t, backend_xid NULL=%t", pid, holdsID, backendXIDNull)
	}
}

func requireImporterOwnerAnswer(t *testing.T, answer importerOwnerAnswer, failure bool) {
	t.Helper()
	if answer.envelopeErr != nil || answer.results != 1 {
		t.Fatalf("sync envelope: %d source results, error %v", answer.results, answer.envelopeErr)
	}
	if failure {
		if answer.err == nil || !strings.Contains(answer.err.Error(), "duplicate component id") {
			t.Fatalf("import error = %v, want duplicate component id", answer.err)
		}
		if answer.source.LastError == nil || !strings.Contains(*answer.source.LastError, "duplicate component id") {
			t.Fatalf("returned source last_error = %v", answer.source.LastError)
		}
		return
	}
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo || answer.source.LastError != nil {
		t.Fatalf("sync source = %+v, error %v; want commit %s and no last_error", answer.source, answer.err, commitTwo)
	}
}

func TestArchitectureProjectWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"SyncProject", "Sync"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
				t.Fatalf("seed the previous projection: %v", err)
			}
			before := projectEvents(t, database)
			fake.commit, fake.files = commitTwo, validFiles()
			fake.files["server.md"] = "---\ntitle: Changed server\n---\nThe changed server.\n"
			pid := pinImporterOwnerBackend(t, importer, database, nil)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin project-owner holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner("CORE")); err != nil {
				t.Fatalf("hold only the project owner: %v", err)
			}
			answered := make(chan importerOwnerAnswer, 1)
			go func() { answered <- callImporterOwnerEntry(ctx, importer, entry) }()
			requireImporterOwnerWaitWithoutXID(t, holder, pid, answered)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the project owner: %v", err)
			}
			requireImporterOwnerAnswer(t, testwait.Receive(t, entry+" after project-owner release", answered), false)
			persisted, err := importer.loadSourceByRepo(ctx, "CORE", archRepo)
			if err != nil || persisted.LastCommit == nil || *persisted.LastCommit != commitTwo || persisted.LastError != nil || persisted.LastSyncAt == nil || persisted.Components != 3 {
				t.Fatalf("persisted projection source = %+v, error %v", persisted, err)
			}
			var snapshotFiles map[string]string
			if err := database.Pool.QueryRow(ctx, `select files from architecture_snapshots where project_key = 'CORE' and commit = $1`, commitTwo).Scan(&snapshotFiles); err != nil || !reflect.DeepEqual(snapshotFiles, fake.files) {
				t.Fatalf("projected snapshot = %#v, error %v; want changed files %#v", snapshotFiles, err, fake.files)
			}
			want := []string{
				"api|HTTP API|The API.|server|false|internal/api",
				"server|Changed server|The changed server.||false|",
				"store|Store|The store.||true|",
			}
			if got := componentRows(t, database); !reflect.DeepEqual(got, want) {
				t.Fatalf("projection = %#v, want %#v", got, want)
			}
			if got := componentEdges(t, database); !reflect.DeepEqual(got, []string{"api->store build"}) {
				t.Fatalf("projection dependencies = %#v", got)
			}
			if got := projectEvents(t, database); !reflect.DeepEqual(got, append(before, "architecture.synced "+commitTwo)) {
				t.Fatalf("architecture event increment = %#v, baseline %#v; want one synced", got, before)
			}
			var wrongOwners int
			if err := database.Pool.QueryRow(ctx, `select count(*) from events where type like 'architecture.%' and project_key is distinct from 'CORE'`).Scan(&wrongOwners); err != nil || wrongOwners != 0 {
				t.Fatalf("incorrectly owned architecture events = %d, error %v", wrongOwners, err)
			}
		})
	}
}

func TestArchitectureRecordFailureWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"SyncProject", "Sync"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
				t.Fatalf("seed the previous projection: %v", err)
			}
			beforeEvents, beforeRows := projectEvents(t, database), componentRows(t, database)
			fake.commit = commitBroken
			fake.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
			pid := pinImporterOwnerBackend(t, importer, database, nil)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin project-owner holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner("CORE")); err != nil {
				t.Fatalf("hold only the project owner: %v", err)
			}
			answered := make(chan importerOwnerAnswer, 1)
			go func() { answered <- callImporterOwnerEntry(ctx, importer, entry) }()
			requireImporterOwnerWaitWithoutXID(t, holder, pid, answered)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the project owner: %v", err)
			}
			answer := testwait.Receive(t, entry+" failure record after project-owner release", answered)
			requireImporterOwnerAnswer(t, answer, true)
			persisted, err := importer.loadSourceByRepo(ctx, "CORE", archRepo)
			if err != nil || persisted.LastError == nil || *persisted.LastError != *answer.source.LastError || persisted.LastCommit == nil || *persisted.LastCommit != commitOne {
				t.Fatalf("persisted failure source = %+v, error %v", persisted, err)
			}
			if got := componentRows(t, database); !reflect.DeepEqual(got, beforeRows) {
				t.Fatalf("failed import changed the projection: %#v, want %#v", got, beforeRows)
			}
			want := append(beforeEvents, "architecture.sync_failed "+*answer.source.LastError)
			if got := projectEvents(t, database); !reflect.DeepEqual(got, want) {
				t.Fatalf("failure event increment = %#v, want %#v", got, want)
			}
			var wrongOwners int
			if err := database.Pool.QueryRow(ctx, `select count(*) from events where type like 'architecture.%' and project_key is distinct from 'CORE'`).Scan(&wrongOwners); err != nil || wrongOwners != 0 {
				t.Fatalf("incorrectly owned architecture events = %d, error %v", wrongOwners, err)
			}
			if answer.source.Components != len(beforeRows) {
				t.Fatalf("failure source names %d components, want %d", answer.source.Components, len(beforeRows))
			}
		})
	}
}
