package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The registry's writes record their changes in the change log's outbox
// (delivery_changes_pending, migration 20261117100001) and take no change log lock: each write's
// drain moves a batch of them into the log in a short transaction of its own after it commits
// (delivery.DrainPendingBatch). Before that, each took the change log's lock (6900) in a trigger
// in the middle of its transaction, and then each took it first, before any other lock; in the
// first order two writers waited on each other in a cycle. The tests below run two writers at once
// in the orders a review traced to such a deadlock, each through the registry's call that makes
// it, with the first writer paused, by a trigger of the test's own database, at the step after
// which the old order waited on the second.

// pauseKey is the advisory lock a paused insert waits for (pauseInserts).
const pauseKey = int64(6900_4815)

// pauseInserts makes every insert into table of a row when holds wait, before the row is written,
// for a lock the answered transaction holds: the test commits it to let the insert on. The
// trigger is the test database's alone.
func pauseInserts(t *testing.T, r rig, table, when string) pgx.Tx {
	t.Helper()
	ctx := t.Context()
	for _, statement := range []string{
		`create or replace function evals_test_pause() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(tg_argv[0]::bigint);
			return new;
		end $$`,
		fmt.Sprintf(`create trigger evals_test_pause_%s before insert on %s for each row when (%s)
			execute function evals_test_pause('%d')`, table, table, when, pauseKey),
	} {
		if _, err := r.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("pause the inserts into %s: %v", table, err)
		}
	}
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pause: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, pauseKey); err != nil {
		t.Fatalf("take the pause's lock: %v", err)
	}
	return holder
}

// leaveGaps deletes every zero row of the rig's project, the rows its readings writes left after
// their readings' days (writeLoggedZeros), so the days after a reading hold no row again for a race
// to write.
func leaveGaps(t *testing.T, r rig) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `delete from eval_days where project_key = $1 and n = 0`, r.project); err != nil {
		t.Fatalf("delete the zero rows the readings writes left: %v", err)
	}
}

// race runs first until it waits on the pause holder holds, then second until it waits too,
// behind the pause or behind first, or answers, then lets first on and answers both writers'
// errors. A second writer that needs no lock first holds answers at once: in the old orders it
// waited on the change log's lock, which no eval writer takes any more. Each writer runs under
// testwait.Context(t), so a wait that never ends fails by name before the test binary's deadline.
// Each of whileWaiting runs once the second writer waits or answered, before first is let on: what
// a test observes of the two writers' waits.
func race(t *testing.T, holder pgx.Tx, first, second func(ctx context.Context) error, whileWaiting ...func()) (error, error) {
	t.Helper()
	ctx := testwait.Context(t)
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first(ctx) }()
	storetest.WaitForLockWaiters(t, holder, 1)
	go func() { secondDone <- second(ctx) }()
	var secondErr error
	secondAnswered := false
	testwait.UntilPolling(t, 10*time.Millisecond, "the second writer to wait, behind the pause or the first writer, or to answer (the writers waiting, last read)", func() (int, bool) {
		select {
		case secondErr = <-secondDone:
			secondAnswered = true
			return 0, true
		default:
		}
		waiting, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting >= 2
	})
	for _, observe := range whileWaiting {
		observe()
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("let the first writer on: %v", err)
	}
	if !secondAnswered {
		secondErr = testwait.Receive(t, "the second writer's answer once the first is let on", secondDone)
	}
	return testwait.Receive(t, "the first writer's answer once it is let on", firstDone), secondErr
}

// requireNoDeadlock fails the test where err is not nil, saying where it is Postgres's deadlock.
func requireNoDeadlock(t *testing.T, what string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == "40P01":
		t.Errorf("%s deadlocked (SQLSTATE 40P01): %v", what, err)
	case err != nil:
		t.Errorf("%s: %v", what, err)
	}
}

