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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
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
)

var ErrNoSource = errors.New("no architecture source configured")

var SystemActor = model.Actor{Kind: "system", ID: "architecture-importer"}

const SourceColumns = `project_key, id, repo, branch, enabled, installation_id, created_by, created_at, last_sync_at, last_commit, last_error, last_tree_sha,
	(select count(*) from components where components.project_key = architecture_sources.project_key and components.source_id = architecture_sources.id)`

const syncTimeout = 2 * time.Minute

var errSourceMoved = errors.New("the architecture source changed during the sync; nothing was recorded")

type loadedSource struct {
	model.ArchitectureSource
	edgesWithoutKind bool
	failedTree       *string
	failedKind       string
	// kept holds the listings and blobs that reads GitHub stopped answering got (read_parts), and
	// granted says a grant marked the source since its last read covered one (grant_owed_at).
	kept    *readParts
	granted bool
}

func answerReceiptColumns(claimedMarks string) string {
	return fmt.Sprintf(`answered_at = now(), answered_marks = %[1]s,
		grant_owed_at = case when grant_owed_at <= read_claim_until - make_interval(secs => %[2]d) then null else grant_owed_at end`,
		claimedMarks, int(claimFor.Seconds()))
}

// answerColumns ends a read GitHub answered: it gives back the claim, ends the backoff, stamps
// answered_at and answered_marks (the marks the read's claim read, which a person's sync compares
// its own mark with), and clears the owed read unless an event marked the source again after the
// read counted its marks, just before it asked GitHub for the branch head (readMarks). An answer
// also drops the parts kept for a retry (readParts): the next read starts from the head again.
func answerColumns(claimedMarks string) string {
	return `read_claim = null, read_claim_until = null, read_failures = 0, read_retry_at = null, read_parts = null,
		read_owed_at = case when read_marks = ` + claimedMarks + ` then null else read_owed_at end, ` +
		answerReceiptColumns(claimedMarks)
}

func succeededAtColumn(claimedMarks, value string) string {
	return `succeeded_at = case when read_marks = ` + claimedMarks + ` then ` + value + ` else succeeded_at end`
}

// completionColumns keeps the source owed when the read has something left to retry. Main waits
// an hour after a successful notes import. A metadata retry does the same unless a newer mark
// made the source due at another time.
func (claim *readClaim) completionColumns(source loadedSource, marks string, args []any, notesAnswered bool) (string, []any, error) {
	if notesAnswered && !claim.retryMap {
		return answerColumns(marks), args, nil
	}
	kept, err := source.kept.stored()
	if err != nil {
		return "", nil, err
	}
	args = append(args, kept)
	retry := retryAfter
	failures := "read_failures + 1"
	if notesAnswered {
		retry = `case when read_marks = ` + marks + ` then now() + interval '1 hour' else read_retry_at end`
		failures = "0"
	}
	columns := fmt.Sprintf(`read_claim = null, read_claim_until = null, read_failures = %s,
		read_parts = $%d::jsonb || jsonb_build_object('synced_at', now()), read_retry_at = %s`, failures, len(args), retry)
	if notesAnswered {
		columns += ", " + answerReceiptColumns(marks)
	}
	return columns, args, nil
}

type Importer struct {
	store  *store.Store
	github *githubapp.Client
	events *events.Broker

	GitHubReads githubreads.Recorder

	PassLog *slog.Logger

	Clock clock.Clock

	// PushIntakeHold names the duty hold the delivery intake keeps while it receives the pushes
	// that mark sources (delivery.PushIntakeHold()). markStale leaves out a source whose last read
	// refused its notes only while that hold is live, as the release before's pass does: with no
	// live hold (no NATS client, or an intake that stopped) no push marks the source, so the daily
	// mark reads it once its last answer is a day old. An empty name names no hold.
	PushIntakeHold string

	refusedMaps sync.Map

	defaultBranchesMu sync.Mutex
	defaultBranches   map[string]*defaultBranchState

	owner     context.Context
	abandon   context.CancelFunc
	running   duty.Work
	syncs     singleflight.Group
	ended     endedFlights
	drainMu   sync.Mutex
	draining  int
	wakeAgain bool

	keptMu sync.Mutex
	kept   map[string]time.Time

	build string

	importerHooks
}

