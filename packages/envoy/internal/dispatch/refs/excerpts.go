package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func StoredExcerptsOf(ctx context.Context, q store.Queryer, who model.Actor, toKind, toID string, documents []string) (map[string]model.GraphExcerpt, error) {
	if len(documents) == 0 {
		return make(map[string]model.GraphExcerpt), nil
	}
	excerpts := make(map[string]model.GraphExcerpt)
	rows, err := q.Query(ctx, storedExcerptsStatement(), toKind, toID, VisibilityArg(who), documents)
	if err != nil {
		return nil, fmt.Errorf("read reference excerpts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var fromID string
		var excerpt model.GraphExcerpt
		if err := rows.Scan(&fromID, &excerpt.BlockID, &excerpt.Text); err != nil {
			return nil, fmt.Errorf("scan reference excerpt: %w", err)
		}
		excerpts[fromID] = excerpt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read reference excerpts: %w", err)
	}
	return excerpts, nil
}

func storedExcerptsStatement() string {
	return `
		select first.from_id::text, first.block_id, first.excerpt from (
			select distinct on (l.from_id) l.from_id, l.block_id, d.excerpt, a.ref_key
			from text_links l
			join artifacts a on a.id = l.from_id
			join document_blocks d on d.artifact_id = l.from_id and d.block_id = l.block_id
			where ` + LinkedTo("l", "(select $1::text)", "(select $2::text)") + ` and l.from_kind = 'artifact' and l.from_id = any($4::uuid[])
			  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
			order by l.from_id, d.position, d.block_id
		) first
		where ` + VisibleKind("artifact", "first.ref_key", "$3") + `
		  and ` + VisibleKind("block", `first.ref_key || '#' || first.block_id`, "$3") + `
	`
}

func SetDocumentMentionExcerpts(ctx context.Context, q store.Queryer, who model.Actor, query Query, edges []Edge) error {
	documents := mentioningDocuments(edges)
	if len(documents) == 0 {
		return nil
	}
	stored, err := StoredExcerptsOf(ctx, q, who, query.Kind, query.ID, documents)
	if err != nil {
		return err
	}
	applyStoredExcerpts(edges, stored)
	return nil
}

func mentioningDocuments(edges []Edge) []string {
	var documents []string
	held := map[string]bool{}
	for _, edge := range edges {
		if isDocumentMention(edge.GraphEdge) && !held[edge.Node.ID] {
			held[edge.Node.ID] = true
			documents = append(documents, edge.Node.ID)
		}
	}
	return documents
}

func isDocumentMention(edge model.GraphEdge) bool {
	return edge.Kind == "mentions" && edge.Node.Kind == "artifact"
}

func applyStoredExcerpts(edges []Edge, stored map[string]model.GraphExcerpt) {
	for index := range edges {
		edge := &edges[index]
		if !isDocumentMention(edge.GraphEdge) {
			continue
		}
		if excerpt, found := stored[edge.Node.ID]; found {
			edge.ReplaceExcerpt(&excerpt, ExcerptSource{})
		}
	}
}