// requireQueuedOnTheEvalLock fails the test unless a backend waits, not granted, on the advisory
// lock of evalID (the key lockEvals takes, hashtext('eval:' || id) as a bigint, which pg_locks
// shows as its high half in classid, its low half in objid and objsubid 1) behind a backend that
// holds it and itself waits behind holder: a race's second writer, what names, queued on the eval's
// lock behind the paused first. It reads pg_locks through holder's own connection, as
// storetest.WaitForLockWaiters does.
func requireQueuedOnTheEvalLock(t *testing.T, holder pgx.Tx, evalID, what string) {
	t.Helper()
	var queued bool
	if err := holder.QueryRow(context.Background(), `
		select exists (
			select 1
			from pg_locks waiter
			join pg_locks held on held.locktype = waiter.locktype and held.database = waiter.database
			  and held.classid = waiter.classid and held.objid = waiter.objid and held.objsubid = waiter.objsubid
			where waiter.locktype = 'advisory' and not waiter.granted and held.granted
			  and waiter.database = (select oid from pg_database where datname = current_database())
			  and waiter.classid = ((hashtext('eval:' || $1)::bigint >> 32) & 4294967295)::oid
			  and waiter.objid = (hashtext('eval:' || $1)::bigint & 4294967295)::oid
			  and waiter.objsubid = 1
			  and held.pid = any(pg_blocking_pids(waiter.pid))
			  and pg_backend_pid() = any(pg_blocking_pids(held.pid)))
	`, evalID).Scan(&queued); err != nil {
		t.Fatalf("read the waits on the lock of %s: %v", evalID, err)
	}
	if !queued {
		t.Errorf("%s did not wait on the advisory lock of %s while the paused writer held it", what, evalID)
	}
}

// A register write that lists or unlists a logged eval's series writes the new listing into every
// day row the series holds (relistDays), and every other writer of those rows takes the eval's
// lock before it reads the listing it writes into them, so none writes the listing the register
// write replaced once that write has committed. The test below pauses such a writer after its
// read of the listing while a register write unlists the series. Before, the paused writer held no
// lock of the eval: the register write unlisted the stored rows and committed beside it, and the
// writer, let on, wrote the old listing into the rows it wrote, which a window then folded.

// listDepth is a register write that lists or unlists the depth series of slug.
func listDepth(r rig, slug string, listed bool) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: slug, Caller: alice,
			Series: []SeriesChange{{Series: "depth", Listed: Set(listed)}}})
		return err
	}
}

// requireDepthRows fails the test unless the depth series of slug holds want day rows, every one
// of them unlisted.
func requireDepthRows(t *testing.T, r rig, slug string, want int) {
	t.Helper()
	evalID := EvalID(r.project, slug)
	rows := r.count(t, `select count(*) from eval_days where eval_id = $1 and series = 'depth'`, evalID)
	listed := r.count(t, `select count(*) from eval_days where eval_id = $1 and series = 'depth' and listed`, evalID)
	if rows != want || listed != 0 {
		t.Errorf("depth holds %d day rows, %d of them listed, after the register write unlisted it; want %d, none listed", rows, listed, want)
	}
}

