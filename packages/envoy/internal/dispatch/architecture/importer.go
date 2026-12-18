package architecture

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	dispatchDir    = ".dispatch"
	archSubdirName = "architecture"
	SourceDir      = dispatchDir + "/" + archSubdirName

	ciChecksImportedMessage = "dispatch: imported the CI checks map"
	ciChecksRefusedMessage  = "dispatch: refused the CI checks map"
)

// isDispatchEntry is the keep rule of a sync's first listing, the one of .dispatch: the
// architecture subtree, whose id says whether the notes moved, and the CI checks map.
func isDispatchEntry(name string, kind notes.Kind) bool {
	return (name == archSubdirName && kind == notes.KindDirectory) ||
		(name == cichecks.FileName && kind == notes.KindFile)
}

// ciChecksMapWrite is the version of a repository's CI checks map a sync names in the
// repository's head row, in the transaction of the write that ends the sync: the repository's key
// (refs.RepoKey), the commit the sync read, the file's blob id, empty where the commit holds no
// file, and the map, whose Apps, Checks and Workflows are never nil. id is the ci_check_maps row
// of the version where the table holds it already (storedCIChecksMap), and 0 for a version the
// sync read from GitHub, which the write stores as a new row.
type ciChecksMapWrite struct {
	id        int64
	repo      string
	commitSHA string
	blobSHA   string
	parsed    cichecks.Map
}

var ErrNoSource = errors.New("no architecture source configured")

// SystemActor authors every importer-written event: the importer is not a
// human and not a session.
var SystemActor = model.Actor{Kind: "system", ID: "architecture-importer"}

// SourceColumns is the architecture_sources select list ScanSource reads, in
// scan order; every query that returns a source row selects exactly this,
// against the table under its own name (a select's from, or the target of an
// insert, update or delete ... returning). Its last column counts the
// components the source currently projects.
const SourceColumns = `project_key, id, repo, branch, enabled, installation_id, created_by, created_at, last_sync_at, last_commit, last_error, last_tree_sha,
	(select count(*) from components where components.project_key = architecture_sources.project_key and components.source_id = architecture_sources.id)`

// syncTimeout bounds one whole sync — every GitHub call plus the projection —
// so a slow upstream ends one source's shared flight (and so every caller
// waiting on it) instead of hanging on indefinitely. It is a constant: a test
// that needs a flight to meet this deadline moves the importer's clock
// (Importer.Clock) past it rather than shortening it.
const syncTimeout = 2 * time.Minute

// errSourceMoved is a sync that found the source's repo or branch changed
// while its fetch was in flight: nothing was written, and the next trigger
// imports the new configuration.
var errSourceMoved = errors.New("the architecture source changed during the sync; nothing was recorded")

// errSuperseded is a write that found the source row's version (xmin) no longer the one its sync
// loaded before fetching: another sync (any process's), a settings save or any other write
// committed since, so what this sync read from GitHub is older than what the row holds. Nothing
// was written, and Sync retries from the load.
var errSuperseded = errors.New("another sync of the architecture source recorded first; nothing was recorded")

// loadedSource is the source row as a sync loaded it before its fetch, with the row's version
// then: PostgreSQL's xmin, the transaction that wrote the row's current version, read as text.
// Every write of the row by any build changes it -- an importer write, a settings save that
// writes the same repository and branch again (and sets last_sync_at back to null, so
// last_sync_at cannot be the version), a toggle -- while the importer's own `for update` lock
// does not, and no migration is needed. A sync's writes compare it under the row lock.
type loadedSource struct {
	model.ArchitectureSource
	version string
}

