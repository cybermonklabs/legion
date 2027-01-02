package architecture

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type importWindow struct {
	fake     *fakeSource
	importer *Importer
	database *store.Store
	pid      uint32
	broken   bool
	before   []string
}

func newImportWindow(t *testing.T, broken bool) importWindow {
	t.Helper()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(t.Context(), "CORE", archRepo); err != nil {
		t.Fatalf("import the first commit: %v", err)
	}
	fake.commit, fake.files = commitTwo, map[string]string{"server.md": "---\ntitle: Server\n---\nThe changed server.\n"}
	if broken {
		fake.commit, fake.files = commitBroken, map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	}
	importer.store = storetest.SingleConnection(t, database)
	window := importWindow{fake: fake, importer: importer, database: database, broken: broken, before: projectEvents(t, database)}
	if err := importer.store.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&window.pid); err != nil {
		t.Fatalf("read the importer's backend: %v", err)
	}
	return window
}

type importAnswer struct {
	source model.ArchitectureSource
	err    error
}

func (w importWindow) sync(ctx context.Context) importAnswer {
	source, err := w.importer.Sync(ctx, "CORE", archRepo)
	return importAnswer{source, err}
}

func (w importWindow) syncProject(ctx context.Context) importAnswer {
	results, err := w.importer.SyncProject(ctx, "CORE")
	if err != nil || len(results) != 1 {
		return importAnswer{err: err}
	}
	return importAnswer{results[0].Source, results[0].Err}
}

func (w importWindow) start(ctx context.Context, call func(context.Context) importAnswer) <-chan importAnswer {
	answered := make(chan importAnswer, 1)
	go func() { answered <- call(ctx) }()
	return answered
}

func (w importWindow) requireImported(t *testing.T, answer importAnswer, earlier ...string) {
	t.Helper()
	commit, event := commitTwo, "architecture.synced "+commitTwo
	if w.broken {
		commit = commitOne
		if answer.err == nil || answer.source.LastError == nil || !strings.Contains(*answer.source.LastError, "duplicate component id") {
			t.Fatalf("the import of a broken commit answered %+v, %v, want its recorded failure", answer.source, answer.err)
		}
		event = "architecture.sync_failed " + *answer.source.LastError
	} else if answer.err != nil || answer.source.LastError != nil {
		t.Fatalf("the import answered %+v, %v, want no error", answer.source, answer.err)
	}
	if answer.source.LastCommit == nil || *answer.source.LastCommit != commit {
		t.Fatalf("the import left the source at %v, want %s", answer.source.LastCommit, commit)
	}
	if got, want := projectEvents(t, w.database), slices.Concat(w.before, earlier, []string{event}); !slices.Equal(got, want) {
		t.Fatalf("the project's import events are %q, want %q", got, want)
	}
}

func beginHolder(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	return holder
}

func TestAnImportWaitsForItsProjectHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		broken bool
		call   func(importWindow, context.Context) importAnswer
	}{
		{"a source's import", false, importWindow.sync},
		{"a source's failure record", true, importWindow.sync},
		{"a project's import", false, importWindow.syncProject},
		{"a project's failure record", true, importWindow.syncProject},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := newImportWindow(t, row.broken)
			holder := beginHolder(t, window.database)
			if err := store.LockOwner(t.Context(), holder, store.ProjectOwner("CORE")); err != nil {
				t.Fatalf("hold CORE's owner lock: %v", err)
			}
			answered := window.start(t.Context(), func(ctx context.Context) importAnswer { return row.call(window, ctx) })
			if answer, early := storetest.WaitForQueuedBehind(t, holder, window.pid, answered); early {
				t.Fatalf("%s answered %+v while this test held CORE's owner lock", row.name, answer)
			}
			holds, err := storetest.HoldsTransactionID(t.Context(), window.database, window.pid)
			if err != nil {
				t.Fatal(err)
			}
			if holds {
				t.Fatalf("%s waits for CORE with a transaction id already open", row.name)
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatalf("release CORE's owner lock: %v", err)
			}
			window.requireImported(t, testwait.Receive(t, row.name+" to answer once CORE was released", answered))
		})
	}
}
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======

