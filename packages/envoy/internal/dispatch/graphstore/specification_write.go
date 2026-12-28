package graphstore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The of_issue tuple of a new node isn't visible yet. Existing nodes can be
// changed with tuples alone, so resolve their owner from the current edge.
func queueSpecHeadLocks(b *store.WriteBatch, keys []NodeKey, changes map[NodeKey]*conversationChange) {
	var kinds, ids, owners, requirements []string
	for _, key := range keys {
		if IsConversationNode(key.Kind) {
			kinds = append(kinds, key.Kind)
			ids = append(ids, key.ID)
			owners = append(owners, changes[key].owner)
			if key.Kind == KindRequirement {
				requirements = append(requirements, key.ID)
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	record := b.SpecWriter(finishSpecWrites)
	b.Queue("lock the issue specification", `with incoming as (
		select coalesce(nullif(v.owner,''), (select to_id from (`+
		currentRelationshipSQL(`v.kind`, `v.id`, TupleOfIssue, KindIssue)+`) held)) as issue_key
		from unnest($1::text[],$2::text[],$3::text[]) v(kind,id,owner)
		union select issue_key from spec_query_requirement_sources where requirement_id=any($6::text[])
	)
	insert into spec_query_heads as h (issue_key,revision,digest,definition)
	select issue_key,0,$4,$5 from incoming order by issue_key collate "C"
	on conflict (issue_key) do update set revision=h.revision
	returning issue_key`, kinds, ids, owners, SpecDigest(nil), SpecDefinition, requirements).Query(func(rows pgx.Rows) error {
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

// A legacy writer can still append to an unmarked issue during a roll. Its
// requirement may also be displayed in a marked child. Each child needs its
// own count because its parent can reconcile first and its links can change.
const sourceFacts = `select count(*) as total,
	count(*) filter (where t.xmin is distinct from pg_current_xact_id_if_assigned()::xid) as prior
	from graph_tuples t where t.from_kind='requirement' and t.from_id=s.requirement_id`

// SpecFactCounts includes removed members. An external requirement contributes
// only facts added since the issue started displaying it, once per target.
const SpecFactCounts = `select count(*) as total,
	count(*) filter (where t.xmin is distinct from pg_current_xact_id_if_assigned()::xid) as prior,
	coalesce((select sum(greatest(f.total-s.fact_count,0))::bigint from spec_query_requirement_sources s
		cross join lateral (` + sourceFacts + `) f where s.issue_key=$1),0) as pending
	from (select distinct from_kind,from_id from graph_tuples
		where to_kind='issue' and to_id=$1 and kind='of_issue' and asserted and from_kind in ('check','requirement')) members
	join graph_tuples t on t.from_kind=members.from_kind and t.from_id=members.from_id`

func (q SpecQuery) externalRequirements() []string {
	local := make(map[string]bool, len(q.Requirements))
	for _, n := range q.Requirements {
		local[n.ID] = true
	}
	var ids []string
	for _, nodes := range [][]SpecNode{q.Requirements, q.Checks} {
		for _, n := range nodes {
			if n.ParentKind == KindRequirement && !local[n.ParentID] {
				ids = append(ids, n.ParentID)
			}
			for _, target := range n.ServedKeys {
				if target.Kind == KindRequirement && !local[target.ID] {
					ids = append(ids, target.ID)
				}
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// RefreshSpecHead holds the issue lock while replacing the displayed sources
// and accounting for earlier writes. A writer advances once for its own facts.
// Taking a snapshot alone only reconciles facts committed by older writers.
func RefreshSpecHead(ctx context.Context, tx pgx.Tx, issue string, query SpecQuery, writing bool) error {
	digest := SpecDigest(SpecRecord(query))
	var changed bool
	err := tx.QueryRow(ctx, `with prior_head as materialized (
		select digest from spec_query_heads where issue_key=$1
	), sources as materialized (
		select requirement_id, f.total, f.prior, s.fact_count, s.keep from (
			select requirement_id, fact_count, wanted.requirement_id is not null as keep
			from (select requirement_id,fact_count from spec_query_requirement_sources where issue_key=$1) held
			full join unnest($4::text[]) wanted(requirement_id) using (requirement_id)
		) s cross join lateral (`+sourceFacts+`) f
	), moved as (
		insert into spec_query_requirement_sources (issue_key,requirement_id,fact_count)
		select $1,requirement_id,total from sources where keep
		on conflict (issue_key,requirement_id) do update set fact_count=excluded.fact_count
		where spec_query_requirement_sources.fact_count<>excluded.fact_count
	), removed as (
		delete from spec_query_requirement_sources where issue_key=$1
		and requirement_id in (select requirement_id from sources where not keep)
	)
	update spec_query_heads h set revision=h.revision+$5::boolean::int+greatest(c.prior-h.fact_count,0)
		+coalesce((select sum(greatest(prior-fact_count,0))::bigint from sources where fact_count is not null),0),
		fact_count=c.total,digest=$2,definition=$3
		from (`+SpecFactCounts+`) c,prior_head p where h.issue_key=$1
		returning p.digest<>$2 and `+RequirementsAsNodesSQL("h.issue_key"),
		issue, digest, SpecDefinition, query.externalRequirements(), writing).Scan(&changed)
	if err != nil {
		return fmt.Errorf("update the locked specification of %s: %w", issue, err)
	}
	if writing && changed {
		return appendSpecDigest(ctx, tx, issue, digest)
	}
	return nil
}

func finishSpecWrites(ctx context.Context, tx pgx.Tx, issues []string) error {
	slices.Sort(issues)
	for _, issue := range slices.Compact(issues) {
		query, err := ReadSpec(ctx, tx, issue)
		if err != nil {
			return err
		}
		if err := RefreshSpecHead(ctx, tx, issue, query, true); err != nil {
			return err
		}
	}
	return nil
}

type specEventsKey struct{}

type specEvents struct {
	broker *events.Broker
	actor  model.Actor
	stored []model.Event
}

// WithSpecEvents captures the digest events the caller publishes after commit.
func WithSpecEvents(ctx context.Context, broker *events.Broker, actor model.Actor) (context.Context, func() []model.Event) {
	out := &specEvents{broker: broker, actor: actor.Recorded()}
	return context.WithValue(ctx, specEventsKey{}, out), func() []model.Event { return out.stored }
}

func appendSpecDigest(ctx context.Context, tx pgx.Tx, issue, digest string) error {
	var id, name string
	var version int
	var approved *int
	var approvedDigest *string
	err := tx.QueryRow(ctx, `select a.id::text,a.name,
		coalesce((select max(number) from artifact_versions where artifact_id=a.id),0),
		case when r.state='approved' and r.query_revision is not null then r.version end,
		case when r.state='approved' and r.query_revision is not null then r.content_sha256 end
		from artifacts a left join lateral (
			select state, version, query_revision, content_sha256 from artifact_reviews
			where artifact_id=a.id and `+store.CurrentReviewAuthoritySQL+`
			order by `+store.ReviewOrder+` limit 1
		) r on true where a.issue_key=$1 and a.is_primary`, issue).Scan(&id, &name, &version, &approved, &approvedDigest)
	if err != nil {
		return fmt.Errorf("read the reviewed specification of %s: %w", issue, err)
	}
	out, _ := ctx.Value(specEventsKey{}).(*specEvents)
	if out == nil {
		out = &specEvents{broker: events.NewBroker(), actor: model.Actor{Kind: "system", ID: "specification"}}
	}
	event, err := out.broker.Append(ctx, tx, model.Event{
		IssueKey: &issue, Type: "artifact.digest", Actor: out.actor,
		Payload: map[string]any{
			"artifact_id": id, "name": name, "version": version, "content_sha256": digest,
			"approval_current": approvedDigest != nil && *approvedDigest == digest,
			"approved_version": approved, "approved_sha256": approvedDigest,
		},
	})
	if err != nil {
		return err
	}
	out.stored = append(out.stored, event)
	return nil
}
