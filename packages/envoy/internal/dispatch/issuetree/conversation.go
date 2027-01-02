package issuetree

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ConversationLimit is the most nodes one page of the conversation view holds, and
// ConversationBytes the most bytes its answer holds.
const (
	ConversationLimit = 200
	ConversationBytes = 2000000
)

// ConversationPage is one page of an issue's conversation as one reader sees it: up to the
// limit's nodes in pre-order from the page's start (Nodes), and how many nodes the walk lists from
// that start to its end (Listed). Found is false where the page was to start after a node the
// issue's tree does not list for this reader, one it no longer holds or one the reader may not
// see alike. Placement is the last sequence number of the tuples that place the issue's
// requirements and checks (of_issue, part_of, rank): a page read after a page with another
// Placement may lose or repeat nodes.
type ConversationPage struct {
	Nodes     []displaymodel.IssueTreeNode
	Listed    int
	Found     bool
	Placement int64
}

const (
	conversationPostKinds   = `'ask', 'comment'`
	conversationPlacedKinds = conversationPostKinds + `, '` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `'`
	conversationParentKinds = conversationPlacedKinds + `, '` + graphstore.KindConstraint + `'`
	conversationUnderKinds  = `'` + graphstore.KindIssue + `', '` + graphstore.KindMessage + `', ` + conversationParentKinds
)

func conversationNodeSeen(alias string) string {
	return refs.VisibleRow(alias, "$2") + ` and ` + access.ProjectClause(alias+`.project_key`, "$3")
}

func conversationNodeShown(alias string) string {
	return conversationNodeSeen(alias) + ` and (` + alias + `.state <> '` + graphstore.StateGone + `' or ` + alias + `.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
			and not ` + conversationWithdrawn(alias) + `)`
}

func conversationMoved(kind, id string) string {
	return `exists (select from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.asserted`,
		`t.from_kind = `+kind+` and t.from_id = `+id+` and t.kind = '`+graphstore.TupleMovedTo+`'`) + `) moved where moved.asserted)`
}

func conversationLinkedNode(alias, also string) string {
	return `exists (select from graph_nodes ln where ln.kind = ` + alias + `.to_kind and ln.id = ` + alias + `.to_id` + also + `
		and ` + refs.VisibleRow("ln", "$5") + ` and ` + access.ProjectClause(`ln.project_key`, "$6") + `)`
}

// ConversationHoldsNodeSQL is true where the conversation read of the issue bound at $1 lists a
// requirement or a check for the reader whose credential is bound at $2 and whose viewer at $3: a
// node of the issue's current, asserted of_issue that the read shows (conversationNodeShown), where
// neither it nor a node it stands under became another item by a change of its kind (a current
// moved_to out of it). The issue read answers it as conversation_nodes.
var ConversationHoldsNodeSQL = `exists (
	select from (` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TupleOfIssue+`'
		and t.from_kind in ('`+graphstore.KindRequirement+`', '`+graphstore.KindCheck+`')`) + `) o
	join graph_nodes n on n.kind = o.from_kind and n.id = o.from_id
	where o.asserted and ` + conversationNodeShown("n") + ` and not exists (
		with recursive above(kind, id) as (
			select n.kind, n.id
			union
			select parent.kind, parent.id from above a
			cross join lateral (` + ConversationParentSQL("a.kind", "a.id") + `) parent
		)
		select from above where ` + conversationMoved("above.kind", "above.id") + `))`

func conversationNodeWithdrawn(alias string) string {
	return `(case when ` + alias + `.state = '` + graphstore.StateGone + `' and ` + alias + `.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
			then ` + conversationNodeSeen(alias) + ` and ` + conversationWithdrawn(alias) + ` else false end)`
}

func conversationRetracted(resolution string) string {
	return `coalesce((` + resolution + `)->>'kind' = '` + askRetracted + `', false)`
}

func conversationWithdrawn(alias string) string {
	return `coalesce((select s.to_id = '` + graphstore.StateGone + `' and ` + graphstore.SameWriterSQL(alias+`.made_by`, `s.who`) + `
		from (
			select s.to_id, ` + store.TupleWriterSQL("s") + ` as who from graph_tuples s
			where s.from_kind = ` + alias + `.kind and s.from_id = ` + alias + `.id and s.kind = '` + graphstore.AttributeState + `'
				and s.to_kind = '` + graphstore.KindValue + `'
			order by s.seq desc limit 1
		) s), false)`
}

func conversationPost(kind, id, of string) string {
	return `(case when ` + kind + ` = '` + of + `' then ` + id + ` end)::uuid`
}

func wantedID(value string) string { return `(select ` + value + ` as id offset 0) wanted` }