// Importer imports a project's architecture model from its configured
// sources, one repository each. Its triggers are a push of a source's branch
// (Pushed, which the delivery intake hands each push event of a branch), the
// Settings Refresh button, the `dispatch architecture-sync` command, and the
// five-minute ticker (Run), which is the repair where a push event never
// arrives; every one funnels through one source's shared flight (Sync, and
// syncAfter for a push). What orders the writes of every process is the source
// row: each write takes its lock and commits only while the row's version
// (xmin) is still the one the sync loaded before its fetch, so a sync another
// write overtook never records the older head, files or failure it read
// (errSuperseded). Within one process, the callers of one source share one
// flight instead of each making its own set of GitHub calls, no lock is held
// across a GitHub call, and two sources — of one project or of two — never
// wait on each other here; the source row still orders what every process
// writes.
type Importer struct {
	store  *store.Store
	github *githubapp.Client
	events *events.Broker

	// GitHubReads records each pass of the running import (the pass syncAllLeased runs under its
	// lease) as the newest attempt of githubreads.ArchitectureImport, which GET /healthz answers:
	// whether a GitHub read of the pass failed, and the first failure. A sync the Settings Refresh
	// route, `dispatch architecture-sync` or the import a push starts (Importer.Pushed's worker)
	// runs records nothing. Nil records nothing.
	GitHubReads githubreads.Recorder

	// Clock is the clock each flight's deadline (syncTimeout) runs on. Nil, which every
	// deployment leaves it, is clock.Real(); a test hands a clocktest.Fake and moves it past the
	// deadline once the flight has armed it, rather than waiting the deadline out on the wall
	// clock.
	Clock clock.Clock

	// PushIntakeHold names the hold (duty_holds) under which the one process that delivers from the
	// delivery intake's durable hands each push of a branch to its importer
	// (delivery.PushIntakeHold), which cmd/dispatch sets before the import loop starts. Empty, as
	// a test may leave it, it names no hold, and every pass reads every enabled source (ListDue).
	PushIntakeHold string

	// refusedMaps holds, for each repository key whose .dispatch/ci-checks.yaml this process
	// refused, the blob it refused and the newest commit it listed that blob at
	// (refusedCIChecksMap). A refused file stores no row and moves no head row, so without it every
	// sync would read the same refused blob again and log it again, and a repository with no head
	// row would list .dispatch at every pass of an unmoved head (readCIChecksMap, syncOnce). It is
	// this process's memory alone, one entry for each repository, so a restart reads each refused
	// file once more.
	refusedMaps sync.Map

	// owner outlives every caller: the process stopping (Close) is the only
	// thing that cancels a flight, since a flight runs on behalf of callers
	// that have since left.
	owner   context.Context
	abandon context.CancelFunc
	// running counts every flight and every push worker, so Close waits for both. Close stops
	// it, so a flight whose goroutine starts after Close took its decision does nothing rather
	// than write into a closing pool, and a push recorded then starts no worker.
	running duty.Work
	// syncs is keyed on the source, project and repository both, not on the
	// project: Sync answers that source's row, and SyncProject needs one
	// result per repository. Two sources of one project cannot corrupt each
	// other without a mutex here, because every projection takes
	// lockProjectSources (`order by id for update`) and judges heldElsewhere
	// inside that lock.
	syncs singleflight.Group
	// pushes holds, for each source whose push worker runs and under its
	// syncKey, the pushes no import has covered yet (push.go). pushMu guards
	// it, and a push's record and a worker's decision to return are both taken
	// under it, so no push falls between a worker's last look and its exit.
	pushMu sync.Mutex
	pushes map[string]*pushedSource
	// ended is, for each source a call of Sync is running for, its newest
	// flight to have ended, on syncs' keys: what a caller that refused an
	// older flight takes when it began after the caller's call. Sync enters
	// its key on the way in and leaves it on the way out, so no entry
	// outlives the calls of its key.
	ended endedFlights

	// afterFlightTaken runs in Sync once a caller holds the flight it waits
	// on, joined or started; afterSyncRefusal once it has refused a flight
	// whose head lookup came before its call, before it looks again; and
	// afterCalledAt once it has stamped its call, before it looks for a
	// flight. Nothing in production sets any of them; the package's tests of
	// late refusers wait on the first rather than sleeping for their callers
	// to join, and hold a caller on the other two.
	afterFlightTaken func()
	afterSyncRefusal func()
	afterCalledAt    func()

	// afterFailureSuperseded runs in recordFailure each time it finds the source row superseded
	// (another write committed since this sync's load) and so drops the import failure it was
	// handed, whatever failed (a GitHub read, the model or the projection), answering
	// errSuperseded in its place. The flight then retries, and a retry that succeeds leaves that
	// failure on no row, in no event and in no caller's answer: this is the one place it is seen.
	// Nil, which every deployment leaves it, observes nothing. The package's test of two
	// processes syncing one source counts it, because a projection that failed under the other
	// process's sync, which the source row's lock is there to prevent, would otherwise pass as a
	// retry.
	afterFailureSuperseded func()

	// afterSourcesLocked runs in project each time lockProjectSources has returned without an
	// error, before the projection reads or writes anything else, and is handed the projection's
	// transaction, which then holds the row lock of every source of the project. Nil, which every
	// deployment leaves it, observes nothing. The package's test of two processes syncing one
	// source holds the first process here, with that lock held, and reads through the transaction
	// whether the second process queues behind it (storetest.LockWaiters), so the two projections
	// meet at the lock every time rather than by chance. The transaction is the hook's to read
	// only until it returns: the projection goes on with it then.
	afterSourcesLocked func(tx pgx.Tx)
}

// NewImporter wires the importer to the database, the GitHub App client (nil
// is the "no app credentials" state: every sync answers ErrNoAppKey), and the
// event broker.
func NewImporter(database *store.Store, github *githubapp.Client, broker *events.Broker) *Importer {
	owner, abandon := context.WithCancel(context.Background())
	return &Importer{
		store: database, github: github, events: broker, owner: owner, abandon: abandon,
		pushes: map[string]*pushedSource{},
	}
}

// Close ends the importer's flights and push workers and waits for them:
// architecture.Run is not among the waits shutdown takes (cmd/dispatch/shutdown.go
// waits background.Wait and waitIntakes, then waitUntilIdle and pool.Close), and
// a flight or a push worker runs on a context the caller's cancellation no
// longer reaches, so without this a sync still fetching when the process stops
// would write into a closing pool. It is safe to call twice, and on a nil
// importer.
func (i *Importer) Close() {
	if i == nil {
		return
	}
	i.abandon()
	i.running.Close()
}

func (i *Importer) HasApp() bool {
	return i != nil && i.github != nil
}

type EnabledSource struct {
	Project string
	Repo    string
}