func NewImporter(database *store.Store, github *githubapp.Client, broker *events.Broker) *Importer {
	owner, abandon := context.WithCancel(context.Background())
	return &Importer{store: database, github: github, events: broker, owner: owner, abandon: abandon}
}

func (i *Importer) Close() {
	if i == nil {
		return
	}
	i.abandon()
	i.running.Close()
}

// Idle reports whether the importer has no running read.
func (i *Importer) Idle() bool {
	return i == nil || i.running.IsIdle()
}

// Wait returns once no read runs: none a wake started and no sync a caller waits on. Work that
// begins while it waits is waited for too.
func (i *Importer) Wait() {
	if i == nil {
		return
	}
	i.running.Wait()
}

// ServesBuild names the commit this process serves. A failure of the notes that a process of
// another build recorded is not this build's to repeat, since its parser or limits can differ, so
// the next sync of the source, at a push or a person's sync, reads that tree again. An unstamped
// build names "" (or never calls it), which is one build with every other unstamped process and
// not with a stamped one.
func (i *Importer) ServesBuild(commit string) *Importer {
	i.build = commit
	return i
}

func (i *Importer) HasApp() bool {
	return i != nil && i.github != nil
}

const currentFailure = `failed_tree_at = last_sync_at`

type SyncResult struct {
	Source model.ArchitectureSource
	Err    error
}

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
	ctx = store.WithBackgroundPass(ctx)
	for _, repo := range repos {
		source, err := i.Sync(ctx, project, repo)
		if errors.Is(err, ErrNoSource) {
			continue
		}
		results = append(results, SyncResult{Source: source, Err: err})
	}
	return results, nil
}

func (i *Importer) Sync(ctx context.Context, project, repo string) (model.ArchitectureSource, error) {
	source, _, err := i.syncAfter(ctx, project, repo, time.Time{})
	return source, err
}

func (i *Importer) syncAfter(ctx context.Context, project, repo string, after time.Time) (model.ArchitectureSource, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	if err := i.owner.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	ctx, cancel := clock.Real().WithTimeout(ctx, syncTimeout)
	defer cancel()
	key := syncKey(project, repo)
	i.ended.enter(key)
	defer i.ended.leave(key)
	calledAt := after
	if calledAt.IsZero() {
		calledAt = time.Now()
	}
	i.runAfterCalledAt()
	for {
		if read := i.ended.backgroundFor(key); read != nil {
			i.runAfterFlightTaken()
			select {
			case <-ctx.Done():
				return model.ArchitectureSource{}, time.Time{}, ctx.Err()
			case <-read.done:
				if flight := read.result; flight != nil && !flight.servedAt().Before(calledAt) {
					return i.answerFlight(ctx, flight, true)
				}
			}
			continue
		}
		started := false
		answered := i.syncs.DoChan(key, func() (any, error) {
			if ended := i.ended.fresh(key, calledAt); ended != nil {
				return ended, ended.err
			}
			started = true
			flight, err := i.flight(ctx, project, repo, nil)
			flight.err = err
			if !refusedAtCommit(err) {
				i.ended.record(key, flight)
			}
			return flight, err
		})
		i.runAfterFlightTaken()
		select {
		case <-ctx.Done():
			return model.ArchitectureSource{}, time.Time{}, ctx.Err()
		case result := <-answered:
			flight := result.Val.(*syncFlight)
			ownAnswer := started || !refusedAtCommit(result.Err)
			if ownAnswer && !flight.servedAt().Before(calledAt) {
				return i.answerFlight(ctx, flight, !started)
			}
			i.runAfterSyncRefusal()
		}
	}
}

// A caller that uses another read's answer still has to pass its own Legion fence.
func (i *Importer) answerFlight(ctx context.Context, flight *syncFlight, shared bool) (model.ArchitectureSource, time.Time, error) {
	if shared && store.FenceStepOf(ctx) != nil {
		check := store.AsideFromRequest(ctx)
		err := i.inTransaction(check, func(tx pgx.Tx) error {
			// The fence step skips transactions that have no transaction ID.
			_, err := tx.Exec(check, `select pg_current_xact_id()`)
			return err
		})
		if err != nil {
			return model.ArchitectureSource{}, time.Time{}, err
		}
	}
	events.ObserveCommittedID(ctx, flight.eventID)
	return flight.source, flight.servedAt(), flight.err
}

