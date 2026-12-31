package searchkit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	if s.BeforeCrossProjectRead != nil {
		if err := s.BeforeCrossProjectRead(ctx); err != nil {
			return nil, err
		}
	}
	tx, err := s.BeginMeaningScan(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, viewer, err = core.SnapshotViewerOf(ctx, tx); err != nil {
		return nil, err
	}
	return relatedOtherProjectsRead(ctx, tx, relatedOtherProjectsSQL, relatedOtherProjectsArguments(vector, project, identity, viewer))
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
				Title:   documentkit.Deref(issueTitle),
				Status:  documentkit.Deref(issueStatus),
				Project: rowProject,
			}
		} else {
			result.Owner = model.SearchOwner{
				Kind:       "document",
				Project:    rowProject,
				Slug:       documentkit.Deref(ownerSlug),
				ArtifactID: documentkit.Deref(ownerArtifactID),
				Name:       documentkit.Deref(ownerName),
			}
		}
		if slug != nil {
			result.Artifact = &model.SearchArtifact{Slug: *slug, Name: documentkit.Deref(name)}
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, nil, "")
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the answered questions of other projects: %w", err)
	}
	return results, nil
}