// ListDue names the enabled architecture sources the leased pass imports, ordered by project and
// then by the source's id. While a process holds PushIntakeHold live, so a push of a source's
// branch reaches an importer, which imports the source at once (Pushed), that is every enabled
// source but one whose latest sync succeeded less than syncCover ago, whatever started it: the
// pass is the repair for a push that never reached the importer, and it reads such a source again
// once syncCover has passed. A successful sync writes succeeded_at in the statement that writes
// last_sync_at, so the two are equal while that sync is the latest; a failed import and a settings
// save write last_sync_at alone, and a push the importer dropped clears succeeded_at
// (readAtNextPass), so the pass reads such a source at its next pass. The hold is read in the same
// statement, by the database's clock, and whichever process the pass's lease is on: where no
// process holds it live -- no NATS, so no intake runs, or a holder that stopped and released it or
// died and let it lapse -- no push can reach an importer, and ListDue names every enabled source.
// A holder takes the hold before its NATS client connects and keeps it while the database answers
// (delivery.PushIntakeHold), so while its NATS is out of reach a covered source waits for
// syncCover, which bounds the lag.
func (i *Importer) ListDue(ctx context.Context) ([]EnabledSource, error) {
	rows, err := i.store.Pool.Query(ctx, `
		select project_key, repo from architecture_sources
		where enabled
		  and not coalesce(
		    succeeded_at = last_sync_at
		    and succeeded_at > now() - make_interval(secs => $1)
		    and exists (select 1 from duty_holds where name = $2 and expires_at > now()),
		    false)
		order by project_key, id
	`, syncCover.Seconds(), i.PushIntakeHold)
	if err != nil {
		return nil, fmt.Errorf("list the architecture sources due an import: %w", err)
	}
	defer rows.Close()
	var sources []EnabledSource
	for rows.Next() {
		var source EnabledSource
		if err := rows.Scan(&source.Project, &source.Repo); err != nil {
			return nil, fmt.Errorf("scan enabled architecture source: %w", err)
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate enabled architecture sources: %w", err)
	}
	return sources, nil
}

// SyncResult is one source's outcome of SyncProject: the row as Sync answered
// it and Sync's error. A failure that could not be recorded carries a zero
// Source.
type SyncResult struct {
	Source model.ArchitectureSource
	Err    error
}

// SyncProject imports every source of project, in id order, attempting each
// whatever an earlier one did, and answers each source's outcome in that
// order. A source deleted while the call runs is left out. A project with no
// source is ErrNoSource.
func (i *Importer) SyncProject(ctx context.Context, project string) ([]SyncResult, error) {
	rows, err := i.store.Pool.Query(ctx,
		`select repo from architecture_sources where project_key = $1 order by id`, project)
	if err != nil {
		return nil, fmt.Errorf("list architecture sources of %s: %w", project, err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list architecture sources of %s: %w", project, err)
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("%w for %s", ErrNoSource, project)
	}
	results := make([]SyncResult, 0, len(repos))
	for _, repo := range repos {
		source, err := i.Sync(ctx, project, repo)
		if errors.Is(err, ErrNoSource) {
			continue
		}
		results = append(results, SyncResult{Source: source, Err: err})
	}
	return results, nil
}

// Sync imports one source's architecture model — project's source from repo —
// at its branch's head, and replaces only that source's components.
//
// It returns the source row as it now stands plus, when the import failed, the
// failure itself: the row carries the same text in last_error, the source's
// previous projection and every other source's stay up (the spec's drift
// rule), and the caller decides how to answer. A missing source row is
// ErrNoSource with a zero row.
//
// A healthy source whose branch head is the recorded commit — or whose new
// head carries an unchanged architecture subtree — only refreshes the
// bookkeeping (last_sync_at, and the commit for the moved head) and, at a
// moved head, the version of the repository's CI checks map: no note fetch,
// no re-projection, no event, so a caller looping the sync route is bounded
// to the head lookup once the repository has a ci_check_map_heads row.
//
// Events follow state changes of the source, not ticks: `architecture.synced`
// when its imported model changes (or it is recovering from a failure),
// `architecture.sync_failed` when its error text first appears or changes. A
// steady source — same commit, or the same failure over and over — emits
// nothing.
//
// Writes are ordered by when their sync loaded the source row, not by commit
// date: the branch head is what is imported, so a force-push back to an older
// commit still imports. A sync whose write finds the row changed since its load
// (errSuperseded: another process's sync, or a settings save, committed first)
// starts again from the load inside the same deadline; each retry follows
// another committed write, and usually ends in the unchanged-head refresh.
//
// Callers of one source share one flight in this process: the first makes the
// GitHub calls and runs the retry chain, and the others read its answer, so a
// Refresh clicked twice over costs one fetch. A flight older than its caller
// does not serve it, though — the caller stamps the moment it asked and takes
// an answer only from a flight that issued its head lookup no earlier, so a
// person who pushes and then asks for a Refresh is never told the pre-push
// commit with a fresh last_sync_at. A caller that refused a flight and looks
// again after the next one has ended takes that one's answer rather than
// starting a third, so the callers that refused one flight make one more set
// of GitHub calls between them, however late each looks again. That answer is
// kept only while a call of the source runs (endedFlights).
func (i *Importer) Sync(ctx context.Context, project, repo string) (model.ArchitectureSource, error) {
	source, _, err := i.syncAfter(ctx, project, repo, time.Time{})
	return source, err
}

// syncAfter is Sync for a caller that asked at after, a moment no later than
// the call, and for Sync itself, which names the zero time: such a call is
// stamped as it is made, once its key is entered. It takes an answer only from
// a flight that issued its head lookup no earlier than that moment, and
// answers that flight's servedAt beside the row and the error. That moment is
// how fresh the answer is, and a push worker reads it to know which pushes the
// import covered: every push recorded no later than it (push.go). A push
// worker names the moment of the newest push it holds, which came before its
// key is entered. A flight fresh for that push that ended before the worker
// entered is recorded if a call of the key held the entry as it ended
// (endedFlights.record), and fresh hands it, or a newer one, to the worker if
// calls held the entry on until the worker entered. When no other call of the
// key ran across that window, such a flight may be recorded nowhere, and then
// the worker starts a flight of its own: one set of GitHub calls more, and
// never a push left uncovered. A zero time is answered only when ctx is done
// or the importer's process is stopping as syncAfter is called, or when ctx
// ends before the flight answers. A flight that Close cut short answers like
// any other flight: its own servedAt, beside the error that stopped it.
func (i *Importer) syncAfter(ctx context.Context, project, repo string, after time.Time) (model.ArchitectureSource, time.Time, error) {
	// A caller that has already hung up, and an importer whose process is
	// stopping, start no flight: the work would outlive both of them.
	if err := ctx.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	if err := i.owner.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	key := syncKey(project, repo)
	// The key is entered before Sync's call is stamped here, so a flight
	// that looks the head up after that stamp, and so is fresh for it, finds
	// the entry held open when it ends, whoever started it and whether its
	// starter is still there. A push worker's moment, after, came before
	// the entry, at its newest push (syncAfter).
	i.ended.enter(key)
	defer i.ended.leave(key)
	// calledAt is stamped once, before any join: what a flight has to be
	// newer than is the moment this caller asked, not the moment it last
	// looked.
	calledAt := after
	if calledAt.IsZero() {
		calledAt = time.Now()
	}
	if i.afterCalledAt != nil {
		i.afterCalledAt()
	}
	for {
		answered := i.syncs.DoChan(key, func() (any, error) {
			if ended := i.ended.fresh(key, calledAt); ended != nil {
				return ended, ended.err
			}
			flight, err := i.flight(ctx, project, repo)
			flight.err = err
			i.ended.record(key, flight)
			return flight, err
		})
		if i.afterFlightTaken != nil {
			i.afterFlightTaken()
		}
		select {
		case <-ctx.Done():
			return model.ArchitectureSource{}, time.Time{}, ctx.Err()
		case result := <-answered:
			flight := result.Val.(*syncFlight)
			// Not Before rather than After: two readings of the clock that
			// land on the same instant must end the loop, not spin it.
			if served := flight.servedAt(); !served.Before(calledAt) {
				events.ObserveCommittedID(ctx, flight.eventID)
				return flight.source, served, result.Err
			}
			// That flight looked the head up before this caller asked, so
			// its row may predate a push the caller already knows about: take
			// the next one. singleflight deletes the key before it sends a
			// result, and the flight records itself as its source's newest
			// ended one before that, so the flight joined or started now began
			// after calledAt.
			//
			// That flight may still answer with one older than this call.
			// When an older caller that refused a flight started it, it
			// hands back the newest ended flight that is fresh for that older
			// call, and this caller, which joined it, refuses that answer too
			// and goes round again. That round makes no GitHub call: the
			// flight it joined answered from the record. The loop still ends.
			// A flight this caller starts answers only with a flight fresh
			// for this call, or makes its own head lookup after it. Only a
			// caller older than this one can hand it an answer it refuses:
			// a call of Sync made before this call's moment, or a push
			// worker's round whose newest push was recorded before that
			// moment, which may enter the key after this call did. Those
			// callers are finitely many: such calls and such pushes are, and
			// each round covers its newest push or ends its worker
			// (coverPushes). Each of them ends by the same argument, the
			// oldest first.
			if i.afterSyncRefusal != nil {
				i.afterSyncRefusal()
			}
		}
	}
}

// touch is the unchanged-model short-circuit's only write: last_sync_at and
// succeeded_at (and the moved head's commit), guarded by the repo/branch/state
// and the row version the sync began from, so neither a concurrent PUT nor
// another sync that recorded since is overstamped. No event either way. The CI
// checks map version the sync takes, if any, and the head row that names it are
// written in the same transaction, under the row lock that update takes.
func (i *Importer) touch(ctx context.Context, source loadedSource, commit string, mapWrite *ciChecksMapWrite) (model.ArchitectureSource, error) {
	var updated model.ArchitectureSource
	var mapMoved, mapAdded bool
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		var err error
		updated, err = ScanSource(tx.QueryRow(ctx, `
			update architecture_sources
			set last_sync_at = now(), last_commit = $5, succeeded_at = now()
			where project_key = $1 and id = $2 and repo = $3 and branch = $4 and last_error is null
			  and xmin::text = $6
			returning `+SourceColumns, source.Project, source.ID, source.Repo, source.Branch, commit, source.version))
		if err != nil {
			return err
		}
		mapMoved, mapAdded, err = writeCIChecksMap(ctx, tx, mapWrite)
		return err
	})
	if err == nil {
		logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
		return updated, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture sync freshness: %w", err)
	}
	updated, err = i.reloadSource(ctx, source.ArchitectureSource)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if updated.Repo == source.Repo && updated.Branch == source.Branch {
		return updated, errSuperseded
	}
	return updated, errSourceMoved
}