func TestAnImportThatMeetsTheEarlierLockOrderLeavesItsWorkToTheNextPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		broken bool
	}{{"an import", false}, {"a failure record", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := newImportWindow(t, row.broken)
			earlier := beginHolder(t, window.database)
			if _, err := earlier.Exec(t.Context(), `set local deadlock_timeout = '5s'`); err != nil {
				t.Fatalf("leave the deadlock to the import: %v", err)
			}
			if _, err := earlier.Exec(t.Context(), `select 1 from architecture_sources where project_key = 'CORE' for update`); err != nil {
				t.Fatalf("lock the source as the earlier build does: %v", err)
			}
			answered := window.start(t.Context(), window.sync)
			if answer, early := storetest.WaitForQueuedBehind(t, earlier, window.pid, answered); early {
				t.Fatalf("the import answered %+v while the earlier build held its source", answer)
			}
			lost := store.LockOwner(t.Context(), earlier, store.ProjectOwner("CORE"))
			if lost != nil && !store.ReadSQLState(lost).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("take CORE as the earlier build does: %v", lost)
			}
			if err := earlier.Rollback(t.Context()); err != nil {
				t.Fatalf("end the earlier build's write: %v", err)
			}
			answer := testwait.Receive(t, "the import to answer once the earlier build let go", answered)
			if lost != nil {
				window.requireImported(t, answer)
				return
			}
			if !store.ReadSQLState(answer.err).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("the import answered %+v, %v, want the deadlock that PostgreSQL ended it for", answer.source, answer.err)
			}
			var recorded []string
			if answer.source.LastError != nil {
				recorded = []string{"architecture.sync_failed " + *answer.source.LastError}
			}
			window.requireImported(t, window.sync(t.Context()), recorded...)
		})
	}
}

// An import that waits for the name of one component holds the lock on no other, so a write that names both can go on.
func TestAnImportWaitsForTheNameOfAComponentHoldingNoOther(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, commit: commitTwo, files: map[string]string{}}
	ids := []string{"api", "client", "queue"}
	for _, id := range ids {
		fake.files[id+".md"] = "---\ntitle: " + id + "\n---\nA component.\n"
	}
	importer, database := newImporterFixture(t, fake)
	importer.store = storetest.SingleConnection(t, database)
	window := importWindow{importer: importer, database: database, before: projectEvents(t, database)}
	if err := importer.store.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&window.pid); err != nil {
		t.Fatalf("read the importer's backend: %v", err)
	}
	holder := beginHolder(t, database)
	var inOrder []string
	if err := holder.QueryRow(t.Context(), `select array_agg(id order by `+store.ValueLockKey("components", "'CORE/' || id")+`) from unnest($1::text[]) id`, ids).Scan(&inOrder); err != nil {
		t.Fatal(err)
	}
	if inOrder[0] == ids[0] {
		t.Fatalf("the locks on the names come in the order %v, so this test cannot tell it from the order of the files", inOrder)
	}
	take := func(id string) (taken bool) {
		t.Helper()
		if err := holder.QueryRow(t.Context(), `select pg_try_advisory_xact_lock_shared($1, `+store.ValueLockKey("components", "'CORE/' || $2::text")+`)`,
			store.ValueLockNamespace, id).Scan(&taken); err != nil {
			t.Fatal(err)
		}
		return taken
	}
	if !take(inOrder[0]) {
		t.Fatalf("the name %s is not free", inOrder[0])
	}
	answered := window.start(t.Context(), window.sync)
	if answer, early := storetest.WaitForQueuedBehind(t, holder, window.pid, answered); early {
		t.Fatalf("the import answered %+v while the name %s was held", answer, inOrder[0])
	}
	for _, id := range inOrder[1:] {
		if !take(id) {
			t.Errorf("the import holds the name %s while it waits for %s", id, inOrder[0])
		}
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	window.requireImported(t, testwait.Receive(t, "the import to answer once the names were free", answered))
}
>>>>>>> 7d74987e09d8
