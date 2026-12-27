package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type RequirementInventory struct {
	OpenIssues int                        `json:"open_issues"`
	Documents  int                        `json:"documents"`
	Blocks     []RequirementInventoryRow `json:"blocks"`
}

type RequirementInventoryRow struct {
	Issue           string `json:"issue"`
	Parent          string `json:"parent,omitempty"`
	Document        string `json:"document"`
	Version         int    `json:"version"`
	BlockID         string `json:"block_id"`
	Type            string `json:"type"`
	Path            string `json:"path"`
	ApprovedVersion int    `json:"approved_version,omitempty"`
	Approved        bool   `json:"approved"`
	LinksExchange   bool   `json:"links_exchange"`
	Source          string `json:"source,omitempty"`
}

// Read the stored versions, not document_blocks: a deferred index may still describe a prior version.
func ReadRequirementInventory(ctx context.Context, q store.Queryer) (RequirementInventory, error) {
	report := RequirementInventory{Blocks: []RequirementInventoryRow{}}
	if err := q.QueryRow(ctx, `select count(*) from issues where status <> 'done'`).Scan(&report.OpenIssues); err != nil {
		return report, err
	}
	if report.OpenIssues == 0 {
		return report, errors.New("no open issues to inventory")
	}
	rows, err := q.Query(ctx, `select i.key, coalesce(i.parent_key,''), a.id::text, a.ref_key,
		(select max(v.number) from artifact_versions v where v.artifact_id=a.id),
		coalesce((select version from artifact_reviews where artifact_id=a.id and state='approved' and kind='person'
			order by `+ReviewOrder+` limit 1),0)
		from issues i join artifacts a on a.issue_key=i.key and a.kind='doc'
		where i.status <> 'done'
		and not exists (select from artifact_deletions d where d.artifact_id=a.id and d.deleted_at is not null)
		and not exists (select from artifact_retirements r where r.artifact_id=a.id)
		order by i.key, a.ref_key`)
	if err != nil {
		return report, err
	}
	type document struct {
		issue, parent, id, ref string
		version, approved      int
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (document, error) {
		var d document
		err := row.Scan(&d.issue, &d.parent, &d.id, &d.ref, &d.version, &d.approved)
		return d, err
	})
	if err != nil {
		return report, err
	}
	for _, d := range documents {
		current, err := ReadLegacySourceView(ctx, q, d.id, d.version)
		if err != nil {
			return report, fmt.Errorf("read %s: %w", d.ref, err)
		}
		report.Documents++
		var approved map[string]string
		if d.approved != 0 && d.approved != d.version {
			previous, err := ReadLegacySourceView(ctx, q, d.id, d.approved)
			if err != nil {
				return report, fmt.Errorf("read approved %s: %w", d.ref, err)
			}
			approved = make(map[string]string)
			for _, block := range previous.Blocks {
				if graphstore.IsConversationNode(block.Type) && !block.Repeated && block.SavedID != "" {
					approved[block.BlockID] = previous.Markdown[block.Typed.From:block.Typed.To]
				}
			}
		}
		for _, block := range current.Blocks {
			if !graphstore.IsConversationNode(block.Type) {
				continue
			}
			words := current.Markdown[block.Typed.From:block.Typed.To]
			prior, found := approved[block.BlockID]
			item := RequirementInventoryRow{
				Issue: d.issue, Parent: d.parent, Document: d.ref, Version: d.version,
				BlockID: block.BlockID, Type: block.Type, Path: block.Path, ApprovedVersion: d.approved,
				Approved: d.approved == d.version || !block.Repeated && block.SavedID != "" && found && prior == words,
			}
			for _, ref := range text.Indexed(text.ExtractAt(words, text.Origins{})) {
				if ref.IssueKey != d.issue || ref.Kind != graphstore.KindAsk && ref.Kind != graphstore.KindComment && ref.Kind != graphstore.KindMessage {
					continue
				}
				item.LinksExchange = true
				eligible, err := graphstore.ExchangeOnIssue(ctx, q, d.issue, ref.Kind, ref.ID)
				if err != nil {
					return report, err
				}
				if eligible {
					item.Source = "dispatch://" + d.issue + "/" + ref.Kind + "/" + ref.ID
					break
				}
			}
			report.Blocks = append(report.Blocks, item)
		}
	}
	return report, nil
}