// ciChecksMapHeadBlob is the blob id of the version of the CI checks map that the head row of the
// repository key repo names (ci_check_map_heads), empty for the version of a commit that held no
// file, and nil where the repository has no head row.
func (i *Importer) ciChecksMapHeadBlob(ctx context.Context, repo string) (*string, error) {
	var blobSHA string
	err := i.store.Pool.QueryRow(ctx, `
		select m.blob_sha
		from ci_check_map_heads h
		join ci_check_maps m on m.id = h.map_id
		where h.repo = $1
	`, repo).Scan(&blobSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the head CI checks map of %s: %w", repo, err)
	}
	return &blobSHA, nil
}

// storedCIChecksMap is the version of the CI checks map of the repository key repo whose blob id
// is blob, as ci_check_maps holds it, for a sync at commit to name in the head row; nil where the
// table holds no such version. A row the importer stored is one cichecks.Parse took, so one that
// does not decode is a failed read of Dispatch's own database.
func (i *Importer) storedCIChecksMap(ctx context.Context, repo, commit, blob string) (*ciChecksMapWrite, error) {
	var (
		id                       int64
		appID                    *int64
		apps, entries, workflows []byte
	)
	err := i.store.Pool.QueryRow(ctx, `
		select id, app_id, apps, entries, workflows from ci_check_maps where repo = $1 and blob_sha = $2
	`, repo, blob).Scan(&id, &appID, &apps, &entries, &workflows)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the CI checks map of %s at blob %q: %w", repo, blob, err)
	}
	parsed, err := cichecks.Decode(appID, apps, entries, workflows)
	if err != nil {
		return nil, fmt.Errorf("the CI checks map of %s at blob %q: %w", repo, blob, err)
	}
	return &ciChecksMapWrite{id: id, repo: repo, commitSHA: commit, blobSHA: blob, parsed: parsed}, nil
}

// writeCIChecksMap writes write, where it is not nil, in tx: it stores its version as a new row
// of ci_check_maps where write holds no row's id (insertCIChecksMap, added), and points its
// repository's head row at that version where the row names another one or there is none
// (moved). A head row that names the version already moves nothing.
func writeCIChecksMap(ctx context.Context, tx pgx.Tx, write *ciChecksMapWrite) (moved, added bool, err error) {
	if write == nil {
		return false, false, nil
	}
	mapID := write.id
	if mapID == 0 {
		if mapID, added, err = insertCIChecksMap(ctx, tx, write); err != nil {
			return false, false, err
		}
	}
	tag, err := tx.Exec(ctx, `
		insert into ci_check_map_heads (repo, map_id, commit_sha)
		values ($1, $2, $3)
		on conflict (repo) do update
		set map_id = excluded.map_id, commit_sha = excluded.commit_sha, updated_at = now()
		where ci_check_map_heads.map_id is distinct from excluded.map_id
	`, write.repo, mapID, write.commitSHA)
	if err != nil {
		return false, false, fmt.Errorf("point the CI checks map head of %s at %s: %w", write.repo, write.commitSHA, err)
	}
	return tag.RowsAffected() > 0, added, nil
}