func postIDs(kind, id string) string {
	return `(select ` + conversationPost(kind, id, "comment") + ` as comment_id, ` + conversationPost(kind, id, "ask") + ` as ask_id offset 0) post`
}

// ConversationParentSQL reads the node the conversation read stands the post or node kind/id under,
// as kind, id and placed: the comment a comment answers or replies to, else the ask it answers,
// else the node its current part_of names (graphstore.PostKindSQL), placed. It reads no row for a
// root with no place of its own, which the read stands under the issue.
func ConversationParentSQL(kind, id string) string {
	return `select above.kind, above.id, above.placed from (
		select 'comment'::text as kind, coalesce(c.answers, c.reply_to)::text as id, false as placed, null::bigint as seq
		from ` + wantedID(conversationPost(kind, id, "comment")) + ` join comments c on c.id = wanted.id
		where coalesce(c.answers, c.reply_to) is not null
		union all
		select 'ask', c.ask_id::text, false, null
		from ` + wantedID(conversationPost(kind, id, "comment")) + ` join comments c on c.id = wanted.id
		where c.answers is null and c.reply_to is null and c.ask_id is not null
		union all
		select ` + graphstore.PostKindSQL("placed.to_kind") + `, placed.to_id, true, placed.seq from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = `+store.SearchValue(kind)+` and t.from_id = `+store.SearchValue(id)+` and t.kind = '`+graphstore.TuplePartOf+`'
				and t.to_kind <> '`+graphstore.KindValue+`' and t.to_kind in (`+conversationUnderKinds+`)`) + `
		) placed
		where placed.asserted
	) above
	order by above.placed, above.seq desc
	limit 1`
}

func conversationChildren(kind, id string) string {
	return `select 'comment'::text as kind, r.id::text as id, false as placed
		from ` + wantedID(conversationPost(kind, id, "comment")) + ` join comments r on r.answers = wanted.id
		union all
		select 'comment', r.id::text, false
		from ` + wantedID(conversationPost(kind, id, "comment")) + ` join comments r on r.reply_to = wanted.id
		where r.answers is null
		union all
		select 'comment', r.id::text, false
		from ` + wantedID(conversationPost(kind, id, "ask")) + ` join comments r on r.ask_id = wanted.id
		where r.answers is null and r.reply_to is null
		union all
		select placed.from_kind, placed.from_id, true from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = any(`+graphstore.PostKindsSQL(kind)+`) and t.to_id = `+store.SearchValue(id)+` and t.kind = '`+graphstore.TuplePartOf+`'
				and t.to_kind <> '`+graphstore.KindValue+`' and t.from_kind in (`+conversationPlacedKinds+`)`) + `
		) placed
		where placed.asserted and ` + kind + ` in (` + conversationParentKinds + `)
			and exists (select from (` + ConversationParentSQL("placed.from_kind", "placed.from_id") + `) above
				where above.placed and above.kind = ` + kind + ` and above.id = ` + id + `)`
}

func conversationKey(alias string) string {
	return `(` + graphstore.SiblingPlaceSQL(alias+`.rank`, alias+`.made_at`, alias+`.id`) + ` || chr(1) || ` + alias + `.id || '/' || ` + alias + `.kind)`
}

