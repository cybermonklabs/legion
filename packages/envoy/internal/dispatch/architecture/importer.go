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

const SourceDir = ".dispatch/architecture"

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

const syncTimeout = 2 * time.Minute

var errSourceMoved = errors.New("the architecture source changed during the sync; nothing was recorded")

var errSuperseded = errors.New("another sync of the architecture source recorded first; nothing was recorded")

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

	GitHubReads githubreads.Recorder

	ScheduledLog *slog.Logger

	Clock clock.Clock

	PushIntakeHold string

	owner   context.Context
	abandon context.CancelFunc
	running duty.Work
	syncs   singleflight.Group
	pushMu  sync.Mutex
	pushes  map[string]*pushedSource
	ended   endedFlights

	afterFlightTaken func()
	afterSyncRefusal func()
	afterCalledAt    func()

	afterFailureSuperseded func()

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

type scheduledSource struct {
	EnabledSource
	due bool
}

func (i *Importer) scheduledSources(ctx context.Context) ([]scheduledSource, error) {
	rows, err := i.store.Pool.Query(ctx, `
		select project_key, repo, not coalesce(
		    succeeded_at = last_sync_at
		    and succeeded_at > now() - make_interval(secs => $1)
		    and exists (select 1 from duty_holds where name = $2 and expires_at > now()),
		    false) as due
		from architecture_sources
		where enabled
		order by project_key, id
	`, syncCover.Seconds(), i.PushIntakeHold)
	if err != nil {
		return nil, fmt.Errorf("list the enabled architecture sources: %w", err)
	}
	defer rows.Close()
	var sources []scheduledSource
	for rows.Next() {
		var source scheduledSource
		if err := rows.Scan(&source.Project, &source.Repo, &source.due); err != nil {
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
// bookkeeping (last_sync_at, and the commit for the moved head): no file
// fetch, no re-projection, no event, so a caller looping the sync route is
// bounded to the head lookup.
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

func (i *Importer) syncAfter(ctx context.Context, project, repo string, after time.Time) (model.ArchitectureSource, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	if err := i.owner.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	key := syncKey(project, repo)
	i.ended.enter(key)
	defer i.ended.leave(key)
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
			if served := flight.servedAt(); !served.Before(calledAt) {
				events.ObserveCommittedID(ctx, flight.eventID)
				return flight.source, served, result.Err
			}
			if i.afterSyncRefusal != nil {
				i.afterSyncRefusal()
			}
		}
	}
}

func (i *Importer) touch(ctx context.Context, source loadedSource, commit string) (model.ArchitectureSource, error) {
	var updated model.ArchitectureSource
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		var err error
		updated, err = ScanSource(tx.QueryRow(ctx, `
			update architecture_sources
			set last_sync_at = now(), last_commit = $5, succeeded_at = now()
			where project_key = $1 and id = $2 and repo = $3 and branch = $4 and last_error is null
			  and xmin::text = $6
			returning `+SourceColumns, source.Project, source.ID, source.Repo, source.Branch, commit, source.version))
		return err
	})
	if err == nil {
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

func (i *Importer) resolve(ctx context.Context, source *loadedSource) (owner, name, token string, err error) {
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

func (i *Importer) project(
	ctx context.Context,
	source loadedSource,
	commit string,
	treeSHA string,
	files map[string][]byte,
	parsed notes.Model,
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
		return model.ArchitectureSource{}, errSuperseded
	}
	if err := heldElsewhere(ctx, tx, source.ArchitectureSource, repos, parsed); err != nil {
		return model.ArchitectureSource{}, err
	}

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
	if changed {
		i.events.Publish(event)
		flight.eventID = event.ID
	}
	i.storeComponentTrees(ctx, source.Project, parsed)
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

func componentDigest(component notes.Component) string {
	paths := component.Paths
	if paths == nil {
		paths = []string{}
	}
	dependsOn := append([]string{}, component.DependsOn...)
	slices.Sort(dependsOn)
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

func (i *Importer) recordFailure(ctx context.Context, source loadedSource, failure error, flight *syncFlight) (model.ArchitectureSource, error) {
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
		return i.abortMoved(ctx, tx, source.ArchitectureSource)
	}
	if locked.superseded {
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
	if changed {
		i.events.Publish(event)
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