// insertCIChecksMap stores write's version as a new row of ci_check_maps in tx, and answers the
// row's id and whether this insert added it: a version of the same repository and blob id that
// another sync stored first adds no row, and its id is that row's.
func insertCIChecksMap(ctx context.Context, tx pgx.Tx, write *ciChecksMapWrite) (int64, bool, error) {
	appsJSON, err := json.Marshal(write.parsed.Apps)
	if err != nil {
		return 0, false, fmt.Errorf("encode CI checks map apps: %w", err)
	}
	entriesJSON, err := json.Marshal(write.parsed.Checks)
	if err != nil {
		return 0, false, fmt.Errorf("encode CI checks map entries: %w", err)
	}
	workflowsJSON, err := json.Marshal(write.parsed.Workflows)
	if err != nil {
		return 0, false, fmt.Errorf("encode CI checks map workflows: %w", err)
	}
	var id int64
	err = tx.QueryRow(ctx, `
		insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, blob_sha) do nothing
		returning id
	`, write.repo, write.commitSHA, write.blobSHA, write.parsed.AppID, appsJSON, entriesJSON, workflowsJSON).Scan(&id)
	added := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			select id from ci_check_maps where repo = $1 and blob_sha = $2
		`, write.repo, write.blobSHA).Scan(&id)
	}
	if err != nil {
		return 0, false, fmt.Errorf("record the CI checks map of %s at %s: %w", write.repo, write.commitSHA, err)
	}
	return id, added, nil
}

// logStoredCIChecksMap logs write once its transaction committed it, where the repository's head
// row moved to its version (moved): the repository, the commit, the count of old names and
// whether the version is a row the write added (added). A write that moved no head row logs
// nothing.
func logStoredCIChecksMap(write *ciChecksMapWrite, moved, added bool) {
	if !moved {
		return
	}
	slog.Info(ciChecksImportedMessage,
		"repo", write.repo,
		"commit", write.commitSHA,
		"old_names", len(write.parsed.Checks),
		"new", added,
	)
}

func (i *Importer) loadSourceByRepo(ctx context.Context, project, repo string) (loadedSource, error) {
	var source loadedSource
	var err error
	source.ArchitectureSource, err = scanOneSource(i.store.Pool.QueryRow(ctx,
		`select `+SourceColumns+`, xmin::text from architecture_sources where project_key = $1 and repo = $2`, project, repo),
		project+" from "+repo, &source.version)
	return source, err
}

func (i *Importer) reloadSource(ctx context.Context, source model.ArchitectureSource) (model.ArchitectureSource, error) {
	return scanOneSource(i.store.Pool.QueryRow(ctx,
		`select `+SourceColumns+` from architecture_sources where project_key = $1 and id = $2`, source.Project, source.ID),
		source.Project)
}

func scanOneSource(row pgx.Row, name string, extra ...any) (model.ArchitectureSource, error) {
	source, err := scanSource(row, extra...)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ArchitectureSource{}, fmt.Errorf("%w for %s", ErrNoSource, name)
		}
		return model.ArchitectureSource{}, fmt.Errorf("read architecture source: %w", err)
	}
	return source, nil
}

// resolve splits the stored repository and resolves the installation token
// (the stored id is a cache: PR A's contract). A re-resolved installation is
// recorded only on the row as the sync loaded it, and the sync then carries
// that write's version as its own; a row written by anything else since the
// load is left alone, and the sync's own write finds it superseded and starts
// again from the load, which resolves again.
func (i *Importer) resolve(ctx context.Context, source *loadedSource) (owner, name, token string, err error) {
	// The stored `owner/name` is held to the names GitHub allows before its halves go into any
	// GitHub path (refs.SplitGitHubRepo), and refused with an error naming it otherwise. The
	// route that saves a source holds it to that rule already (api's parseSourceRepo); this keeps
	// a row stored before that, or by direct SQL, from ever reaching GitHub.
	owner, name, err = refs.SplitGitHubRepo(source.Repo)
	if err != nil {
		return "", "", "", err
	}
	installation, err := i.github.Installation(ctx, owner, name)
	if err != nil {
		return "", "", "", err
	}
	if installation.ID != source.InstallationID {
		var version string
		err := i.inTransaction(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				update architecture_sources set installation_id = $3
				where project_key = $1 and id = $2 and xmin::text = $4
				returning xmin::text`,
				source.Project, source.ID, installation.ID, source.version).Scan(&version)
		})
		switch {
		case err == nil:
			source.version = version
		case !errors.Is(err, pgx.ErrNoRows):
			return "", "", "", fmt.Errorf("record re-resolved installation: %w", err)
		}
		source.InstallationID = installation.ID
	}
	token, err = i.github.Token(ctx, installation.ID)
	if err != nil {
		return "", "", "", err
	}
	return owner, name, token, nil
}

// inTransaction runs write in a transaction of its own and commits it. Every write the importer
// makes is one, never a bare pool statement, so a Refresh a person keyed under an Idempotency-Key
// marks its key committed with the write itself (the commit step the pool's transactions take,
// store.WithBeforeCommit).
func (i *Importer) inTransaction(ctx context.Context, write func(pgx.Tx) error) error {
	tx, err := i.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockSourceRow opens a writing transaction the cross-process way: it takes
// the source's own row lock (`for update`), so two server processes recording
// on one source serialize on the row, and re-reads repo/branch and the row
// version under the lock. moved reports that the source changed since this
// sync's fetch began — the caller must abort without writing, because its
// data describes the old configuration.
func lockSourceRow(ctx context.Context, tx pgx.Tx, source loadedSource) (locked lockedSource, moved bool, err error) {
	var repo, branch string
	if err := tx.QueryRow(ctx, `
		select repo, branch, last_commit, last_error, xmin::text <> $3
		from architecture_sources where project_key = $1 and id = $2 for update`,
		source.Project, source.ID, source.version).Scan(&repo, &branch, &locked.lastCommit, &locked.lastError, &locked.superseded); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return lockedSource{}, true, nil
		}
		return lockedSource{}, false, fmt.Errorf("lock architecture source: %w", err)
	}
	return locked, repo != source.Repo || branch != source.Branch, nil
}