func (i *Importer) touch(ctx context.Context, source loadedSource, commit string, mapWrite *ciChecksMapWrite, claim *readClaim) (model.ArchitectureSource, error) {
	var updated model.ArchitectureSource
	var mapMoved, mapAdded bool
	args := []any{source.Project, source.ID, source.Repo, source.Branch, commit, claim.token, claim.marks, claim.saves}
	ended, args, err := claim.completionColumns(source, "$7", args, true)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	err = i.inTransaction(ctx, func(tx pgx.Tx) error {
		var err error
		updated, err = ScanSource(tx.QueryRow(ctx, `
			update architecture_sources
			set last_sync_at = now(), last_commit = $5, `+succeededAtColumn("$7", "now()")+`, `+ended+`
			where project_key = $1 and id = $2 and repo = $3 and branch = $4 and last_error is null
			  and read_claim = $6 and settings_saves = $8 and read_claim_until > clock_timestamp()
			returning `+SourceColumns, args...))
		if err != nil {
			return err
		}
		mapMoved, mapAdded, err = writeCIChecksMap(ctx, tx, mapWrite)
		return err
	})
	if err == nil {
		claim.stored, claim.answered = true, true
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
	// Only a save in Settings changes a source's branch, and the save fences the read whose claim
	// came before it, so only a change of repository is a move (see lockSourceRow).
	if updated.Repo == source.Repo {
		return updated, errFenced
	}
	return updated, errSourceMoved
}

func (i *Importer) loadSourceByRepo(ctx context.Context, project, repo string) (loadedSource, error) {
	return i.loadSourceWhere(ctx, project+" from "+repo, `project_key = $2 and repo = $3`, project, repo)
}

// loadSourceWhere loads the one source where holds, a condition on architecture_sources whose
// parameters start at $2 ($1 is the build). No such source is ErrNoSource, named by name.
func (i *Importer) loadSourceWhere(ctx context.Context, name, where string, args ...any) (loadedSource, error) {
	var source loadedSource
	var kept *string
	var ownRead bool
	var err error
	source.ArchitectureSource, err = scanOneSource(i.store.Pool.QueryRow(ctx,
		`select `+SourceColumns+`, exists (
			select 1 from components c
			join component_depends d on d.project_key = c.project_key and d.from_id = c.id
			where c.project_key = architecture_sources.project_key and c.source_id = architecture_sources.id
			  and d.kind is null),
			recorded.tree, coalesce(recorded.kind, ''), read_parts::text, grant_owed_at is not null,
			coalesce((read_parts->>'synced_at')::timestamptz = last_sync_at, false)
		from architecture_sources
		left join lateral (select failed_tree_sha as tree, failed_tree_kind as kind
			where `+currentFailure+` and failed_tree_build = $1) recorded on true
		where `+where, append([]any{i.build}, args...)...),
		name, &source.edgesWithoutKind, &source.failedTree, &source.failedKind, &kept, &source.granted, &ownRead)
	source.kept = keptParts(kept)
	if !ownRead {
		// Another writer read the source after the read that kept the parts (in a rolling deploy,
		// the release before, which leaves read_parts as it is), so the failed part says nothing of
		// the head now: the next read starts from the head lookup. The trees and blobs stay usable,
		// as they never change.
		source.kept.Failed = nil
	}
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

// resolve finds the installation that reads the source's repository and mints its token. importErr is
// a failure of the source's name or of GitHub, which the source's row records, and err one of the
// database, which it does not, or errFenced when the read no longer holds the source.
func (i *Importer) resolve(ctx context.Context, source *loadedSource, claim *readClaim) (owner, name, token string, importErr, err error) {
	owner, name, importErr = refs.SplitGitHubRepo(source.Repo)
	if importErr != nil {
		return "", "", "", importErr, nil
	}
	installation, importErr := i.github.Installation(ctx, owner, name)
	if importErr != nil {
		return "", "", "", importErr, nil
	}
	if installation.ID != source.InstallationID {
		var recorded bool
		err := i.inTransaction(ctx, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
				update architecture_sources set installation_id = $3
				where project_key = $1 and id = $2 and read_claim = $4 and settings_saves = $5 and read_claim_until > clock_timestamp()`,
				source.Project, source.ID, installation.ID, claim.token, claim.saves)
			recorded = tag.RowsAffected() == 1
			return err
		})
		switch {
		case err != nil:
			return "", "", "", nil, fmt.Errorf("record re-resolved installation: %w", err)
		case !recorded:
			return "", "", "", nil, errFenced
		}
		source.InstallationID = installation.ID
	}
	token, importErr = i.github.Token(ctx, installation.ID)
	if importErr != nil {
		return "", "", "", importErr, nil
	}
	return owner, name, token, nil, nil
}

// inTransaction runs write in one transaction and commits it. It begins the transaction with
// duty.BeginFenced: under the fence of a duty hold in ctx, a process whose hold another process has
// since taken writes nothing and answers duty.ErrFenced. Without a fence in ctx it is a plain
// transaction.
func (i *Importer) inTransaction(ctx context.Context, write func(pgx.Tx) error) error {
	tx, err := duty.BeginFenced(ctx, i.store.Pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockSourceRow locks the source's row for a store. Only a save in Settings changes a source's branch,
// and the save came after the claim of the read that stores, so a branch other than the read's is a
// fence: the read stores nothing, and a person's sync waits for the read the save owes. moved says
// the source's repository changed, or the row is gone.
func lockSourceRow(ctx context.Context, tx pgx.Tx, source loadedSource, claim *readClaim) (locked lockedSource, moved bool, err error) {
	if _, err := store.LockRows(ctx, tx, `select 1 from architecture_sources where project_key = $1 and id = $2 for update`, source.Project, source.ID); err != nil {
		return lockedSource{}, false, fmt.Errorf("lock architecture source: %w", err)
	}
	var repo, branch string
	if err := tx.QueryRow(ctx, `
		select repo, branch, last_commit, last_error, `+fencedColumn("$3", "$4")+`
		from architecture_sources where project_key = $1 and id = $2`,
		source.Project, source.ID, claim.token, claim.saves).Scan(&repo, &branch, &locked.lastCommit, &locked.lastError, &locked.fenced); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return lockedSource{}, true, nil
		}
		return lockedSource{}, false, fmt.Errorf("read the locked architecture source: %w", err)
	}
	locked.fenced = locked.fenced || branch != source.Branch
	return locked, repo != source.Repo, nil
}

func lockProjectSources(ctx context.Context, tx pgx.Tx, source loadedSource, claim *readClaim) (locked lockedSource, repos map[int64]string, moved bool, err error) {
	if _, err := store.LockRows(ctx, tx, `select 1 from architecture_sources where project_key = $1 order by id for update`, source.Project); err != nil {
		return lockedSource{}, nil, false, fmt.Errorf("lock architecture sources: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select id, repo, branch, last_commit, last_error, `+fencedColumn("$2", "$3")+`
		from architecture_sources where project_key = $1`,
		source.Project, claim.token, claim.saves)
	if err != nil {
		return lockedSource{}, nil, false, fmt.Errorf("read the locked architecture sources: %w", err)
	}
	defer rows.Close()
	repos = map[int64]string{}
	found := false
	for rows.Next() {
		var id int64
		var repo, branch string
		var state lockedSource
		if err := rows.Scan(&id, &repo, &branch, &state.lastCommit, &state.lastError, &state.fenced); err != nil {
			return lockedSource{}, nil, false, fmt.Errorf("read the locked architecture sources: %w", err)
		}
		repos[id] = repo
		if id == source.ID {
			found = true
			locked = state
			locked.fenced = state.fenced || branch != source.Branch
			moved = repo != source.Repo
		}
	}
	if err := rows.Err(); err != nil {
		return lockedSource{}, nil, false, fmt.Errorf("read the locked architecture sources: %w", err)
	}
	return locked, repos, moved || !found, nil
}

// fencedColumn is the store fence each store's first statement reads with the row's lock: the read
// whose claim token is token and whose claim read the settings count saves no longer holds the
// source when another read claimed it, a save in Settings came after its claim, or its claim ended by
// the database's clock. A fenced store writes nothing: no answer, no failure, no retry time.
func fencedColumn(token, saves string) string {
	return `(read_claim is distinct from ` + token + ` or settings_saves <> ` + saves +
		` or not coalesce(read_claim_until > clock_timestamp(), false))`
}

// lockedSource is a source's row as a store's transaction locked it. fenced says the read that
// stores no longer holds the source (fencedColumn), or a save in Settings changed its branch, so the
// store writes nothing.
type lockedSource struct {
	lastCommit *string
	lastError  *string
	fenced     bool
}

func (i *Importer) abortMoved(ctx context.Context, source model.ArchitectureSource) (model.ArchitectureSource, error) {
	updated, err := i.reloadSource(ctx, source)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	return updated, errSourceMoved
}

// heldComponentsError names each component id of a source's notes that another source holds.
type heldComponentsError struct{ error }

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
	if len(problems) != 0 {
		return heldComponentsError{errors.Join(problems...)}
	}
	return nil
}

// answered says a recorded failure is GitHub's answer: the notes refused for what they hold, or the
// App's access refused. A read that stores such a failure clears the owed read as a stored model
// does; every other failure it records (a 5xx, a rate limit, a network failure, a deadline, a value
// the database refuses) keeps the source owed until read_retry_at. A failure of the database is not
// recorded (resolve, refusesNotes): the source stays owed, and its claim stays until its lease ends
// (endRead).
func answered(failure error) bool {
	var refused *contentFailure
	_, held := errors.AsType[heldComponentsError](failure)
	return errors.As(failure, &refused) || held || isAuthorityFailure(failure) || IsAccessFailure(failure)
}

func (i *Importer) project(
	ctx context.Context,
	source loadedSource,
	commit string,
	treeSHA string,
	files map[string][]byte,
	parsed notes.Model,
	flight *syncFlight,
	mapWrite *ciChecksMapWrite,
	claim *readClaim,
) (model.ArchitectureSource, error) {
	parsed.Components = proseLineFeeds(parsed.Components)
	encoded, err := json.Marshal(snapshotFiles(files))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("encode architecture snapshot: %w", err)
	}
	var updated model.ArchitectureSource
	var moved, changed, mapMoved, mapAdded bool
	var event model.Event
	err = i.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "architecture-sync", Subject: source.Project, Hold: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := store.LockOwner(ctx, tx, store.ProjectOwner(source.Project)); err != nil {
				return fmt.Errorf("lock the project of an architecture import: %w", err)
			}
			var locked lockedSource
			var repos map[int64]string
			if locked, repos, moved, err = lockProjectSources(ctx, tx, source, claim); err != nil {
				return err
			}
			i.runAfterSourcesLocked(tx)
			if moved {
				return nil
			}
			if locked.fenced {
				return errFenced
			}
			if err := heldElsewhere(ctx, tx, source.ArchitectureSource, repos, parsed); err != nil {
				return err
			}
			if changed = locked.lastCommit == nil || *locked.lastCommit != commit || locked.lastError != nil; !changed {
				return nil
			}
			return events.LockProjectRows(ctx, tx, source.Project)
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if moved {
				return tx.Rollback(ctx)
			}
			if updated, err = storeProjection(ctx, tx, source, commit, treeSHA, encoded, parsed, claim); err != nil {
				return err
			}
			if mapMoved, mapAdded, err = writeCIChecksMap(ctx, tx, mapWrite); err != nil || !changed {
				return err
			}
			event, err = i.events.Append(ctx, tx, model.ArchitectureSynced.New(model.Event{ProjectKey: &source.Project}, SystemActor,
				model.ArchitectureSyncedEventPayload{Repo: source.Repo, Branch: source.Branch, Commit: commit, Components: len(parsed.Components)}))
			if err != nil {
				return fmt.Errorf("append architecture.synced: %w", err)
			}
			return nil
		},
	})
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if moved {
		return i.abortMoved(ctx, source.ArchitectureSource)
	}
	committed := i.events.CommitReturned()
	claim.stored, claim.answered = true, true
	logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
	if changed {
		i.events.PublishAt(committed, event)
		flight.eventID = event.ID
	}
	i.storeComponentTrees(ctx, source.Project, parsed)
	return updated, nil
}

