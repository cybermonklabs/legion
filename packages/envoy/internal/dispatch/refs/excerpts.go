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
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
		select r.from_id, coalesce(r.excerpt_block_id, ''), r.excerpt_text from refs r
		cross join lateral ` + store.RowByKey(`artifacts`, `a`, `id`, store.CanonicalUUID(`r.from_id`)) + `
		where r.to_kind = (select $1::text) and r.to_id = (select $2::text) and r.from_kind = 'artifact'
		  and r.from_id = any($4)
		  and r.excerpt_text is not null and r.excerpt_version is not null
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		  and ` + citingDocumentNotOwedWhole + `
		  and ` + VisibleKind("artifact", "a.ref_key", "$3") + `
		  and ` + VisibleKind("block", `a.ref_key || '#' || r.excerpt_block_id`, "$3") + `
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
		select r.from_id, coalesce(r.excerpt_block_id, ''), r.excerpt_text from refs r
		join artifacts a on a.id = r.from_id::uuid
		where r.to_kind = (select $1::text) and r.to_id = (select $2::text) and r.from_kind = 'artifact'
		  and r.from_id = any($4)
		  and r.excerpt_text is not null and r.excerpt_version is not null
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		  and ` + citingDocumentNotOwedWhole + `
		  and ` + VisibleKind("artifact", "a.ref_key", "$3") + `
		  and ` + VisibleKind("block", `a.ref_key || '#' || r.excerpt_block_id`, "$3") + `
=======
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
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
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