// lockProjectSources takes the row lock of every source of the source's
// project, in id order, so two server processes projecting any two sources of
// one project serialize instead of deadlocking inside delete+reinsert or both
// claiming one component id: the second sees the first's components once it
// holds the locks. It answers what lockSourceRow answers for the source
// itself, plus every source's repository by id, which names who holds a
// colliding id. recordFailure takes only its own row's lock, and a lock taken
// here is never waited for while holding another order, so no cycle forms.
func lockProjectSources(ctx context.Context, tx pgx.Tx, source loadedSource) (locked lockedSource, repos map[int64]string, moved bool, err error) {
	rows, err := tx.Query(ctx, `
		select id, repo, branch, last_commit, last_error, xmin::text <> $2
		from architecture_sources where project_key = $1 order by id for update`,
		source.Project, source.version)
	if err != nil {
		return lockedSource{}, nil, false, fmt.Errorf("lock architecture sources: %w", err)
	}
	defer rows.Close()
	repos = map[int64]string{}
	found := false
	for rows.Next() {
		var id int64
		var repo, branch string
		var state lockedSource
		if err := rows.Scan(&id, &repo, &branch, &state.lastCommit, &state.lastError, &state.superseded); err != nil {
			return lockedSource{}, nil, false, fmt.Errorf("lock architecture sources: %w", err)
		}
		repos[id] = repo
		if id == source.ID {
			found = true
			locked = state
			moved = repo != source.Repo || branch != source.Branch
		}
	}
	if err := rows.Err(); err != nil {
		return lockedSource{}, nil, false, fmt.Errorf("lock architecture sources: %w", err)
	}
	return locked, repos, moved || !found, nil
}

// lockedSource is the sync state read under the row lock. The state-change
// decision (emit an event or not) is made from it, never from the row loaded
// before the fetch: another process may have recorded this very commit or
// this very failure in between, and the second writer must then stay silent.
// superseded is the row's version (xmin) no longer being the one the sync
// loaded: every write of the row, by any build, changes it, while this `for
// update` lock does not, so any write committed since the load changed it, and
// the caller aborts with errSuperseded rather than record what it read before
// that write.
type lockedSource struct {
	lastCommit *string
	lastError  *string
	superseded bool
}

func (i *Importer) abortMoved(ctx context.Context, tx pgx.Tx, source model.ArchitectureSource) (model.ArchitectureSource, error) {
	_ = tx.Rollback(ctx)
	updated, err := i.reloadSource(ctx, source)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	return updated, errSourceMoved
}

// heldElsewhere names each id of parsed that another source of the project
// currently projects, with that source's repository: component ids are
// project-wide, so such an import fails for the importing source alone and the
// source holding the id keeps it.
func heldElsewhere(ctx context.Context, tx pgx.Tx, source model.ArchitectureSource, repos map[int64]string, parsed notes.Model) error {
	ids := make([]string, 0, len(parsed.Components))
	for _, component := range parsed.Components {
		ids = append(ids, component.ID)
	}
	rows, err := tx.Query(ctx, `
		select id, source_id from components
		where project_key = $1 and source_id <> $2 and id = any($3)
		order by id
	`, source.Project, source.ID, ids)
	if err != nil {
		return fmt.Errorf("read the components of the project's other sources: %w", err)
	}
	defer rows.Close()
	var problems []error
	for rows.Next() {
		var id string
		var holder int64
		if err := rows.Scan(&id, &holder); err != nil {
			return fmt.Errorf("read the components of the project's other sources: %w", err)
		}
		problems = append(problems, fmt.Errorf("component id %q is already a component of %s from %s", id, source.Project, repos[holder]))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the components of the project's other sources: %w", err)
	}
	return errors.Join(problems...)
}