func storeProjection(ctx context.Context, tx pgx.Tx, source loadedSource, commit, treeSHA string, encoded []byte, parsed notes.Model, claim *readClaim) (model.ArchitectureSource, error) {
	var snapshotID int64
	err := tx.QueryRow(ctx, `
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
	if err := execBatch(ctx, tx, components, "project component", func(index int) string {
		return parsed.Components[index].ID
	}); err != nil {
		return model.ArchitectureSource{}, err
	}
	dependencies := &pgx.Batch{}
	var edges [][2]string
	for _, component := range parsed.Components {
		for _, dependency := range component.DependsOn {
			dependencies.Queue(`
				insert into component_depends (project_key, from_id, to_id, kind)
				values ($1, $2, $3, $4)
				on conflict do nothing
			`, source.Project, component.ID, dependency.ID, string(dependency.Kind))
			edges = append(edges, [2]string{component.ID, dependency.ID})
		}
	}
	if err := execBatch(ctx, tx, dependencies, "project dependency", func(index int) string {
		return edges[index][0] + " -> " + edges[index][1]
	}); err != nil {
		return model.ArchitectureSource{}, err
	}
	if err := recordComponentFacts(ctx, tx, source.Project, parsed); err != nil {
		return model.ArchitectureSource{}, err
	}

	args := []any{source.Project, source.ID, commit, treeSHA, claim.marks}
	ended, args, err := claim.completionColumns(source, "$5", args, true)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	updated, err := ScanSource(tx.QueryRow(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_commit = $3, last_error = null, last_error_class = null, last_tree_sha = $4,
		    failed_tree_sha = null, failed_tree_kind = null, failed_tree_build = null, failed_tree_at = null,
		    `+succeededAtColumn("$5", "now()")+`, `+ended+`
		where project_key = $1 and id = $2
		returning `+SourceColumns, args...))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture sync: %w", err)
	}
	return updated, nil
}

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
	if err := execBatch(ctx, tx, facts, "record the facts of component", func(index int) string {
		return parsed.Components[index].ID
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

func componentDigest(component notes.Component) string {
	paths := component.Paths
	if paths == nil {
		paths = []string{}
	}
	type digestedDependency struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	dependsOn := make([]digestedDependency, 0, len(component.DependsOn))
	for _, dependency := range component.DependsOn {
		dependsOn = append(dependsOn, digestedDependency{dependency.ID, string(dependency.Kind)})
	}
	encoded, _ := json.Marshal(struct {
		Title     string               `json:"title"`
		Prose     string               `json:"prose"`
		Parent    string               `json:"parent"`
		External  bool                 `json:"external"`
		Paths     []string             `json:"paths"`
		DependsOn []digestedDependency `json:"depends_on"`
	}{component.Title, component.Prose, component.Parent, component.External, paths, dependsOn})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func execBatch(ctx context.Context, tx pgx.Tx, batch *pgx.Batch, operation string, id func(index int) string) error {
	if batch.Len() == 0 {
		return nil
	}
	results := tx.SendBatch(ctx, batch)
	for index := range batch.Len() {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			if refusesNotes(err) {
				operation += " " + id(index)
			}
			return fmt.Errorf("%s: %w", operation, err)
		}
	}
	return results.Close()
}

func (i *Importer) recordFailure(ctx context.Context, source loadedSource, failure error, flight *syncFlight, mapWrite *ciChecksMapWrite, claim *readClaim) (model.ArchitectureSource, error) {
	message := capFailureMessage(failure)
	var failedTree, failedKind, failedBuild *string
	var refused *contentFailure
	switch {
	case errors.As(failure, &refused):
		failedTree, failedKind, failedBuild = &refused.tree, &refused.kind, &i.build
	case isAuthorityFailure(failure):
		failedKind, failedBuild = new(failedAuthority), &i.build
	}
	args := []any{source.Project, source.ID, message, failedTree, failedKind, failedBuild, claim.marks, errorClass(failure)}
	claim.retryMap = false
	notesAnswered := answered(failure)
	ended, args, err := claim.completionColumns(source, "$7", args, notesAnswered)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	var updated model.ArchitectureSource
	var moved, changed, mapMoved, mapAdded bool
	var event model.Event
	err = i.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "architecture-sync", Subject: source.Project, Hold: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := store.LockOwner(ctx, tx, store.ProjectOwner(source.Project)); err != nil {
				return fmt.Errorf("lock the project of an architecture failure record: %w", err)
			}
			var locked lockedSource
			if locked, moved, err = lockSourceRow(ctx, tx, source, claim); err != nil || moved {
				return err
			}
			if locked.fenced {
				return errFenced
			}
			if changed = locked.lastError == nil || *locked.lastError != message; !changed {
				return nil
			}
			return events.LockProjectRows(ctx, tx, source.Project)
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if moved {
				return tx.Rollback(ctx)
			}
			if updated, err = ScanSource(tx.QueryRow(ctx, `
				update architecture_sources
				set last_sync_at = now(), last_error = $3, last_error_class = $8,
				    failed_tree_sha = $4, failed_tree_kind = $5, failed_tree_build = $6,
				    failed_tree_at = case when $5::text is null then null else now() end,
				    `+succeededAtColumn("$7", "coalesce(succeeded_at, '-infinity')")+`, `+ended+`
				where project_key = $1 and id = $2
				returning `+SourceColumns, args...)); err != nil {
				return fmt.Errorf("record architecture sync failure: %w", err)
			}
			if mapMoved, mapAdded, err = writeCIChecksMap(ctx, tx, mapWrite); err != nil || !changed {
				return err
			}
			event, err = i.events.Append(ctx, tx, model.ArchitectureSyncFailed.New(model.Event{ProjectKey: &source.Project}, SystemActor,
				model.ArchitectureSyncFailedEventPayload{Repo: source.Repo, Branch: source.Branch, Error: message}))
			if err != nil {
				return fmt.Errorf("append architecture.sync_failed: %w", err)
			}
			return nil
		},
	})
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if moved {
		return i.abortMoved(ctx, source.ArchitectureSource)
	}
	committed := i.events.CommitReturned()
	claim.stored, claim.answered = true, notesAnswered
	logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
	if changed {
		i.events.PublishAt(committed, event)
		flight.eventID = event.ID
	}
	return updated, nil
}

