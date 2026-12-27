package graphstore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The of_issue tuple of a new node isn't visible yet. Existing nodes can be
// changed with tuples alone, so resolve their owner from the current edge.
func queueSpecHeadLocks(b *store.WriteBatch, keys []NodeKey, changes map[NodeKey]*conversationChange) {
	var kinds, ids, owners []string
	for _, key := range keys {
		if IsConversationNode(key.Kind) {
			kinds = append(kinds, key.Kind)
			ids = append(ids, key.ID)
			owners = append(owners, changes[key].owner)
		}
	}
	if len(ids) == 0 {
		return
	}
	record := b.SpecWriter(finishSpecWrites)
	b.Queue("lock the issue specification", `with incoming as (
		select distinct coalesce(nullif(v.owner,''), (select to_id from (`+
		currentRelationshipSQL(`v.kind`, `v.id`, TupleOfIssue, KindIssue)+`) held)) as issue_key
		from unnest($1::text[],$2::text[],$3::text[]) v(kind,id,owner)
	)
	insert into spec_query_heads as h (issue_key,revision,digest,definition)
	select issue_key,0,$4,$5 from incoming order by issue_key collate "C"
	on conflict (issue_key) do update set revision=h.revision
	returning issue_key`, kinds, ids, owners, SpecDigest(nil), SpecDefinition).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var issue string
			if err := rows.Scan(&issue); err != nil {
				return err
			}
			record(issue)
		}
		return rows.Err()
	})
}

func finishSpecWrites(ctx context.Context, tx pgx.Tx, issues []string) error {
	slices.Sort(issues)
	for _, issue := range slices.Compact(issues) {
		query, err := ReadSpec(ctx, tx, issue)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update spec_query_heads set revision=revision+1,digest=$2,definition=$3
			where issue_key=$1`, issue, SpecDigest(SpecRecord(query)), SpecDefinition)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("lost the locked specification of %s", issue)
		}
	}
	return nil
}
