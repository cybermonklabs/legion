package searchkit

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (s *Server) RelatedOtherProjects(
	ctx context.Context, vector []float32, project, identity string, viewer model.Viewer, leg *CrossProjectLeg,
) ([]displaymodel.SearchResult, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return nil, err
	}
	slot := relatedMeaningSlot{slots: s.MeaningSearchSlots()}
	defer slot.release()
	if err := slot.take(ctx); err != nil {
		return nil, err
	}
	if leg != nil {
		leg.reading.Store(true)
	}
	var fill core.FillState
	var tx pgx.Tx
	err := s.Hooks.BeforeCrossProjectReadForAPI(ctx)
	if err == nil {
		fill = s.meaningVectorArmsFill(ctx, s.Deps.Store.Pool, false)
		tx, err = s.BeginMeaningScan(ctx)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, viewer, err = core.SnapshotViewerOf(ctx, tx); err != nil {
		return nil, err
	}
	if fill != core.FillNotDone {
		return s.relatedOtherProjectsQueued(ctx, tx, fill, vector, project, identity, viewer)
	}
	return relatedOtherProjectsRead(ctx, tx, relatedOtherProjectsSQL, relatedOtherProjectsArguments(vector, project, identity, viewer))
}

var relatedOtherProjectsBoundSQL = `with ` + relatedOtherProjectsArm.name + ` as (
  select * from jsonb_to_recordset($1::jsonb) as a(` + meaningArmColumns + `)
)
` + relatedOtherProjectsAnswer("$2")

var relatedOtherProjectsArm = &meaningVectorArmKind{
	name: "other_project", kind: "ask_part", search: searchAskKind, exactWhenUnwalkable: true, exactWhenShort: true,
	graph: meaningGraphKind("ask"), relations: []string{"asks", "issues", "artifacts", "projects", "document_blocks", "graph_tuples"},
	selection: `k.id, k.issue_key,
         case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `) as artifact_id,
         ` + askBlockNodeSQL + ` as block_id,
         i.title as issue_title, i.status as issue_status, v.project_key as project,
         a.slug as owner_slug, a.name as owner_name, e.id as window_id`,
	reads: meaningVectorAskOwners(`v.owner_id::uuid`, askrows.Kind, askrows.State, askrows.AnswerText),
	live: func(credential string) string {
		return `coalesce(i.project_key, a.project_key) = v.project_key
     and k.kind = 'question' and k.state = '` + asks.StateAnswered + `'
     and btrim(coalesce(k.answer_text, '')) <> ''
     and ` + searchPlanNeutral(refs.VisibleKind("ask", "(case when e.id is not null then k.id end)::text", credential))
	},
	readable:   searchReadable("v.project_key"),
	filters:    func(searchWindow) string { return "" },
	projection: relatedOtherProjectsProjection,
}

const relatedOtherProjectsProjection = `other_project as (
  select distinct on (other_project_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, owner_artifact_id, artifact_id,
         id::text, block_id, window_id, null::text[] as covers,
         issue_title, issue_status, project as owner_project, owner_slug, owner_name, null::timestamptz as updated_at,
         false as own, ` + searchMeaningSimilarity + ` as r
    from other_project_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by other_project_candidates.id, r desc, window_id
),
`

func relatedOtherProjectsAnswer(depth string) string {
	return `select b.issue_key, b.issue_title, b.issue_status, b.owner_artifact_id::text, b.owner_slug, b.owner_name,
       b.owner_project, ar.slug, ar.name, coalesce(ar.is_primary, false), b.id, b.block_id,
       b.r
  from other_project b
  left join artifacts ar on ar.id = b.artifact_id
 order by b.r desc, b.id::uuid
 limit ` + depth + `
`
}

func relatedOtherProjectsScope(viewer model.Viewer) SearchParameters {
	return SearchParameters{Kinds: SearchNoKind &^ (1 << searchAskKind), Viewer: viewer}
}

func relatedOtherProjectsOf(ctx context.Context, q store.Queryer, project string, viewer model.Viewer) ([]string, error) {
	projects := meaningVectorReadProjects(relatedOtherProjectsScope(viewer))
	if projects != nil {
		return slices.DeleteFunc(projects, func(other string) bool { return other == project }), nil
	}
	rows, err := q.Query(ctx, `select key from public.projects where key <> $1 order by key`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Server) relatedOtherProjectsQueued(
	ctx context.Context, tx pgx.Tx, fill core.FillState, vector []float32, project, identity string, viewer model.Viewer,
) ([]displaymodel.SearchResult, error) {
	others, err := relatedOtherProjectsOf(ctx, tx, project, viewer)
	if err != nil {
		return nil, fmt.Errorf("read the projects the cross-project leg reaches: %w", err)
	}
	if len(others) == 0 {
		return []displaymodel.SearchResult{}, nil
	}
	parameters := relatedOtherProjectsScope(viewer)
	parameters.Projects, parameters.Clock = others, s.Clock()
	arms := []*meaningVectorArmKind{relatedOtherProjectsArm}
	queue, err := s.runRelatedMeaningQueue(ctx, tx, fill, parameters, arms, others, vector, identity)
	if err != nil {
		return nil, err
	}
	return relatedOtherProjectsRead(ctx, tx, relatedOtherProjectsBoundSQL, append(queue.answers(arms), contracts.SearchKindDepth))
}

func relatedOtherProjectsRead(ctx context.Context, tx pgx.Tx, statement string, arguments []any) ([]displaymodel.SearchResult, error) {
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, fmt.Errorf("search the answered questions of other projects: %w", err)
	}
	defer rows.Close()
	results := []displaymodel.SearchResult{}
	for rows.Next() {
		var issueKey, issueTitle, issueStatus, ownerArtifactID, ownerSlug, ownerName *string
		var slug, name, blockID *string
		var rowProject, id string
		var primary bool
		var rank float64
		if err := rows.Scan(
			&issueKey, &issueTitle, &issueStatus, &ownerArtifactID, &ownerSlug, &ownerName,
			&rowProject, &slug, &name, &primary, &id, &blockID, &rank,
		); err != nil {
			return nil, fmt.Errorf("scan an answered question of another project: %w", err)
		}
		result := displaymodel.SearchResult{Kind: "ask", ID: id, Rank: rank}
		if issueKey != nil {
			result.Owner = model.SearchOwner{
				Kind:    "issue",
				Key:     *issueKey,
				Title:   core.Deref(issueTitle),
				Status:  core.Deref(issueStatus),
				Project: rowProject,
			}
		} else {
			result.Owner = model.SearchOwner{
				Kind:       "document",
				Project:    rowProject,
				Slug:       core.Deref(ownerSlug),
				ArtifactID: core.Deref(ownerArtifactID),
				Name:       core.Deref(ownerName),
			}
		}
		if slug != nil {
			result.Artifact = &model.SearchArtifact{Slug: *slug, Name: core.Deref(name)}
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, nil, "")
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the answered questions of other projects: %w", err)
	}
	return results, nil
}
