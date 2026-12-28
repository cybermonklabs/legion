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

// QueueSpecSources advances only heads whose answers include a changed source.
// A removed tie still changes the old requirement, so include both ends of
// newly written shaping relations as well as the links already in the store.
func QueueSpecSources(b *store.WriteBatch, keys []NodeKey, shaped []string) {
	if len(keys) == 0 && len(shaped) == 0 {
		return
	}
	var kinds, ids []string
	for _, key := range keys {
		kinds = append(kinds, key.Kind)
		ids = append(ids, key.ID)
	}
	b.Queue("advance specifications using changed sources", `with sources as materialized (
		select distinct * from unnest($1::text[],$2::text[]) v(kind,id)
	), affected as (
		select t.from_kind as kind,t.from_id as id from sources s cross join lateral (`+
		CurrentTupleRead(`t.from_kind,t.from_id,t.kind`, `t.from_kind,t.from_id,t.kind,t.asserted`,
			`t.to_kind=s.kind and t.to_id=s.id and t.kind in ('part_of','serves') and t.from_kind in ('requirement','check')`)+`) t
		where t.asserted
		union select 'requirement', t.to_id from sources s cross join lateral (`+
		CurrentTupleRead(`t.to_id`, `t.to_id,t.asserted`, `t.from_kind=s.kind and t.from_id=s.id and t.kind='shaped' and t.to_kind='requirement'`)+`) t
		where t.asserted
		union select 'requirement', unnest($3::text[])
	), locked as materialized (
		select h.issue_key from spec_query_heads h where h.issue_key in (
			select owner.to_id from affected a cross join lateral (`+
		currentRelationshipSQL(`a.kind`, `a.id`, TupleOfIssue, KindIssue)+`) owner
		) order by h.issue_key collate "C" for update
	)
	update spec_query_heads h set revision=revision+1 from locked l where h.issue_key=l.issue_key`, kinds, ids, shaped)
}

// SpecFactCounts counts append-only facts, including facts of removed nodes.
// A build without head support can append to an unmarked issue during a roll.
// The count reserves those revisions without giving a tuple sequence to a reader.
const SpecFactCounts = `select count(*) as total,
	count(*) filter (where t.xmin is distinct from pg_current_xact_id_if_assigned()::xid) as prior
	from (select distinct from_kind,from_id from graph_tuples
		where to_kind='issue' and to_id=$1 and kind='of_issue' and asserted and from_kind in ('check','requirement')) members
	join graph_tuples t on t.from_kind=members.from_kind and t.from_id=members.from_id`

func finishSpecWrites(ctx context.Context, tx pgx.Tx, issues []string) error {
	slices.Sort(issues)
	for _, issue := range slices.Compact(issues) {
		query, err := ReadSpec(ctx, tx, issue)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update spec_query_heads h set
			revision=h.revision+1+greatest(c.prior-h.fact_count,0),fact_count=c.total,digest=$2,definition=$3
			from (`+SpecFactCounts+`) c where h.issue_key=$1`, issue, SpecDigest(SpecRecord(query)), SpecDefinition)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("lost the locked specification of %s", issue)
		}
	}
	return nil
}