// TestARegisterWriteThatUnlistsASeriesBesideAReadingsWriteUnlistsEveryRow: a readings write of a
// listed series, one reading on a day that holds rows of it and one on a day that holds none (the
// zero rows the first write left taken away, leaveGaps), each counted in the project's row and its
// repository's, is paused at its readings' insert, after it read the series, while a register write
// unlists the series. The register write now waits for the readings write and then unlists every
// row, the ones the readings write made among them: its rows of the 6th and its zero rows of every
// day after it through today.
func TestARegisterWriteThatUnlistsASeriesBesideAReadingsWriteUnlistsEveryRow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	slug := "queue-depth"
	depth := func(key string, day int) json.RawMessage {
		return row(t, map[string]any{"series": "depth", "row_kind": "queue", "row_key": key, "value": float64(day), "measured_at": at(day, 9, 0),
			"attributes": map[string]any{"repo": "acme/web"}})
	}
	r.write(t, slug, alice, depth("a", 4), depth("b", 5))
	leaveGaps(t, r)
	holder := pauseInserts(t, r, "eval_readings", "new.row_key = 'paused'")
	readingsErr, registerErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{depth("paused", 4), depth("c", 6)}})
			return err
		},
		listDepth(r, slug, false))
	requireNoDeadlock(t, "the readings write", readingsErr)
	requireNoDeadlock(t, "the register write", registerErr)
	if t.Failed() {
		return
	}
	var clock time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select now()`).Scan(&clock); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	requireDepthRows(t, r, slug, 6+int(measures.Midnight(clock).Sub(at(6, 0, 0)).Hours()/24))
	if day := r.day(t, EvalID(r.project, slug), "depth", "", at(4, 0, 0)); day.N != 2 {
		t.Errorf("the 4th holds n %d, want both its readings", day.N)
	}
}

// TestAFirstReadingAndARegisterWriteWithDocTextNeverDeadlock: a register write that replaces an
// eval's method and a first reading under another slug of the same project, at once. The register
// write is paused at its version's insert, after it locked the project's evals-md to write the
// method; in the old order the first reading had then taken the change log's lock with its own
// version 1 and waited for evals-md to write its section, and the register write, let on, waited
// for the change log's lock: a deadlock. Both now land, each section in evals-md.
func TestAFirstReadingAndARegisterWriteWithDocTextNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "review-time", Caller: alice, Name: Set("Review time")}); err != nil {
		t.Fatalf("register review-time: %v", err)
	}
	holder := pauseInserts(t, r, "eval_versions", "new.written_via = 'register'")
	registerErr, readingErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: "review-time", Caller: alice, DocText: Set("Alice's method: time each review.")})
			return err
		},
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "deploy-wait", Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
			return err
		})
	requireNoDeadlock(t, "the register write", registerErr)
	requireNoDeadlock(t, "the first reading", readingErr)
	if t.Failed() {
		return
	}
	text, _ := r.document(t)
	if headings(text, "review-time") != 1 || headings(text, "deploy-wait") != 1 || !strings.Contains(text, "Alice's method: time each review.") {
		t.Errorf("evals-md does not hold one section of each eval with alice's method:\n%s", text)
	}
}

// TestAFirstReadingAndTheSeedNeverDeadlock: the seed of a project whose evals-md lost one
// catalogue method block, and a first reading under a slug of the same project, at once. The seed
// is paused at its versions' insert, after it locked evals-md to add the missing section; in the
// old order the first reading had then taken the change log's lock with its version 1 and waited
// for evals-md, and the seed, let on, waited for the change log's lock: a deadlock. Both now land:
// deploy-frequency's newest version names the block the seed added, and deploy-wait has its
// section.
func TestAFirstReadingAndTheSeedNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.registry.Ensure(t.Context(), r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	definition, _ := r.currentOf(t, SlugDeployFrequency)
	r.deleteBlock(t, r.documentID(t, r.project), definition.DocBlock)
	holder := pauseInserts(t, r, "eval_versions", "new.written_via = 'seed'")
	seedErr, readingErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.Ensure(ctx, r.project)
			return err
		},
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "deploy-wait", Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
			return err
		})
	requireNoDeadlock(t, "the seed", seedErr)
	requireNoDeadlock(t, "the first reading", readingErr)
	if t.Failed() {
		return
	}
	text, blocks := r.document(t)
	restored, _ := r.currentOf(t, SlugDeployFrequency)
	if !hasBlock(blocks, restored.DocBlock) || restored.DocBlock == definition.DocBlock || headings(text, "deploy-wait") != 1 {
		t.Errorf("deploy-frequency's doc_block %s is no block of evals-md, or is the deleted one, or deploy-wait has no one section:\n%s", restored.DocBlock, text)
	}
}

// TestTheSeedAndAMethodWriteTakeEvalLocksBeforeTheDocumentsLock: every registry write that touches
// the project's evals-md takes its eval locks (lockEval, lockEvals) before the document's owner
// lock (lockDocument), and holds no transaction id while it waits on either. While the test holds
// evals-md's owner lock:
//   - the seed of the project (Ensure) takes the catalogue evals' locks first and then waits on
//     the owner lock holding them and no transaction id;
//   - a first reading of a new slug takes that slug's eval lock and waits on the owner lock beside
//     the seed;
//   - a register write replacing deploy-frequency's method (doc_text) takes deploy-frequency's
//     eval lock first and waits on it behind the seed, never on the owner lock.
//
// Reversing the eval-lock and document-lock order in either the seed or the register write makes
// the seed wait holding no eval lock or makes the method write wait on the owner lock rather than
// on deploy-frequency's eval lock. Let go, every write lands.
func TestTheSeedAndAMethodWriteTakeEvalLocksBeforeTheDocumentsLock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	if _, err := r.registry.Ensure(ctx, r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	documentID := r.documentID(t, r.project)
	deployID := EvalID(r.project, SlugDeployFrequency)

	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, holder, store.ArtifactOwner(documentID)); err != nil {
		t.Fatalf("hold evals-md's owner lock: %v", err)
	}

	seedDone, methodDone, readingDone := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := r.registry.Ensure(ctx, r.project)
		seedDone <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	go func() {
		_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: SlugDeployFrequency, Caller: alice, DocText: Set("Alice's method: count the deploys.")})
		methodDone <- err
	}()
	go func() {
		_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "deploy-wait", Caller: alice, BuiltBy: testBuild,
			Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
		readingDone <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 3)
	// The seed and the first reading wait on the owner lock holding their eval locks and no
	// transaction id; the method write waits on deploy-frequency's eval lock behind the seed.
	requireQueuedWithNoTransactionID(t, holder, documentID, 2)
	requireQueuedOnTheEvalLock(t, holder, deployID, "the method write")

	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("release evals-md's owner lock: %v", err)
	}
	requireNoDeadlock(t, "the seed", testwait.Receive(t, "the seed's answer once evals-md's lock is let go", seedDone))
	requireNoDeadlock(t, "the method write", testwait.Receive(t, "the method write's answer once evals-md's lock is let go", methodDone))
	requireNoDeadlock(t, "the first reading", testwait.Receive(t, "the first reading's answer once evals-md's lock is let go", readingDone))
	if t.Failed() {
		return
	}
	text, blocks := r.document(t)
	definition, _ := r.currentOf(t, SlugDeployFrequency)
	if !hasBlock(blocks, definition.DocBlock) || !strings.Contains(text, "Alice's method: count the deploys.") || headings(text, "deploy-wait") != 1 {
		t.Errorf("evals-md does not hold alice's method and deploy-wait's section:\n%s", text)
	}
}

// TestFirstRegistrationsBesideAnEditOfEvalsMdNeitherDeadlockNorLoseASection: five first
// registrations of one project, three by a reading and two by a register write, and a person's
// edit of the project's evals-md, at once. A registration takes its eval's lock, then the
// document's owner lock (lockDocument, store.LockOwner), does the section's document work and
// stores its rows, and its commit sends the document's queued writes; the edit takes the owner
// lock first, as the edit route does (requireOpenOwnerStatus), then the document's other locks in
// the docs package's order (the writer slot, the advisory lock). The first registration is paused
// in its commit, at the insert of the document's version, holding all of them; the edit then
// waits on the owner lock; and the four other registrations each wait on it too, holding their
// eval's lock and no transaction id, so none of them holds back the event horizon while it waits
// (requireQueuedWithNoTransactionID). Each writer runs on a context marked as a route marks its
// request (store.WithTransactionTracking), so a second connection of the pool asked for inside
// its transaction is refused, as the server refuses it. Let on, every write lands: evals-md holds
// the edit's paragraph and one section of each eval, which its doc_block names.
func TestFirstRegistrationsBesideAnEditOfEvalsMdNeitherDeadlockNorLoseASection(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.write(t, "deploy-wait", alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 1, "measured_at": at(4, 9, 0)}))
	documentID := r.documentID(t, r.project)
	firstRegistrations{r: r, documentID: documentID}.run(t, "review-time", "build-minutes", "merge-wait", "flaky-reruns")
}

// TestAFirstRegistrationBesideAnEarlierBuildNeitherDeadlocksNorLosesASection is the race above in
// the owner lock's rollout mode: a process of a build before the owner lock is in the fleet (a
// server_processes row at owner lock protocol 0, registerEarlierBuildProcess), which serialises
// the document's writers on its row alone, so every owner lock of this build takes the document's
// row too, right after the advisory lock (store.LockOwner). The paused registration holds the
// document's row from its read phase, which an earlier build's writer of the document waits on;
// the edit and two other first registrations, a register write and a reading, wait on the
// advisory lock before they take the row, still holding no transaction id. Let on, every write
// lands, none deadlocked, and evals-md holds the edit's paragraph and one section of each eval.
func TestAFirstRegistrationBesideAnEarlierBuildNeitherDeadlocksNorLosesASection(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.write(t, "deploy-wait", alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 1, "measured_at": at(4, 9, 0)}))
	documentID := r.documentID(t, r.project)
	registerEarlierBuildProcess(t, r)
	firstRegistrations{r: r, documentID: documentID, earlierBuild: true}.run(t, "review-time", "build-minutes")
}

// registerEarlierBuildProcess writes a server_processes row as a process of a build before the
// owner lock protocol leaves it, as the api package's rollout tests do: no owner_lock_protocol, so
// the column's default 0, which keeps that build in the fleet for store.OwnerLockLegacyWindow.
func registerEarlierBuildProcess(t *testing.T, r rig) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `
		insert into server_processes (instance, commit, signing_keys)
		values (gen_random_uuid(), 'earlier0build', '{fingerprint}')`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
}

// firstRegistrations is the race of first registrations beside an edit of the project's
// evals-md, documentID, which already holds deploy-wait's section: cache-hits' reading, paused at
// the insert of the document's version, the edit, and a first registration of each slug run is
// given, queued behind the two, alternately a register write and a reading. earlierBuild says a
// process of an earlier build is in the fleet, so the paused registration holds the document's row.
type firstRegistrations struct {
	r            rig
	documentID   string
	earlierBuild bool
}

func (f firstRegistrations) run(t *testing.T, queuedSlugs ...string) {
	t.Helper()
	r := f.r
	reading := func(slug string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			written, err := r.registry.WriteReadings(store.WithTransactionTracking(ctx), Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
			if err == nil && !written.Registered {
				err = fmt.Errorf("the first reading under %s registered no eval", slug)
			}
			return err
		}
	}
	register := func(slug string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := r.registry.Register(store.WithTransactionTracking(ctx), Registration{Project: r.project, Slug: slug, Caller: alice, Name: Set("Registered " + slug)})
			return err
		}
	}
	documentID := f.documentID
	const note = "Alice's note: every eval of this project is measured on the main branch."
	edit := func(ctx context.Context) error {
		ctx = store.WithTransactionTracking(ctx)
		tx, err := r.database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		// The document's owner lock, then a read of its row in the next statement, as the edit
		// route takes them (requireOpenOwnerStatus, store.LockOwnerAndRead).
		if err := store.LockOwnerAndRead(ctx, tx, store.ArtifactOwner(documentID), `
			select true from artifacts where id = $1 and issue_key is null
		`, []any{documentID}, new(bool)); err != nil {
			return fmt.Errorf("lock the document's owner: %w", err)
		}
		joined, ledger := r.documents.Join(ctx, tx)
		defer ledger.Discard()
		applied, err := r.documents.ApplyOps(joined, documentID, []model.EditOp{{Op: "insert", After: "end", Markdown: note}}, alice, nil)
		if err != nil {
			return err
		}
		if !applied.Changed {
			return errors.New("the edit changed nothing")
		}
		if _, err := r.documents.SnapshotVersion(joined, documentID, alice); err != nil {
			return err
		}
		return ledger.Commit(ctx)
	}
	type queuedRegistration struct {
		slug  string
		write func(ctx context.Context) error
	}
	queued := make([]queuedRegistration, len(queuedSlugs))
	for index, slug := range queuedSlugs {
		queued[index] = queuedRegistration{slug, register(slug)}
		if index%2 == 1 {
			queued[index].write = reading(slug)
		}
	}
	answers := make(chan error, len(queued))
	holder := pauseInserts(t, r, "artifact_versions", "true")
	firstErr, editErr := race(t, holder, reading("cache-hits"), edit, func() {
		ctx := testwait.Context(t)
		for _, registration := range queued {
			go func() { answers <- registration.write(ctx) }()
		}
		// The paused registration, the edit and every queued registration.
		storetest.WaitForLockWaiters(t, holder, 2+len(queued))
		requireQueuedWithNoTransactionID(t, holder, documentID, len(queued))
		if held := documentRowHeld(t, holder, documentID); held != f.earlierBuild {
			t.Errorf("the paused registration holds evals-md's row: %t; want %t, which an earlier build in the fleet makes every owner lock take (store.LockOwner)", held, f.earlierBuild)
		}
	})
	requireNoDeadlock(t, "the paused registration", firstErr)
	requireNoDeadlock(t, "the edit", editErr)
	for range queued {
		requireNoDeadlock(t, "a queued registration", testwait.Receive(t, "a queued registration's answer once the paused write is let on", answers))
	}
	if t.Failed() {
		return
	}
	text, blocks := r.document(t)
	if !strings.Contains(text, note) {
		t.Errorf("evals-md lost the edit's paragraph:\n%s", text)
	}
	for _, slug := range append([]string{"deploy-wait", "cache-hits"}, queuedSlugs...) {
		definition, _ := r.currentOf(t, slug)
		if headings(text, slug) != 1 || !hasBlock(blocks, definition.DocBlock) {
			t.Errorf("evals-md holds %d sections of %s, and its doc_block %q names a block of it: %t; want one, naming one",
				headings(text, slug), slug, definition.DocBlock, hasBlock(blocks, definition.DocBlock))
		}
	}
}

// requireQueuedWithNoTransactionID fails the test unless want backends that each hold an eval's
// lock (lockEval, a single-key advisory lock, which pg_locks shows with objsubid 1) wait, not
// granted, on the owner lock of the document documentID (store.LockOwner: the two-key advisory
// lock store.OwnerLockNamespace and the hashtext of the owner's lock key, which pg_locks shows as
// classid, objid and objsubid 2), and no backend waiting on it holds a transaction id: a backend
// that has one holds the lock on it, which pg_locks shows as a granted transactionid lock. The
// edit waits on the same lock holding no eval lock, and is not counted. It reads pg_locks through
// holder's own connection, as storetest.WaitForLockWaiters does, and only the test database's.
func requireQueuedWithNoTransactionID(t *testing.T, holder pgx.Tx, documentID string, want int) {
	t.Helper()
	var queued, withID int
	if err := holder.QueryRow(context.Background(), `
		select
			count(*) filter (where exists (
				select 1 from pg_locks own
				where own.pid = waiter.pid and own.locktype = 'advisory' and own.granted and own.objsubid = 1)),
			count(*) filter (where exists (
				select 1 from pg_locks own where own.pid = waiter.pid and own.locktype = 'transactionid' and own.granted))
		from pg_locks waiter
		where waiter.locktype = 'advisory' and not waiter.granted
		  and waiter.database = (select oid from pg_database where datname = current_database())
		  and waiter.classid = ($1::bigint & 4294967295)::oid
		  and waiter.objid = (hashtext($2)::bigint & 4294967295)::oid
		  and waiter.objsubid = 2
	`, int64(store.OwnerLockNamespace), store.ArtifactOwner(documentID).LockKey()).Scan(&queued, &withID); err != nil {
		t.Fatalf("read the waits on the owner lock of evals-md %s: %v", documentID, err)
	}
	if queued != want || withID != 0 {
		t.Errorf("%d writes holding an eval's lock wait on the owner lock of evals-md, and %d waiters on it hold a transaction id; want %d and none",
			queued, withID, want)
	}
}

// documentRowHeld reports whether another transaction holds the row of the document documentID
// locked: a `for no key update skip locked` of it from holder's own connection, which answers no
// row then, and does not wait.
func documentRowHeld(t *testing.T, holder pgx.Tx, documentID string) bool {
	t.Helper()
	rows, err := holder.Query(context.Background(), `select 1 from artifacts where id = $1 for no key update skip locked`, documentID)
	if err != nil {
		t.Fatalf("probe the row of evals-md %s: %v", documentID, err)
	}
	defer rows.Close()
	found := rows.Next()
	if err := rows.Err(); err != nil {
		t.Fatalf("probe the row of evals-md %s: %v", documentID, err)
	}
	return !found
}

// collidingIDs is how many eval ids of the shape P/s<n> the test below searches for two whose
// lock keys collide: the key is a 32-bit hash, so about ten pairs collide among 300,000 ids (12 on
// the server the test was written against, found in under a second).
const collidingIDs = 300_000

// TestTwoWritersLockingEvalsWhoseKeysCollideNeverDeadlock: lockEvals over ids whose lock keys
// (hashtext('eval:' || id)) collide. The test finds two ids, a and c, that share a key, and a
// third, b, between them in byte order under another key. While the test holds the shared key,
// one writer locks a and b and queues on it, and then a second locks b and c and queues too; the
// test then lets them on. Taken in the byte order of the ids, the first took the shared key and
// then b's and the second b's and then the shared key, c's: each waited for the other, and
// Postgres ended one of them with 40P01. Taken in key order, both take the two keys in one order,
// and both land.
func TestTwoWritersLockingEvalsWhoseKeysCollideNeverDeadlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	searched := time.Now()
	var a, b, c string
	var shared, other int32
	if err := database.Pool.QueryRow(ctx, `
		with ids as materialized (
			select 'P/s' || n as id, hashtext('eval:P/s' || n) as key from generate_series(1, $1::integer) n),
		pairs as (
			select min(id collate "C") as a, max(id collate "C") as c, key
			from ids group by key having count(*) = 2)
		select pairs.a, middle.id, pairs.c, pairs.key, middle.key
		from pairs cross join lateral (
			select ids.id, ids.key from ids
			where ids.id collate "C" > pairs.a and ids.id collate "C" < pairs.c and ids.key <> pairs.key
			limit 1) middle
		order by pairs.a
		limit 1
	`, collidingIDs).Scan(&a, &b, &c, &shared, &other); err != nil {
		t.Fatalf("find two of %d eval ids whose lock keys collide, and one between them: %v", collidingIDs, err)
	}
	t.Logf("%s and %s share the key %d and %s between them holds %d, found among %d ids in %s",
		a, c, shared, b, other, collidingIDs, time.Since(searched).Round(time.Millisecond))
	if !(a < b && b < c) {
		t.Fatalf("%s, %s and %s are not in byte order", a, b, c)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := lockEval(ctx, holder, a); err != nil {
		t.Fatalf("hold the key of %s: %v", a, err)
	}
	lock := func(ids ...string) <-chan error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the writer of %v: %v", ids, err)
		}
		done := make(chan error, 1)
		go func() {
			if err := lockEvals(ctx, tx, ids); err != nil {
				_ = tx.Rollback(context.Background())
				done <- err
				return
			}
			done <- tx.Commit(ctx)
		}()
		return done
	}
	first := lock(a, b)
	storetest.WaitForLockWaiters(t, holder, 1)
	second := lock(b, c)
	storetest.WaitForLockWaiters(t, holder, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the writers on: %v", err)
	}
	requireNoDeadlock(t, "the writer of "+a+" and "+b, testwait.Receive(t, "the first colliding-key writer", first))
	requireNoDeadlock(t, "the writer of "+b+" and "+c, testwait.Receive(t, "the second colliding-key writer", second))
}
