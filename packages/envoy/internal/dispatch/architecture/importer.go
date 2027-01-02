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

var errSuperseded = errors.New("another sync of the architecture source recorded first; nothing was recorded")

type loadedSource struct {
	model.ArchitectureSource
	version          string
	edgesWithoutKind bool
	failedTree       *string
	failedKind       string
}

type Importer struct {
	store  *store.Store
	github *githubapp.Client
	events *events.Broker

	GitHubReads githubreads.Recorder

	ScheduledLog *slog.Logger

	Clock clock.Clock

	PushIntakeHold string

	refusedMaps sync.Map

	defaultBranchesMu sync.Mutex
	defaultBranches   map[string]*defaultBranchState

	owner   context.Context
	abandon context.CancelFunc
	running duty.Work
	syncs   singleflight.Group
	pushMu  sync.Mutex
	pushes  map[string]*pushedSource
	ended   endedFlights

	build string

	importerHooks
}

func NewImporter(database *store.Store, github *githubapp.Client, broker *events.Broker) *Importer {
	owner, abandon := context.WithCancel(context.Background())
	return &Importer{
		store: database, github: github, events: broker, owner: owner, abandon: abandon,
		pushes: map[string]*pushedSource{},
	}
}

func (i *Importer) Close() {
	if i == nil {
		return
	}
	i.abandon()
	i.running.Close()
}

// ServesBuild names the commit this process serves. A failure of the notes that a process of
// another build recorded is not this build's to repeat, since its parser or limits can differ, so
// a sync reads that tree again; the five-minute pass still leaves such a source out while the
// delivery intake holds its durable, so the next push or a person's sync re-judges it. An
// unstamped build names "" (or never calls it), which is one build with every other unstamped
// process and not with a stamped one.
func (i *Importer) ServesBuild(commit string) *Importer {
	i.build = commit
	return i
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

const currentFailure = `failed_tree_at = last_sync_at`

func (i *Importer) scheduledSources(ctx context.Context) ([]scheduledSource, error) {
	rows, err := i.store.Pool.Query(ctx, `
		select project_key, repo, not coalesce(
		    ((succeeded_at = last_sync_at and last_sync_at > now() - make_interval(secs => $1))
		     or (`+currentFailure+` and succeeded_at is not null))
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
	key := syncKey(project, repo)
	i.ended.enter(key)
	defer i.ended.leave(key)
	calledAt := after
	if calledAt.IsZero() {
		calledAt = time.Now()
	}
	i.runAfterCalledAt()
	for {
		started := false
		answered := i.syncs.DoChan(key, func() (any, error) {
			started = true
			if ended := i.ended.fresh(key, calledAt); ended != nil {
				return ended, ended.err
			}
			flight, err := i.flight(ctx, project, repo)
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
			if served := flight.servedAt(); ownAnswer && !served.Before(calledAt) {
				events.ObserveCommittedID(ctx, flight.eventID)
				return flight.source, served, result.Err
			}
			i.runAfterSyncRefusal()
		}
	}
}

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

func (i *Importer) loadSourceByRepo(ctx context.Context, project, repo string) (loadedSource, error) {
	var source loadedSource
	var err error
	source.ArchitectureSource, err = scanOneSource(i.store.Pool.QueryRow(ctx,
		`select `+SourceColumns+`, architecture_sources.xmin::text, exists (
			select 1 from components c
			join component_depends d on d.project_key = c.project_key and d.from_id = c.id
			where c.project_key = architecture_sources.project_key and c.source_id = architecture_sources.id
			  and d.kind is null),
			recorded.tree, coalesce(recorded.kind, '')
		from architecture_sources
		left join lateral (select failed_tree_sha as tree, failed_tree_kind as kind
			where `+currentFailure+` and failed_tree_build = $3) recorded on true
		where project_key = $1 and repo = $2`, project, repo, i.build),
		project+" from "+repo, &source.version, &source.edgesWithoutKind, &source.failedTree, &source.failedKind)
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
// database, which it does not.
func (i *Importer) resolve(ctx context.Context, source *loadedSource) (owner, name, token string, importErr, err error) {
	owner, name, importErr = refs.SplitGitHubRepo(source.Repo)
	if importErr != nil {
		return "", "", "", importErr, nil
	}
	installation, importErr := i.github.Installation(ctx, owner, name)
	if importErr != nil {
		return "", "", "", importErr, nil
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
			return "", "", "", nil, fmt.Errorf("record re-resolved installation: %w", err)
		}
		source.InstallationID = installation.ID
	}
	token, importErr = i.github.Token(ctx, installation.ID)
	if importErr != nil {
		return "", "", "", importErr, nil
	}
	return owner, name, token, nil, nil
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
	if _, err := store.LockRows(ctx, tx, `select 1 from architecture_sources where project_key = $1 and id = $2 for update`, source.Project, source.ID); err != nil {
		return lockedSource{}, false, fmt.Errorf("lock architecture source: %w", err)
	}
	var repo, branch string
	if err := tx.QueryRow(ctx, `
		select repo, branch, last_commit, last_error, xmin::text <> $3
		from architecture_sources where project_key = $1 and id = $2`,
		source.Project, source.ID, source.version).Scan(&repo, &branch, &locked.lastCommit, &locked.lastError, &locked.superseded); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return lockedSource{}, true, nil
		}
		return lockedSource{}, false, fmt.Errorf("read the locked architecture source: %w", err)
	}
	return locked, repo != source.Repo || branch != source.Branch, nil
}

func lockProjectSources(ctx context.Context, tx pgx.Tx, source loadedSource) (locked lockedSource, repos map[int64]string, moved bool, err error) {
	if _, err := store.LockRows(ctx, tx, `select 1 from architecture_sources where project_key = $1 order by id for update`, source.Project); err != nil {
		return lockedSource{}, nil, false, fmt.Errorf("lock architecture sources: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select id, repo, branch, last_commit, last_error, xmin::text <> $2
		from architecture_sources where project_key = $1`,
		source.Project, source.version)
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
		if err := rows.Scan(&id, &repo, &branch, &state.lastCommit, &state.lastError, &state.superseded); err != nil {
			return lockedSource{}, nil, false, fmt.Errorf("read the locked architecture sources: %w", err)
		}
		repos[id] = repo
		if id == source.ID {
			found = true
			locked = state
			moved = repo != source.Repo || branch != source.Branch
		}
	}
	if err := rows.Err(); err != nil {
		return lockedSource{}, nil, false, fmt.Errorf("read the locked architecture sources: %w", err)
	}
	return locked, repos, moved || !found, nil
}

