package refs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const beforeReadsTimeout = time.Minute

const textsWithOldNames = `select distinct l.from_kind, l.from_id::text from text_links l where l.to_kind = any($1::text[])`

const openTextWithOldNames = `
	insert into table_copy_open (copy, kind, id, why, detail) values ('` + TextLinksCopy + `', $1, $2, 'to_build', 'names')
	on conflict (copy, kind, id) do nothing`

// OpenOldNames marks as open each text with a link to a part of a question, a part of a comment or a finding that
// text_links still holds under the kind of the release before, and says how many it marked. The copy builds an open
// text under the text's lock, so a save of the release before that takes the link away meanwhile is not undone. Each
// mark has a transaction of its own, because a save that waits for one mark can hold another.
func (c *TextLinks) OpenOldNames(ctx context.Context, pool *store.Pool) (texts int64, err error) {
	return writeForEachText(ctx, pool, "mark the texts whose links have a kind of the release before", openTextWithOldNames, textsWithOldNames, graphstore.PartFactKinds())
}

var documentsWithUnlistedLinks = `
	select distinct '` + graphstore.KindArtifact + `', r.artifact_id::text from block_refs r
	where r.node_kind is null and octet_length(r.from_node) <= 1024 and octet_length(r.to_id) <= 1024
		and r.to_types is not null and not block_ref_listed(r.to_types, r.to_id) and not ` + DocumentRetired("r.artifact_id")

const oweFormsOfText = `insert into refs_forms_owed (kind, id) values ($1, $2::uuid) on conflict (kind, id) do nothing`

// OweUnlistedLinks queues each document that the graph has not named yet and that links to a block of a type the
// link's attribute does not allow, and says how many it queued. The release before leaves such a link out of its
// answers by block_refs.to_types. text_links has no such column, so the links of the document are indexed again. The
// conditions on the length are those of the index block_refs_naming_no_node.
func (c *TextLinks) OweUnlistedLinks(ctx context.Context, pool *store.Pool) (documents int64, err error) {
	return writeForEachText(ctx, pool, "queue the documents with a link that no answer lists", oweFormsOfText, documentsWithUnlistedLinks)
}

func writeForEachText(ctx context.Context, pool *store.Pool, what, write, read string, args ...any) (written int64, err error) {
	var texts []linkedText
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(beforeReadsTimeout)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, read, args...)
		if err != nil {
			return err
		}
		texts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[linkedText])
		return err
	}); err != nil {
		return 0, fmt.Errorf("%s: read them: %w", what, err)
	}
	for _, text := range texts {
		tag, err := pool.Exec(ctx, write, text.Kind, text.ID)
		if err != nil {
			return written, fmt.Errorf("%s: write %s %s: %w", what, text.Kind, text.ID, err)
		}
		written += tag.RowsAffected()
	}
	return written, nil
}