var conversationWalk = `with recursive owned as materialized (
	select n.kind, n.id
	from (` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TupleOfIssue+`'
		and t.from_kind in ('`+graphstore.KindRequirement+`', '`+graphstore.KindCheck+`')`) + `) o
	join graph_nodes n on n.kind = o.from_kind and n.id = o.from_id
	where o.asserted and ` + conversationNodeSeen("n") + `
), up(kind, id) as (
	select owned.kind, owned.id from owned
	union
	select above.kind, above.id from up u
	cross join lateral (` + ConversationParentSQL("u.kind", "u.id") + `) above
	where above.kind <> '` + graphstore.KindIssue + `'
), roots as (
	select placed.from_kind as kind, placed.from_id as id, true as placed
	from (` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TuplePartOf+`'
		and t.from_kind in (`+conversationPostKinds+`, '`+graphstore.KindConstraint+`')`) + `) placed
	where placed.asserted and exists (select from (` + ConversationParentSQL("placed.from_kind", "placed.from_id") + `) above
		where above.kind = '` + graphstore.KindIssue + `' and above.id = $1)
	union all
	select u.kind, u.id, false from up u
	where u.kind in (` + conversationPostKinds + `) and not exists (` + ConversationParentSQL("u.kind", "u.id") + `)
), walk(kind, id, parent_kind, parent_id, placed) as (
	select r.kind, r.id, '` + graphstore.KindIssue + `'::text, $1::text, r.placed from roots r
	where case r.kind
		when 'comment' then exists (select from ` + wantedID("r.id::uuid") + ` join comments c on c.id = wanted.id where c.issue_key = $1)
		when 'ask' then exists (select from ` + wantedID("r.id::uuid") + `
			join ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` a on a.id = wanted.id where a.issue_key = $1)
		else true
	end and not ` + conversationMoved("r.kind", "r.id") + `
	union
	select below.kind, below.id, w.kind, w.id, below.placed from walk w
	cross join lateral (` + conversationChildren("w.kind", "w.id") + `) below
	where not ` + conversationMoved("below.kind", "below.id") + `
), facts as (
	select w.kind, w.id, w.parent_kind, w.parent_id, w.placed, held.made_at, ranked.rank, held.shown, held.removed
	from walk w
	cross join lateral (
		select c.created_at as made_at, c.deleted_at is null and ` + refs.VisibleKind("comment", "c.id::text", "$2") + ` as shown,
			c.deleted_at is not null and ` + refs.VisibleKind("comment", "c.id::text", "$2") + ` as removed
		from ` + wantedID(conversationPost("w.kind", "w.id", "comment")) + ` join comments c on c.id = wanted.id
		union all
		select a.created_at, gate.seen and not gate.retracted, gate.seen and gate.retracted
		from ` + wantedID(conversationPost("w.kind", "w.id", "ask")) + `
		join ` + askrows.Judged(askrows.ID, askrows.CreatedAt, askrows.Resolution) + ` a on a.id = wanted.id
		cross join lateral (select ` + refs.VisibleKind("ask", "a.id::text", "$2") + ` as seen, ` + conversationRetracted("a.resolution") + ` as retracted) gate
		union all
		select n.made_at, ` + conversationNodeShown("n") + `, ` + conversationNodeWithdrawn("n") + `
		from graph_nodes n
		where w.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `', '` + graphstore.KindConstraint + `') and n.kind = w.kind and n.id = w.id
	) held
	left join lateral (
		select case when v.asserted then v.to_id end as rank from graph_tuples v
		where v.from_kind = w.kind and v.from_id = w.id and v.kind = '` + graphstore.AttributePlace + `' and v.to_kind = '` + graphstore.KindValue + `'
		order by v.seq desc limit 1
	) ranked on true
), placement as (
	select coalesce(max(greatest(o.seq, coalesce(moved.seq, 0))), 0) as mark
	from graph_tuples o
	left join lateral (
		select max(p.seq) as seq from graph_tuples p
		where p.from_kind = o.from_kind and p.from_id = o.from_id and p.kind in ('` + graphstore.TuplePartOf + `', '` + graphstore.AttributePlace + `')
	) moved on true
	where o.to_kind = '` + graphstore.KindIssue + `' and o.to_id = $1 and o.kind = '` + graphstore.TupleOfIssue + `' and o.from_kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
)
select placement.mark, ` + conversationSuperseded + `, f.kind, f.id, f.parent_kind, f.parent_id, f.placed, f.shown, f.removed, ` + conversationKey("f") + `
from placement
left join facts f on true`

var conversationBodies = `select k.position, k.kind, k.id,
	coalesce(c.body, a.question, held.stated->>'` + graphstore.AttributeText + `', ` + refs.StandingTextSQL("n", "$5") + `, ''),
	coalesce(n.supertag, k.kind), case when c.deleted_at is not null then '` + stateDeleted + `'
		when retraction.retracted then '` + stateWithdrawn + `'
		when n.state = '` + graphstore.StateGone + `' then
			case when ` + conversationWithdrawn("n") + ` then '` + stateWithdrawn + `' else '` + stateRejected + `' end
		else coalesce(n.state, 'live') end,
	coalesce(n.visibility, 'project'),
	coalesce(c.created_at, a.created_at, n.made_at),
	coalesce(c.author, a.author, n.made_by), c.edited_at,
	coalesce(n.attributes, '{}'::jsonb), coalesce(held.stated, '{}'::jsonb),
	a.row_state, a.row_answer, a.node_answer, a.first_answered_at_text, a.resolution,
	served.addresses, informed.addresses,
	case k.kind when '` + graphstore.KindComment + `' then c.deleted_at is null when '` + graphstore.KindAsk + `' then coalesce(a.kind <> 'approval', false) else false end,
	coalesce(above.words, ''), above.author,
	c.anchor is not null, coalesce(c.anchor->>'quote', ''), document.issue_key, document.project_key, document.session_id,
	document.slug, document.kind, document.is_primary, document.seen, document.gone,
	coalesce(removal.who, retraction.who), coalesce(removal.at, retraction.at),
	c.deleted_at, c.deleted_by,
	responds.to_kind, responds.to_id
	from unnest($1::text[], $2::text[], $3::text[], $4::text[]) with ordinality k(kind, id, above_kind, above_id, position)
	left join graph_nodes n on n.kind = k.kind and n.id = k.id
	cross join lateral ` + postIDs("k.kind", "k.id") + `
	left join comments c on c.id = post.comment_id
	left join ` + askrows.Judged(askrows.ID, askrows.Question, askrows.Author, askrows.CreatedAt, askrows.Kind,
	askrows.RowState, askrows.RowAnswer, askrows.NodeAnswer, askrows.FirstAnsweredAtText, askrows.Resolution) + ` a on a.id = post.ask_id
	left join lateral (
		select ` + store.TupleWriterSQL("s") + ` as who, s.at from graph_tuples s
		where n.state = '` + graphstore.StateGone + `' and s.from_kind = n.kind and s.from_id = n.id
			and s.kind = '` + graphstore.AttributeState + `' and s.to_kind = '` + graphstore.KindValue + `'
		order by s.seq desc limit 1
	) removal on true
	left join lateral (
		select true as retracted, a.resolution->'actor' as who, (a.resolution->>'at')::timestamptz as at
		where a.id is not null and a.resolution->>'kind' = '` + askRetracted + `'
	) retraction on true
	left join lateral (
		select d.issue_key, coalesce(d.project_key, '') as project_key, d.session_id, d.slug, d.kind, d.is_primary,
			` + refs.VisibleKind("artifact", "d.ref_key", "$5") + ` and ` + access.DocumentClause("d", "$6") + ` as seen,
			` + refs.DocumentRetired("d.id") + ` or exists (select from artifact_deletions gone
				where gone.artifact_id = d.id and gone.deleted_at is not null) as gone
		from ` + wantedID(store.CastableUUID(`c.anchor->>'artifact_id'`)) + ` join artifacts d on d.id = wanted.id
		where c.anchor is not null
	) document on true
	left join lateral (
		select jsonb_object_agg(v.kind, v.to_id) as stated from (
			select distinct on (t.kind) t.kind, t.to_id, t.asserted from graph_tuples t
			where k.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
				and t.from_kind = k.kind and t.from_id = k.id and t.to_kind = '` + graphstore.KindValue + `'
			order by t.kind, t.seq desc
		) v where v.asserted
	) held on true
	left join lateral (
		select array_agg('dispatch://' || s.to_kind || '/' || s.to_id order by s.seq) as addresses from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
	`k.kind = '`+graphstore.KindCheck+`' and t.from_kind = k.kind and t.from_id = k.id and t.kind = 'serves'
				and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) s where s.asserted
	) served on true
	left join lateral (
		select array_agg(case when s.to_kind in ('` + graphstore.KindConstraint + `', '` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
			then 'dispatch://' || s.to_kind || '/' || s.to_id
			else 'dispatch://' || $7::text || '/' || s.to_kind || '/' || s.to_id end order by s.seq) as addresses from (
			select coalesce(moved.kind, named.to_kind) as to_kind, coalesce(moved.id, named.to_id) as to_id, min(named.seq) as seq from (
				select ` + graphstore.PostKindSQL("held.to_kind") + ` as to_kind, held.to_id, held.seq from (
					` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
	`k.kind = '`+graphstore.KindRequirement+`' and t.from_kind = k.kind and t.from_id = k.id and t.kind = '`+graphstore.TupleInformedBy+`'
					and t.to_kind <> '`+graphstore.KindValue+`'`) + `
				) held where held.asserted
			) named
			cross join lateral public.item_moved_to(named.to_kind, named.to_id) moved
			group by 1, 2
		) s where case s.to_kind
			when 'ask' then exists (select from ` + wantedID("s.to_id::uuid") + ` join ` + askrows.Judged(askrows.ID) + ` ia on ia.id = wanted.id)
				and ` + refs.VisibleKind("ask", "s.to_id", "$5") + `
			when 'comment' then exists (select from ` + wantedID("s.to_id::uuid") + ` join comments ic on ic.id = wanted.id where ic.deleted_at is null)
				and ` + refs.VisibleKind("comment", "s.to_id", "$5") + `
			when '` + graphstore.KindConstraint + `' then ` + refs.VisibleKind(graphstore.KindConstraint, "s.to_id", "$5") + `
			when '` + graphstore.KindRequirement + `' then ` + conversationLinkedNode("s", ` and ln.state <> '`+graphstore.StateGone+`'`) + `
			when '` + graphstore.KindCheck + `' then ` + conversationLinkedNode("s", ` and ln.state <> '`+graphstore.StateGone+`'`) + `
			else false
		end
	) informed on true
	left join lateral (
		select case k.above_kind
			when '` + graphstore.KindIssue + `' then (select i.title from issues i where i.key = k.above_id)
			when 'comment' then (select pc.body from ` + wantedID("k.above_id::uuid") + ` join comments pc on pc.id = wanted.id)
			when 'ask' then (select pa.question from ` + wantedID("k.above_id::uuid") + `
				join ` + askrows.Judged(askrows.ID, askrows.Question) + ` pa on pa.id = wanted.id)
			when '` + graphstore.KindConstraint + `' then (select ` + refs.StandingTextSQL("pn", "$5") + `
				from graph_nodes pn where pn.kind = k.above_kind and pn.id = k.above_id)
			else (select case when pv.asserted then pv.to_id end from graph_tuples pv
				where pv.from_kind = k.above_kind and pv.from_id = k.above_id and pv.kind = '` + graphstore.AttributeText + `'
					and pv.to_kind = '` + graphstore.KindValue + `'
				order by pv.seq desc limit 1)
		end as words,
		case k.above_kind
			when 'comment' then (select pc.author from ` + wantedID("k.above_id::uuid") + ` join comments pc on pc.id = wanted.id)
		end as author
	) above on true
	left join lateral (
		select s.to_kind, s.to_id from (
			select coalesce(moved.kind, r.to_kind) as to_kind, coalesce(moved.id, r.to_id) as to_id
			from (` + graphstore.RespondsToSQL("k.kind", "k.id") + `) r
			cross join lateral public.item_moved_to(r.to_kind, r.to_id) moved
		) s
		where k.kind in ('` + graphstore.KindAsk + `', '` + graphstore.KindComment + `') and case s.to_kind
			when '` + graphstore.KindAsk + `' then ` + refs.VisibleKind(graphstore.KindAsk, "s.to_id", "$5") + `
			when '` + graphstore.KindComment + `' then ` + refs.VisibleKind(graphstore.KindComment, "s.to_id", "$5") + `
			when '` + graphstore.KindRequirement + `' then ` + conversationLinkedNode("s", "") + `
			when '` + graphstore.KindCheck + `' then ` + conversationLinkedNode("s", "") + `
			else false end
	) responds on true
	order by k.position`

var conversationRevisions = `select k.kind || '/' || k.id,
	coalesce(case when k.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `', '` + graphstore.KindSupersession + `')
		then ` + graphstore.NodeRevisionSQL("k.kind", "k.id") + ` end, ''),
	coalesce(case k.kind when '` + graphstore.KindComment + `' then ` + refs.WordsRevisionSQL(refs.ItemComment, "post.comment_id") + `
		when '` + graphstore.KindAsk + `' then ` + refs.WordsRevisionSQL(refs.ItemAsk, "post.ask_id") + ` end, '')
	from unnest($1::text[], $2::text[]) k(kind, id)
	cross join lateral ` + postIDs("k.kind", "k.id")

const (
	stateRejected  = "rejected"
	stateWithdrawn = "withdrawn"
	stateDeleted   = "deleted"
	askRetracted   = "retracted"
)

type conversationRow struct {
	kind, id, aboveKind, aboveID string
	children                     int
	under                        string
}

type conversationWalked struct {
	kind, id, parentKind, parentID, key string
	placed, shown, removed              bool
}

type conversationVisit struct {
	node, parent        int
	listed, holds, spec bool
}

// ConversationProjection gives the text a reader may see of a post by author: the stored text, or
// that text with what the reader may not see taken out.
type ConversationProjection func(author model.Actor, text string) string

// Conversation reads one page of the issue's conversation (displaymodel.IssueTreeRead, view
// conversation): its nodes after the node after names, or from the first where after is nil, at
// most limit of them, each with the node it stands under, the issue where it stands under no node.
// Each post's text, and the text of the post a node stands under, passes through project.
//
// The walk starts at the roots of the tree and follows each node's children by their indexes, so
// its cost follows the size of the tree and not of the issue. A root stands under the issue by a
// current part_of, or is an ask or a root comment with no place of its own that a listed
// requirement or check of the issue stands under, found upward from the issue's requirements and
// checks. Below a node stand the asks, comments, requirements and checks whose current part_of
// names it, and its replies by reply_to, answers and ask_id.
// A requirement or a check its own writer withdrew, an ask that was retracted and a comment that
// was deleted are listed while a listed node stands under them, and left out with nothing under
// them. A node that became another item by a change of its kind (a current moved_to out of it) is
// left out with all that stands under it: the item it became stands in its place, and a
// responds_to or an informed_by that names it names that item, the last of a chain of such changes
// (item_moved_to). The roots, and the children of each node, stand in one order: by the rank
// of each where its writer gave it a place, and by when it was made where it has none, compared
// byte by byte.
//
// A supersession is no row. It is read, by a statement of its own, only where the issue has one, and
// named on the rows of its branch. A row in several branches names one that holds before one that waits,
// and then the one with the fewest rows, which is the nearest where one branch lies in the other.
func (s *StoreSource) Conversation(ctx context.Context, after *displaymodel.IssueTreeEnd, limit int, project ConversationProjection) (ConversationPage, error) {
	rows, err := s.q.Query(ctx, conversationWalk, s.issue, s.actor, s.viewer)
	if err != nil {
		return ConversationPage{}, fmt.Errorf("walk the conversation of %s: %w", s.issue, err)
	}
	defer rows.Close()
	var page ConversationPage
	var superseded bool
	var walked []conversationWalked
	for rows.Next() {
		var kind, id, parentKind, parentID, key *string
		var placed, shown, removed *bool
		if err := rows.Scan(&page.Placement, &superseded, &kind, &id, &parentKind, &parentID, &placed, &shown, &removed, &key); err != nil {
			return ConversationPage{}, fmt.Errorf("read the conversation walk of %s: %w", s.issue, err)
		}
		if kind == nil || id == nil || parentKind == nil || parentID == nil || key == nil {
			continue
		}
		walked = append(walked, conversationWalked{kind: *kind, id: *id, parentKind: *parentKind, parentID: *parentID, key: *key,
			placed: placed != nil && *placed, shown: shown != nil && *shown, removed: removed != nil && *removed})
	}
	if err := rows.Err(); err != nil {
		return ConversationPage{}, err
	}
	rows.Close()
	order := s.conversationOrder(walked)
	start := 0
	page.Found = after == nil
	if after != nil {
		for index, row := range order {
			if row.kind == graphstore.PostKind(after.Kind) && row.id == after.ID && row.aboveKind != "" {
				start, page.Found = index+1, true
				break
			}
		}
		if !page.Found {
			return page, nil
		}
	}
	var listed []conversationRow
	for _, row := range order[start:] {
		if row.aboveKind == "" {
			continue
		}
		page.Listed++
		if len(listed) < limit {
			listed = append(listed, row)
		}
	}
	var marks []conversationSupersession
	if superseded {
		if marks, err = s.supersessions(ctx); err != nil {
			return page, err
		}
	}
	revisions, err := s.conversationRevisions(ctx, listed, marks)
	if err != nil {
		return page, err
	}
	page.Nodes, err = s.conversationNodes(ctx, listed, revisions, project)
	if err == nil {
		supersede(page.Nodes, marks, revisions)
	}
	return page, err
}

func (s *StoreSource) conversationOrder(walked []conversationWalked) []conversationRow {
	type end struct{ kind, id string }
	below := map[end][]int{}
	for index, node := range walked {
		parent := end{node.parentKind, node.parentID}
		below[parent] = append(below[parent], index)
	}
	for _, children := range below {
		slices.SortFunc(children, func(a, b int) int { return strings.Compare(walked[a].key, walked[b].key) })
	}
	issue := end{graphstore.KindIssue, s.issue}
	var visits, stack []conversationVisit
	push := func(of end, parent int) {
		children := below[of]
		for at := len(children) - 1; at >= 0; at-- {
			stack = append(stack, conversationVisit{node: children[at], parent: parent})
		}
	}
	push(issue, -1)
	seen := map[end]bool{}
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		node := walked[top.node]
		here := end{node.kind, node.id}
		if seen[here] {
			continue
		}
		seen[here] = true
		visits = append(visits, top)
		push(here, len(visits)-1)
	}
	for index := len(visits) - 1; index >= 0; index-- {
		visit := &visits[index]
		node := walked[visit.node]
		visit.listed = node.shown || node.removed && visit.holds
		if visit.parent >= 0 {
			parent := &visits[visit.parent]
			parent.holds = parent.holds || visit.listed || visit.holds
			parent.spec = parent.spec || visit.spec || visit.listed && (node.kind == graphstore.KindRequirement || node.kind == graphstore.KindCheck)
		}
	}
	order := make([]conversationRow, len(visits))
	drawn := make([]end, len(visits))
	counts := map[end]int{}
	for index, visit := range visits {
		node := walked[visit.node]
		here := end{node.kind, node.id}
		order[index] = conversationRow{kind: node.kind, id: node.id}
		above := issue
		if visit.parent >= 0 {
			above = drawn[visit.parent]
		} else if !node.placed && !visit.spec {
			above = end{}
		}
		drawn[index] = above
		if !visit.listed || above == (end{}) {
			continue
		}
		order[index].aboveKind, order[index].aboveID = above.kind, above.id
		counts[above]++
		if node.placed && (node.kind == graphstore.KindAsk || node.kind == graphstore.KindComment) &&
			above == (end{node.parentKind, node.parentID}) {
			order[index].under = ConversationAddress(s.issue, node.parentKind, node.parentID)
		}
		drawn[index] = here
	}
	for index := range order {
		order[index].children = counts[end{order[index].kind, order[index].id}]
	}
	return order
}

// ConversationAddress is the canonical dispatch:// address of the node kind/id of the issue's
// conversation tree, or "" for a kind that stands in no tree.
func ConversationAddress(issue, kind, id string) string {
	switch kind {
	case graphstore.KindIssue:
		return "dispatch://" + id
	case graphstore.KindAsk, graphstore.KindComment:
		return "dispatch://" + issue + "/" + kind + "/" + id
	case graphstore.KindRequirement, graphstore.KindCheck:
		return "dispatch://" + kind + "/" + id
	}
	return ""
}

type conversationRevision struct{ node, words string }

func (s *StoreSource) conversationRevisions(ctx context.Context, listed []conversationRow, marks []conversationSupersession) (map[string]conversationRevision, error) {
	if len(listed) == 0 {
		return nil, nil
	}
	var kinds, ids []string
	for _, row := range listed {
		kinds, ids = append(kinds, row.kind), append(ids, row.id)
	}
	for _, m := range marks {
		kinds, ids = append(kinds, graphstore.KindSupersession), append(ids, m.mark.ID)
	}
	revisions := make(map[string]conversationRevision, len(ids))
	err := store.AsOwnerIn(ctx, s.q, store.OwnerReadsNodeRevisions, func(q store.Queryer) error {
		rows, err := q.Query(ctx, conversationRevisions, kinds, ids)
		if err != nil {
			return err
		}
		var row string
		var held conversationRevision
		_, err = pgx.ForEachRow(rows, []any{&row, &held.node, &held.words}, func() error {
			revisions[row] = held
			return nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the revisions of the conversation of %s: %w", s.issue, err)
	}
	return revisions, nil
}

func (s *StoreSource) conversationNodes(ctx context.Context, listed []conversationRow, revisions map[string]conversationRevision, project ConversationProjection) ([]displaymodel.IssueTreeNode, error) {
	nodes := make([]displaymodel.IssueTreeNode, len(listed))
	if len(listed) == 0 {
		return nodes, nil
	}
	kinds, ids, aboveKinds, aboveIDs := make([]string, len(listed)), make([]string, len(listed)), make([]string, len(listed)), make([]string, len(listed))
	for i, row := range listed {
		kinds[i], ids[i], aboveKinds[i], aboveIDs[i] = row.kind, row.id, row.aboveKind, row.aboveID
	}
	rows, err := s.q.Query(ctx, conversationBodies, kinds, ids, aboveKinds, aboveIDs, s.actor, s.viewer, s.issue)
	if err != nil {
		return nil, fmt.Errorf("read the conversation nodes of %s: %w", s.issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var position int
		var kind, id, text, supertag, state, visibility, aboveWords string
		var madeAt *time.Time
		var editedAt, removedAt, deletedAt *time.Time
		var author, aboveAuthor, attributes, values, answer, nodeAnswer, resolution, removedBy, deletedBy []byte
		var askState, firstAnswered, respondsKind, respondsID *string
		var editable bool
		var serves, informedBy []string
		var on conversationAnchor
		if err := rows.Scan(&position, &kind, &id, &text, &supertag, &state, &visibility, &madeAt, &author, &editedAt,
			&attributes, &values, &askState, &answer, &nodeAnswer, &firstAnswered, &resolution, &serves, &informedBy, &editable, &aboveWords, &aboveAuthor,
			&on.anchored, &on.quote, &on.issue, &on.project, &on.session, &on.slug, &on.kind, &on.primary, &on.seen, &on.gone,
			&removedBy, &removedAt, &deletedAt, &deletedBy, &respondsKind, &respondsID); err != nil {
			return nil, fmt.Errorf("read a conversation node of %s: %w", s.issue, err)
		}
		who, err := conversationActor(author)
		if err != nil {
			return nil, fmt.Errorf("decode the author of %s/%s: %w", kind, id, err)
		}
		above, err := conversationActor(aboveAuthor)
		if err != nil {
			return nil, fmt.Errorf("decode the author of the post above %s/%s: %w", kind, id, err)
		}
		row := listed[position-1]
		n := displaymodel.IssueTreeNode{
			Kind: kind, ID: id, Supertag: supertag, Role: "tree", State: state, Visibility: visibility,
			MadeAt: madeAt, EditedAt: editedAt, Text: project(who, text), ChildCount: row.children, Serves: serves,
			Author: []model.Actor{}, Attributes: map[string]string{}, InformedBy: informedBy,
			Parent: &displaymodel.IssueTreeParent{Kind: row.aboveKind, ID: row.aboveID, Supertag: row.aboveKind,
				FirstLine: strings.TrimSpace(contracts.FirstNonEmptyLine(project(above, aboveWords)))},
			On: on.place(), Under: row.under,
		}
		if state == stateRejected || state == stateWithdrawn {
			by, err := conversationActor(removedBy)
			if err != nil {
				return nil, fmt.Errorf("decode who made %s/%s gone: %w", kind, id, err)
			}
			var remover *model.Actor
			if by.Kind != "" {
				remover = &by
			}
			if state == stateRejected {
				n.RejectedBy, n.RejectedAt = remover, removedAt
			} else {
				n.WithdrawnBy, n.WithdrawnAt = remover, removedAt
			}
		}
		if state == stateDeleted {
			by, err := conversationActor(deletedBy)
			if err != nil {
				return nil, fmt.Errorf("decode who deleted %s/%s: %w", kind, id, err)
			}
			n.Text, n.DeletedAt = "", deletedAt
			if by.Kind != "" {
				n.DeletedBy = &by
			}
		}
		held := revisions[kind+"/"+id]
		n.Revision = held.node
		if editable {
			n.WordsRevision = held.words
		}
		if respondsKind != nil && respondsID != nil {
			n.RespondsTo = ConversationAddress(s.issue, *respondsKind, *respondsID)
		}
		if who.Kind != "" {
			n.Author = append(n.Author, who)
		}
		if err := conversationAttributes(&n, attributes, values); err != nil {
			return nil, err
		}
		if askState != nil {
			ask, err := asks.ReadAnswer(id, *askState, answer, nodeAnswer)
			if err != nil {
				return nil, err
			}
			if ask.State != asks.StateOpen {
				n.WordsRevision = ""
			}
			if current := ask.Answer; current != nil {
				selected := current.Selected
				if selected == nil {
					selected = []string{}
				}
				first := current.At
				if firstAnswered != nil {
					if first, err = time.Parse(time.RFC3339Nano, *firstAnswered); err != nil {
						return nil, fmt.Errorf("read when ask %s was first answered: %w", id, err)
					}
				}
				n.Answer = &displaymodel.IssueTreeAnswer{
					By: model.Actor{Kind: "user", ID: current.User, Act: current.Act},
					At: current.At, FirstAt: first, Selected: selected, Text: current.Text,
				}
			}
			if len(resolution) > 0 {
				var closed model.AskResolution
				if err := json.Unmarshal(resolution, &closed); err != nil {
					return nil, fmt.Errorf("decode the resolution of ask %s: %w", id, err)
				}
				n.Resolution = &displaymodel.IssueTreeResolution{
					Kind: closed.Kind, Reason: closed.Reason, By: closed.Actor, At: closed.At,
				}
			}
		}
		nodes[position-1] = n
	}
	return nodes, rows.Err()
}

const conversationQuoteRunes = 200

type conversationAnchor struct {
	anchored            bool
	quote               string
	issue, session      *string
	project, slug, kind *string
	primary, seen, gone *bool
}

func (a conversationAnchor) place() *displaymodel.IssueTreeOn {
	if !a.anchored {
		return nil
	}
	on := &displaymodel.IssueTreeOn{}
	if a.seen != nil && !*a.seen {
		return on
	}
	if quote := []rune(a.quote); len(quote) > conversationQuoteRunes {
		on.Quote = string(quote[:conversationQuoteRunes])
	} else {
		on.Quote = a.quote
	}
	if a.seen != nil && !*a.gone {
		on.Document = refs.ArtifactRef(a.issue, *a.project, a.session, *a.slug, *a.kind, *a.primary)
		on.Slug = *a.slug
	}
	return on
}

func conversationActor(stored []byte) (model.Actor, error) {
	var who model.Actor
	if len(stored) == 0 {
		return who, nil
	}
	err := json.Unmarshal(stored, &who)
	return who, err
}

func conversationAttributes(n *displaymodel.IssueTreeNode, stored, values []byte) error {
	for _, source := range [][]byte{stored, values} {
		var held map[string]json.RawMessage
		if err := json.Unmarshal(source, &held); err != nil {
			return fmt.Errorf("decode the attributes of %s/%s: %w", n.Kind, n.ID, err)
		}
		for key, value := range held {
			switch key {
			case graphstore.AttributeText, graphstore.AttributePlace, graphstore.AttributeVisibility, graphstore.AttributeState,
				graphstore.AttributeProject, graphstore.AttributeParties:
				continue
			}
			var text string
			if json.Unmarshal(value, &text) != nil {
				text = string(value)
			}
			n.Attributes[key] = text
		}
	}
	if rank, ok := valueOf(values, graphstore.AttributePlace); ok {
		n.Rank = &rank
	}
	return nil
}

func valueOf(values []byte, key string) (string, bool) {
	var held map[string]string
	if json.Unmarshal(values, &held) != nil {
		return "", false
	}
	value, ok := held[key]
	return value, ok
}