type lockedSource struct {
	lastCommit *string
	lastError  *string
	superseded bool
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

func (i *Importer) project(
	ctx context.Context,
	source loadedSource,
	commit string,
	treeSHA string,
	files map[string][]byte,
	parsed notes.Model,
	flight *syncFlight,
	mapWrite *ciChecksMapWrite,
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
			if locked, repos, moved, err = lockProjectSources(ctx, tx, source); err != nil {
				return err
			}
			i.runAfterSourcesLocked(tx)
			if moved {
				return nil
			}
			if locked.superseded {
				return errSuperseded
			}
			if err := heldElsewhere(ctx, tx, source.ArchitectureSource, repos, parsed); err != nil {
				return err
			}
			changed = locked.lastCommit == nil || *locked.lastCommit != commit || locked.lastError != nil
			return nil
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if moved {
				return tx.Rollback(ctx)
			}
			if updated, err = storeProjection(ctx, tx, source, commit, treeSHA, encoded, parsed); err != nil {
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
	logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
	if changed {
		i.events.PublishAt(committed, event)
		flight.eventID = event.ID
	}
	i.storeComponentTrees(ctx, source.Project, parsed)
	return updated, nil
}

func storeProjection(ctx context.Context, tx pgx.Tx, source loadedSource, commit, treeSHA string, encoded []byte, parsed notes.Model) (model.ArchitectureSource, error) {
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

	updated, err := ScanSource(tx.QueryRow(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_commit = $3, last_error = null, last_tree_sha = $4, succeeded_at = now(),
		    failed_tree_sha = null, failed_tree_kind = null, failed_tree_build = null, failed_tree_at = null
		where project_key = $1 and id = $2
		returning `+SourceColumns, source.Project, source.ID, commit, treeSHA))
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

func (i *Importer) recordFailure(ctx context.Context, source loadedSource, failure error, flight *syncFlight, mapWrite *ciChecksMapWrite) (model.ArchitectureSource, error) {
	message := capFailureMessage(failure)
	var failedTree, failedKind, failedBuild *string
	var refused *contentFailure
	if errors.As(failure, &refused) {
		failedTree, failedKind, failedBuild = &refused.tree, &refused.kind, &i.build
	}
	var updated model.ArchitectureSource
	var moved, changed, mapMoved, mapAdded bool
	var event model.Event
	err := i.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "architecture-sync", Subject: source.Project, Hold: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := store.LockOwner(ctx, tx, store.ProjectOwner(source.Project)); err != nil {
				return fmt.Errorf("lock the project of an architecture failure record: %w", err)
			}
			var locked lockedSource
			if locked, moved, err = lockSourceRow(ctx, tx, source); err != nil || moved {
				return err
			}
			if locked.superseded {
				return errSuperseded
			}
			changed = locked.lastError == nil || *locked.lastError != message
			return nil
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if moved {
				return tx.Rollback(ctx)
			}
			if updated, err = ScanSource(tx.QueryRow(ctx, `
				update architecture_sources
				set last_sync_at = now(), last_error = $3,
				    failed_tree_sha = $4, failed_tree_kind = $5, failed_tree_build = $6,
				    failed_tree_at = case when $5::text is null then null else now() end,
				    succeeded_at = case when $5::text is null then succeeded_at else coalesce(succeeded_at, '-infinity') end
				where project_key = $1 and id = $2
				returning `+SourceColumns, source.Project, source.ID, message, failedTree, failedKind, failedBuild)); err != nil {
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
	if errors.Is(err, errSuperseded) {
		i.runAfterFailureSuperseded()
	}
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if moved {
		return i.abortMoved(ctx, source.ArchitectureSource)
	}
	committed := i.events.CommitReturned()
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