// project writes the snapshot, replaces the source's own components and their
// dependency edges, records when each was made and last changed, updates the
// source row, and writes the CI checks map version the sync takes, if any, with
// the head row that names it — one transaction, so a reader never sees a
// half-projected model. Every other source's components stay. The snapshot
// keeps each file as committed; the components' rows, their digests and their
// display trees all take the prose with its lone carriage returns read as line
// feeds (proseLineFeeds).
func (i *Importer) project(
	ctx context.Context,
	source loadedSource,
	commit string,
	treeSHA string,
	files map[string][]byte,
	parsed notes.Model,
	mapWrite *ciChecksMapWrite,
	flight *syncFlight,
) (model.ArchitectureSource, error) {
	parsed.Components = proseLineFeeds(parsed.Components)
	encoded, err := json.Marshal(snapshotFiles(files))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("encode architecture snapshot: %w", err)
	}
	tx, err := i.store.Pool.Begin(ctx)
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("begin architecture import: %w", err)
	}
	defer tx.Rollback(ctx)
	locked, repos, moved, err := lockProjectSources(ctx, tx, source)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if i.afterSourcesLocked != nil {
		i.afterSourcesLocked(tx)
	}
	if moved {
		return i.abortMoved(ctx, tx, source.ArchitectureSource)
	}
	if locked.superseded {
		// Another write committed since this sync's load, from a later read of the branch.
		return model.ArchitectureSource{}, errSuperseded
	}
	if err := heldElsewhere(ctx, tx, source.ArchitectureSource, repos, parsed); err != nil {
		return model.ArchitectureSource{}, err
	}

	// The snapshot is immutable per commit: a re-import of the same commit
	// (the duplicate key) keeps the stored files and reuses the row, so the
	// only visible effect is a refreshed last_sync_at.
	var snapshotID int64
	err = tx.QueryRow(ctx, `
		insert into architecture_snapshots (project_key, commit, files)
		values ($1, $2, $3)
		on conflict (project_key, commit) do nothing
		returning id
	`, source.Project, commit, encoded).Scan(&snapshotID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx,
			`select id from architecture_snapshots where project_key = $1 and commit = $2`,
			source.Project, commit).Scan(&snapshotID)
	}
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture snapshot: %w", err)
	}

	if _, err := tx.Exec(ctx, `delete from components where project_key = $1 and source_id = $2`, source.Project, source.ID); err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("retire previous components: %w", err)
	}
	// Both projections travel as one batch per table: the per-row INSERTs are unchanged, so
	// a failure still names the component or edge that caused it.
	components := &pgx.Batch{}
	for _, component := range parsed.Components {
		var parent *string
		if component.Parent != "" {
			parent = &component.Parent
		}
		paths := component.Paths
		if paths == nil {
			paths = []string{}
		}
		components.Queue(`
			insert into components (project_key, id, title, prose, parent, external, paths, snapshot_id, source_id)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		`, source.Project, component.ID, component.Title, component.Prose, parent, component.External, paths, snapshotID, source.ID)
	}
	if err := execBatch(ctx, tx, components, func(index int) string {
		return "project component " + parsed.Components[index].ID
	}); err != nil {
		return model.ArchitectureSource{}, err
	}
	dependencies := &pgx.Batch{}
	var edges [][2]string
	for _, component := range parsed.Components {
		for _, dependency := range component.DependsOn {
			dependencies.Queue(`
				insert into component_depends (project_key, from_id, to_id)
				values ($1, $2, $3)
				on conflict do nothing
			`, source.Project, component.ID, dependency)
			edges = append(edges, [2]string{component.ID, dependency})
		}
	}
	if err := execBatch(ctx, tx, dependencies, func(index int) string {
		return "project dependency " + edges[index][0] + " -> " + edges[index][1]
	}); err != nil {
		return model.ArchitectureSource{}, err
	}
	if err := recordComponentFacts(ctx, tx, source.Project, parsed); err != nil {
		return model.ArchitectureSource{}, err
	}

	updated, err := ScanSource(tx.QueryRow(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_commit = $3, last_error = null, last_tree_sha = $4, succeeded_at = now()
		where project_key = $1 and id = $2
		returning `+SourceColumns, source.Project, source.ID, commit, treeSHA))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture sync: %w", err)
	}
	mapMoved, mapAdded, err := writeCIChecksMap(ctx, tx, mapWrite)
	if err != nil {
		return model.ArchitectureSource{}, err
	}

	// State change of this source only: a new commit, or the source recovering
	// from a recorded failure, judged from its row as it was under the lock. A
	// same-commit re-import of a healthy source is silent — including the
	// second of two processes that both fetched the same head.
	changed := locked.lastCommit == nil || *locked.lastCommit != commit || locked.lastError != nil
	var event model.Event
	if changed {
		event, err = i.events.Append(ctx, tx, model.Event{
			ProjectKey: &source.Project,
			Type:       "architecture.synced",
			Actor:      SystemActor,
			Payload: map[string]any{
				"repo": source.Repo, "branch": source.Branch, "commit": commit, "components": len(parsed.Components),
			},
		})
		if err != nil {
			return model.ArchitectureSource{}, fmt.Errorf("append architecture.synced: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("commit architecture import: %w", err)
	}
	logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
	if changed {
		i.events.Publish(event)
		flight.eventID = event.ID
	}
	i.storeComponentTrees(ctx, source.Project, parsed)
	return updated, nil
}

// storeComponentTrees stores the display tree of every component's prose, now that the import's
// own transaction has committed: a component's prose is a stored text a reader is shown
// (api's component reads), so its tree is stored where it is written, as a comment's body is.
// It runs after the commit rather than inside the import's transaction, because a tree that
// cannot be stored must not fail an import, and because the import holds the project's source
// rows locked until it commits: a connection taken for this while it held them would be a second
// one of the pool taken under a lock (poolguard.ErrNestedAcquire).
//
// A failure is logged with the project it was for and changes nothing: a read of a component
// whose tree is missing reads its prose, as it did before there was a table. The store is
// texttrees.StoreFor, the one policy every path that writes a stored text keeps, so an importer
// whose caller still holds a pooled connection stores nothing rather than being refused one.
func (i *Importer) storeComponentTrees(ctx context.Context, project string, parsed notes.Model) {
	if i.store == nil || len(parsed.Components) == 0 {
		return
	}
	prose := make([]string, 0, len(parsed.Components))
	for _, component := range parsed.Components {
		prose = append(prose, component.Prose)
	}
	if err := texttrees.StoreFor(ctx, i.store, pmdoc.DisplayLatest, prose...); err != nil {
		slog.Warn("dispatch: store architecture component display trees failed", "project", project, "error", err)
	}
}

// proseLineFeeds is components with each prose's lone carriage returns written as line feeds
// (pmdoc.LoneCRLineFeeds): components itself where no prose holds one, and otherwise a copy made
// once, as only prose changes, so the caller's model stays as notes.Parse read it.
func proseLineFeeds(components []notes.Component) []notes.Component {
	out, copied := components, false
	for index := range components {
		prose := pmdoc.LoneCRLineFeeds(components[index].Prose)
		if prose == components[index].Prose {
			continue
		}
		if !copied {
			out, copied = slices.Clone(components), true
		}
		out[index].Prose = prose
	}
	return out
}

// recordComponentFacts records, in the import's transaction, when each component of parsed was
// made and last changed (component_facts), judged by its digest (componentDigest). A component with
// no row is made now. A row with a null digest is a component stored before its times were
// recorded: it gains the digest and keeps its unrecorded times. A row whose digest differs is
// changed now. A row with the same digest stays as it is. Then every row of the project whose
// component no source projects any more is deleted (DeleteOrphanComponentFacts), so a component
// retired and imported again later is made again.
func recordComponentFacts(ctx context.Context, tx pgx.Tx, project string, parsed notes.Model) error {
	facts := &pgx.Batch{}
	for _, component := range parsed.Components {
		facts.Queue(`
			insert into component_facts (project_key, id, made_at, changed_at, digest)
			values ($1, $2, now(), now(), $3)
			on conflict (project_key, id) do update
			set digest = excluded.digest,
			    changed_at = case when component_facts.digest is null then component_facts.changed_at else excluded.changed_at end
			where component_facts.digest is distinct from excluded.digest
		`, project, component.ID, componentDigest(component))
	}
	if err := execBatch(ctx, tx, facts, func(index int) string {
		return "record the facts of component " + parsed.Components[index].ID
	}); err != nil {
		return err
	}
	return DeleteOrphanComponentFacts(ctx, tx, project)
}

func DeleteOrphanComponentFacts(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, `
		delete from component_facts f
		where f.project_key = $1
		  and not exists (select 1 from components c where c.project_key = f.project_key and c.id = f.id)
	`, project); err != nil {
		return fmt.Errorf("delete the facts of retired components: %w", err)
	}
	return nil
}

// componentDigest is the hex SHA-256 of a canonical JSON of the component's own fields: title,
// prose, parent, external, paths in the model's order, and depends_on sorted. An absent list and
// an empty one digest alike.
func componentDigest(component notes.Component) string {
	paths := component.Paths
	if paths == nil {
		paths = []string{}
	}
	dependsOn := append([]string{}, component.DependsOn...)
	slices.Sort(dependsOn)
	// Marshal cannot fail on strings, a bool and string slices.
	encoded, _ := json.Marshal(struct {
		Title     string   `json:"title"`
		Prose     string   `json:"prose"`
		Parent    string   `json:"parent"`
		External  bool     `json:"external"`
		Paths     []string `json:"paths"`
		DependsOn []string `json:"depends_on"`
	}{component.Title, component.Prose, component.Parent, component.External, paths, dependsOn})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func execBatch(ctx context.Context, tx pgx.Tx, batch *pgx.Batch, label func(index int) string) error {
	if batch.Len() == 0 {
		return nil
	}
	results := tx.SendBatch(ctx, batch)
	for index := range batch.Len() {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("%s: %w", label(index), err)
		}
	}
	return results.Close()
}

// recordFailure keeps the previous projection and records why this import did
// not replace it, capped so a pathological model cannot store tens of
// kilobytes per event, and writes the CI checks map version the sync takes, if
// any, with the head row that names it, in the same transaction. The event fires
// only when the error text first appears or changes, so a source that has been
// broken for a day emits one event, not one every five minutes.
func (i *Importer) recordFailure(ctx context.Context, source loadedSource, failure error, mapWrite *ciChecksMapWrite, flight *syncFlight) (model.ArchitectureSource, error) {
	message := capFailureMessage(failure)
	tx, err := i.store.Pool.Begin(ctx)
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("begin architecture failure record: %w", err)
	}
	defer tx.Rollback(ctx)
	locked, moved, err := lockSourceRow(ctx, tx, source)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if moved {
		// The failure describes a configuration that no longer exists.
		return i.abortMoved(ctx, tx, source.ArchitectureSource)
	}
	if locked.superseded {
		// Another write committed since this sync's load: a failure met before it is stale.
		if i.afterFailureSuperseded != nil {
			i.afterFailureSuperseded()
		}
		return model.ArchitectureSource{}, errSuperseded
	}

	updated, err := ScanSource(tx.QueryRow(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_error = $3
		where project_key = $1 and id = $2
		returning `+SourceColumns, source.Project, source.ID, message))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture sync failure: %w", err)
	}
	mapMoved, mapAdded, err := writeCIChecksMap(ctx, tx, mapWrite)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	changed := locked.lastError == nil || *locked.lastError != message
	var event model.Event
	if changed {
		event, err = i.events.Append(ctx, tx, model.Event{
			ProjectKey: &source.Project,
			Type:       "architecture.sync_failed",
			Actor:      SystemActor,
			Payload:    map[string]any{"repo": source.Repo, "branch": source.Branch, "error": message},
		})
		if err != nil {
			return model.ArchitectureSource{}, fmt.Errorf("append architecture.sync_failed: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("commit architecture failure record: %w", err)
	}
	logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
	if changed {
		i.events.Publish(event)
		flight.eventID = event.ID
	}
	return updated, nil
}

// maxFailureMessage bounds what one failure writes: last_error, the
// sync_failed payload (and its event frame), and thus the Settings row all
// carry the same text, so a model with thousands of problems records the
// first ones and a count of the rest.
const maxFailureMessage = 4 << 10

func capFailureMessage(failure error) string {
	message := text.StorableReplacement(failure.Error())
	if len(message) <= maxFailureMessage {
		return message
	}
	lines := strings.Split(message, "\n")
	// Room for the "… and K more problems" suffix.
	budget := maxFailureMessage - 64
	kept, used := 0, 0
	for _, line := range lines {
		if used+len(line)+1 > budget {
			break
		}
		used += len(line) + 1
		kept++
	}
	if kept == 0 {
		// One enormous problem: cut it at the budget, on a rune boundary so
		// the text column stays valid UTF-8.
		cut := lines[0][:budget]
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		return fmt.Sprintf("%s… (truncated) and %d more problems", cut, len(lines)-1)
	}
	return fmt.Sprintf("%s\n… and %d more problems", strings.Join(lines[:kept], "\n"), len(lines)-kept)
}

// IsAccessFailure reports whether a sync failure is credential- or
// configuration-shaped: something a human fixes in GitHub or Settings, rather
// than an upstream outage or a malformed model.
func IsAccessFailure(err error) bool {
	return errors.Is(err, githubapp.ErrNoAppKey) ||
		errors.Is(err, githubapp.ErrNoInstallation) ||
		errors.Is(err, githubapp.ErrNoContentsRead) ||
		errors.Is(err, githubapp.ErrNoBranch)
}

func snapshotFiles(files map[string][]byte) map[string]string {
	stored := make(map[string]string, len(files))
	for name, content := range files {
		stored[name] = string(content)
	}
	return stored
}

func ScanSource(row pgx.Row) (model.ArchitectureSource, error) {
	return scanSource(row)
}

func scanSource(row pgx.Row, extra ...any) (model.ArchitectureSource, error) {
	var source model.ArchitectureSource
	var createdBy []byte
	if err := row.Scan(append([]any{
		&source.Project, &source.ID, &source.Repo, &source.Branch, &source.Enabled, &source.InstallationID,
		&createdBy, &source.CreatedAt, &source.LastSyncAt, &source.LastCommit, &source.LastError,
		&source.LastTreeSha, &source.Components,
	}, extra...)...); err != nil {
		return model.ArchitectureSource{}, err
	}
	if err := json.Unmarshal(createdBy, &source.CreatedBy); err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("decode architecture source author: %w", err)
	}
	return source, nil
}
