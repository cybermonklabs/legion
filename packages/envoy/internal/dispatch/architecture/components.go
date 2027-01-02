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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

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

	names := make([]string, len(parsed.Components))
	for index, component := range parsed.Components {
		names[index] = source.Project + "/" + component.ID
	}
	if err := store.LockNewNames(ctx, tx, store.NewNames{Parent: "components", Names: names}); err != nil {
		return model.ArchitectureSource{}, err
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

func snapshotFiles(files map[string][]byte) map[string]string {
	stored := make(map[string]string, len(files))
	for name, content := range files {
		stored[name] = string(content)
	}
	return stored
}
