package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The write can already be converting its artifact from a file to a plan in the queued write phase.
const ownerPlanArtifact = `
	select a.id from artifacts a
	where a.issue_key = owner.issue_key and (a.kind = 'doc' or a.id = $4::uuid)
		and (a.role = $2 or (a.role is null and a.slug = $3))
		and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
	order by a.role is null, a.id limit 1`

// SyncOwnerItems repairs the projection before a check-in or item read. The caller holds the
// exclusive issue owner lock, which also orders the document writers and the daemon's plan write.
// Browser changes are projected only once they settle; this read does not take a room lock.
func SyncOwnerItems(ctx context.Context, tx pgx.Tx, issue string, selected *workflowstore.Plan) (map[string]string, error) {
	var artifactID string
	err := tx.QueryRow(ctx, `select coalesce((`+ownerPlanArtifact+`)::text, '') from (values ($1::text)) owner(issue_key)`,
		issue, model.ArtifactRolePlan, model.RoleDocumentSlugs[model.ArtifactRolePlan], nil).Scan(&artifactID)
	if err != nil {
		return nil, fmt.Errorf("read plan of %s: %w", issue, err)
	}
	var versions []ownerPlanVersion
	if artifactID != "" {
		versions, err = readOwnerPlanVersions(ctx, tx, issue, artifactID, nil)
		if err != nil {
			return nil, err
		}
	}
	ids := selectedPlanIDs(selected)
	if len(versions) == 0 {
		return nil, store.ReconcileOwnerItems(ctx, tx, issue, nil, ids, time.Now(), SettlementActor)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueOwnerPlanVersions(b, issue, artifactID, versions, ids)
		return nil
	}); err != nil {
		return nil, err
	}
	return versions[len(versions)-1].titles, nil
}

type ownerPlanWrite struct {
	tree  *pmdoc.Node
	actor model.Actor
}

func queueOwnerItemVersion(ctx context.Context, tx pgx.Tx, artifactID, markdown string, tree *pmdoc.Node, version model.Version, actor model.Actor) error {
	var issue string
	planSlug := model.RoleDocumentSlugs[model.ArtifactRolePlan]
	if pending, ok := pendingArtifact(ctx, artifactID); ok {
		if !strings.HasSuffix(pending.RefKey, "/"+planSlug) {
			return nil
		}
		issue = pending.IssueKey
	} else {
		err := tx.QueryRow(ctx, `
			select owner.issue_key from artifacts owner
			where owner.id = $1 and owner.issue_key is not null and owner.id = (`+ownerPlanArtifact+`)`,
			artifactID, model.ArtifactRolePlan, planSlug, artifactID).Scan(&issue)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read plan owner of document %s: %w", artifactID, err)
		}
	}
	if issue == "" {
		return nil
	}
	managed, err := store.IsLegionManaged(ctx, tx, issue)
	if err != nil {
		return err
	}
	var selected *workflowstore.Plan
	if managed {
		plans, err := workflowstore.IssuesPlans(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		versions := plans[issue].Versions
		if len(versions) > 0 {
			selected = &versions[len(versions)-1].Plan
		}
	}
	var prior []ownerPlanVersion
	ledger := queueFor(ctx, tx)
	var earlierVersionQueued bool
	if ledger != nil {
		_, earlierVersionQueued = ledger.latest[artifactID]
	}
	if version.Number > 1 && !earlierVersionQueued {
		prior, err = readOwnerPlanVersions(ctx, tx, issue, artifactID, &version.Number)
		if err != nil {
			return err
		}
	}
	if tree == nil {
		tree, err = parseVersionBlocksTree(markdown)
		if err != nil {
			return err
		}
	}
	current := ownerPlanVersion{number: version.Number, titles: ownerPlanTitles(tree), at: version.CreatedAt, actor: actor, advance: true}
	ids := selectedPlanIDs(selected)
	return write(ctx, tx, func(b *store.WriteBatch) error {
		queueOwnerPlanVersions(b, issue, artifactID, append(prior, current), ids)
		return nil
	})
}

type ownerPlanVersion struct {
	number  int
	titles  map[string]string
	at      time.Time
	actor   model.Actor
	advance bool
}

// On first use take the latest state, not work that vanished before owner items existed. Once
// tracking has started, replay the gap in order: the latest text alone cannot reveal a removal
// and a reuse of the same block id while an older Dispatch is still serving.
func readOwnerPlanVersions(ctx context.Context, q store.Queryer, issue, artifactID string, before *int) ([]ownerPlanVersion, error) {
	rows, err := q.Query(ctx, `
		with latest as (
			select max(number) as number from artifact_versions
			where artifact_id = $1 and markdown is not null and ($3::integer is null or number < $3)
		)
		select v.number, v.markdown, v.created_at, v.authors, v.number > coalesce(s.version, 0)
		from latest cross join artifact_versions v
		left join plan_owner_sources s on s.issue_key = $2 and s.artifact_id = v.artifact_id
		where v.artifact_id = $1 and v.markdown is not null and v.number <= latest.number
			and v.number >= case when s.version is null then latest.number
				when $3 is null then least(s.version + 1, latest.number) else s.version + 1 end
		order by v.number
	`, artifactID, issue, before)
	if err != nil {
		return nil, fmt.Errorf("read plan versions of %s: %w", issue, err)
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownerPlanVersion, error) {
		var version ownerPlanVersion
		var markdown string
		var authors []model.Actor
		if err := row.Scan(&version.number, &markdown, &version.at, &authors, &version.advance); err != nil {
			return version, err
		}
		tree, err := parseVersionBlocksTree(markdown)
		if err != nil {
			return version, err
		}
		version.titles = ownerPlanTitles(tree)
		version.actor = SettlementActor
		if !version.advance {
			version.at = time.Now()
		} else if len(authors) != 0 {
			version.actor = authors[0]
		}
		return version, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read plan versions of %s: %w", issue, err)
	}
	return versions, nil
}

func queueOwnerPlanVersions(b *store.WriteBatch, issue, artifactID string, versions []ownerPlanVersion, selected []string) {
	for _, version := range versions {
		store.QueueOwnerItems(b, issue, version.titles, selected, version.at, version.actor)
	}
	latest := versions[len(versions)-1]
	if latest.advance {
		b.Queue("advance plan owner item cursor", `
			insert into plan_owner_sources (issue_key, artifact_id, version) values ($1, $2, $3)
			on conflict (issue_key) do update set artifact_id = excluded.artifact_id, version = excluded.version
		`, issue, artifactID, latest.number)
	}
}

func ownerPlanTitles(tree *pmdoc.Node) map[string]string {
	var titles map[string]string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "plan_task" {
			return true
		}
		id := node.ID()
		if id == "" {
			return true
		}
		if titles == nil {
			titles = make(map[string]string)
		}
		if _, held := titles[id]; !held {
			title := ""
			if len(node.Children) != 0 {
				title = strings.Join(strings.Fields(pmdoc.TextContent(node.Children[0])), " ")
			}
			titles[id] = title
		}
		return true
	})
	return titles
}

func selectedPlanIDs(plan *workflowstore.Plan) []string {
	if plan == nil {
		return nil
	}
	ids := make([]string, len(plan.Tasks))
	for i, task := range plan.Tasks {
		ids[i] = task.ID
	}
	return ids
}