const maxFailureMessage = 4 << 10

func capFailureMessage(failure error) string {
	message := text.StorableReplacement(failure.Error())
	if len(message) <= maxFailureMessage {
		return message
	}
	lines := strings.Split(message, "\n")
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
		cut := lines[0][:budget]
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		return fmt.Sprintf("%s… (truncated) and %d more problems", cut, len(lines)-1)
	}
	return fmt.Sprintf("%s\n… and %d more problems", strings.Join(lines[:kept], "\n"), len(lines)-kept)
}

// AccessWords is the reason GitHub refused Dispatch a source, in the words of the sentinel that
// names it, or "" for an error that is no access failure.
func AccessWords(err error) string {
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		return "the app has no private key configured"
	case errors.Is(err, githubapp.ErrNoInstallation):
		return "the GitHub App is not installed"
	case errors.Is(err, githubapp.ErrNoContentsRead):
		return "the installation lacks Contents: read"
	case errors.Is(err, githubapp.ErrNoBranch):
		return "the branch does not exist"
	}
	return ""
}

func IsAccessFailure(err error) bool {
	return AccessWords(err) != ""
}

// errorClasses are the GitHub App errors a failed read records by name (last_error_class): the
// errors IsAccessFailure and isAuthorityFailure find.
var errorClasses = []struct {
	name string
	err  error
}{
	{"no_app_key", githubapp.ErrNoAppKey},
	{"no_installation", githubapp.ErrNoInstallation},
	{"installation_suspended", githubapp.ErrInstallationSuspended},
	{"no_contents_read", githubapp.ErrNoContentsRead},
	{"no_branch", githubapp.ErrNoBranch},
	{"repository_unreadable", githubapp.ErrRepositoryUnreadable},
}

func errorClass(err error) *string {
	for _, class := range errorClasses {
		if errors.Is(err, class.err) {
			return &class.name
		}
	}
	return nil
}

func classError(name *string) error {
	for _, class := range errorClasses {
		if name != nil && *name == class.name {
			return class.err
		}
	}
	return nil
}

// storedFailure is the failure an answer stored on the source's row, for a person's sync that
// answer covers: its message is last_error, and errors.Is finds the GitHub App error the row names
// (last_error_class), as on the error of the read that stored it.
type storedFailure struct {
	message string
	class   error
}

func (f *storedFailure) Error() string { return f.message }

func (f *storedFailure) Unwrap() error { return f.class }

// coveredAnswer is a stored answer that covers a person's mark (awaitAnswer): the source's row and
// the failure the answer stored, nil for an answer that stored the notes.
type coveredAnswer struct {
	source model.ArchitectureSource
	err    error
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
