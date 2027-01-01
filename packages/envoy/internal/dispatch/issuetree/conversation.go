package issuetree

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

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
	conversationPostKinds   = `'ask', 'comment', 'message'`
	conversationPlacedKinds = conversationPostKinds + `, '` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `'`
	conversationParentKinds = conversationPlacedKinds + `, '` + graphstore.KindConstraint + `'`
	conversationUnderKinds  = `'` + graphstore.KindIssue + `', ` + conversationParentKinds
)

func conversationNodeSeen(alias string) string {
	return refs.VisibleRow(alias, "$2") + ` and ` + access.ProjectClause(alias+`.project_key`, "$3")
}

func conversationNodeShown(alias string) string {
	return conversationNodeSeen(alias) + ` and (` + alias + `.state <> '` + graphstore.StateGone + `' or ` + alias + `.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
			and not ` + conversationWithdrawn(alias) + `)`
}

// ConversationHoldsNodeSQL is true where the conversation read of the issue bound at $1 lists a
// requirement or a check for the reader whose credential is bound at $2 and whose viewer at $3: a
// node of the issue's current, asserted of_issue that the read shows (conversationNodeShown). The
// issue read answers it as conversation_nodes.
var ConversationHoldsNodeSQL = `exists (
	select from (` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TupleOfIssue+`'
		and t.from_kind in ('`+graphstore.KindRequirement+`', '`+graphstore.KindCheck+`')`) + `) o
	join graph_nodes n on n.kind = o.from_kind and n.id = o.from_id
	where o.asserted and ` + conversationNodeShown("n") + `)`

func conversationNodeWithdrawn(alias string) string {
	return `(case when ` + alias + `.state = '` + graphstore.StateGone + `' and ` + alias + `.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
			then ` + conversationNodeSeen(alias) + ` and ` + conversationWithdrawn(alias) + ` else false end)`
}

func conversationRetracted(resolution string) string {
	return `coalesce((` + resolution + `)->>'kind' = '` + askRetracted + `', false)`
}

func conversationWithdrawn(alias string) string {
	return `coalesce((select s.to_id = '` + graphstore.StateGone + `' and ` + graphstore.SameWriterSQL(alias+`.made_by`, `s.who`) + `
		from graph_tuples s
		where s.from_kind = ` + alias + `.kind and s.from_id = ` + alias + `.id and s.kind = '` + graphstore.AttributeState + `'
			and s.to_kind = '` + graphstore.KindValue + `'
		order by s.seq desc limit 1), false)`
}

func conversationPost(kind, id, of string) string {
	return `(case when ` + kind + ` = '` + of + `' then ` + id + ` end)::uuid`
}

// ConversationParentSQL reads the node the conversation read stands the post or node kind/id under,
// as kind, id and placed: the comment a comment answers or replies to, else the ask it answers,
// the message a message replies to, else the node its current part_of names, placed. It reads no
// row for a root with no place of its own, which the read stands under the issue.
func ConversationParentSQL(kind, id string) string {
	return `select above.kind, above.id, above.placed from (
		select 'comment'::text as kind, coalesce(c.answers, c.reply_to)::text as id, false as placed, null::bigint as seq
		from comments c where c.id = ` + conversationPost(kind, id, "comment") + ` and coalesce(c.answers, c.reply_to) is not null
		union all
		select 'ask', c.ask_id::text, false, null
		from comments c where c.id = ` + conversationPost(kind, id, "comment") + `
			and c.answers is null and c.reply_to is null and c.ask_id is not null
		union all
		select 'message', m.in_reply_to::text, false, null
		from messages m where m.id = ` + conversationPost(kind, id, "message") + ` and m.in_reply_to is not null
		union all
		select placed.to_kind, placed.to_id, true, placed.seq from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = `+kind+` and t.from_id = `+id+` and t.kind = '`+graphstore.TuplePartOf+`'
				and t.to_kind <> '`+graphstore.KindValue+`' and t.to_kind in (`+conversationUnderKinds+`)`) + `
		) placed
		where placed.asserted
	) above
	order by above.placed, above.seq desc
	limit 1`
}

func conversationChildren(kind, id string) string {
	return `select 'comment'::text as kind, r.id::text as id, false as placed
		from comments r where r.answers = ` + conversationPost(kind, id, "comment") + `
		union all
		select 'comment', r.id::text, false
		from comments r where r.reply_to = ` + conversationPost(kind, id, "comment") + ` and r.answers is null
		union all
		select 'comment', r.id::text, false
		from comments r where r.ask_id = ` + conversationPost(kind, id, "ask") + ` and r.answers is null and r.reply_to is null
		union all
		select 'message', r.id::text, false
		from messages r where r.in_reply_to = ` + conversationPost(kind, id, "message") + `
		union all
		select placed.from_kind, placed.from_id, true from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = `+kind+` and t.to_id = `+id+` and t.kind = '`+graphstore.TuplePartOf+`'
				and t.to_kind <> '`+graphstore.KindValue+`' and t.from_kind in (`+conversationPlacedKinds+`)`) + `
		) placed
		where placed.asserted and ` + kind + ` in (` + conversationParentKinds + `)
			and (` + kind + ` <> '` + graphstore.KindRequirement + `' or placed.from_kind not in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
				or exists (select from graph_tuples o where o.from_kind = placed.from_kind and o.from_id = placed.from_id
					and o.kind = '` + graphstore.TupleOfIssue + `' and o.to_kind = '` + graphstore.KindIssue + `' and o.to_id = $1 and o.asserted))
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
	union all
	select o.kind, o.id, true from owned o
	where not exists (select from (` + ConversationParentSQL("o.kind", "o.id") + `) above
		where above.kind <> '` + graphstore.KindRequirement + `' or exists (select from owned h where h.kind = above.kind and h.id = above.id))
), walk(kind, id, parent_kind, parent_id, placed) as (
	select r.kind, r.id, '` + graphstore.KindIssue + `'::text, $1::text, r.placed from roots r
	where case r.kind
		when 'comment' then exists (select from comments c where c.id = r.id::uuid and c.issue_key = $1)
		when 'message' then exists (select from messages m where m.id = r.id::uuid and m.issue_key = $1)
		when 'ask' then exists (select from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` a where a.id = r.id::uuid and a.issue_key = $1)
		else true
	end
	union
	select below.kind, below.id, w.kind, w.id, below.placed from walk w
	cross join lateral (` + conversationChildren("w.kind", "w.id") + `) below
), facts as (
	select w.kind, w.id, w.parent_kind, w.parent_id, w.placed, held.made_at, ranked.rank, held.shown, held.removed
	from walk w
	cross join lateral (
		select c.created_at as made_at, c.deleted_at is null and ` + refs.VisibleKind("comment", "c.id::text", "$2") + ` as shown,
			c.deleted_at is not null and ` + refs.VisibleKind("comment", "c.id::text", "$2") + ` as removed
		from comments c where c.id = ` + conversationPost("w.kind", "w.id", "comment") + `
		union all
		select m.created_at, m.deleted_at is null and ` + refs.VisibleKind("message", "m.id::text", "$2") + `,
			m.deleted_at is not null and ` + refs.VisibleKind("message", "m.id::text", "$2") + `
		from messages m where m.id = ` + conversationPost("w.kind", "w.id", "message") + `
		union all
		select a.created_at, gate.seen and not gate.retracted, gate.seen and gate.retracted
		from ` + askrows.Judged(askrows.ID, askrows.CreatedAt, askrows.Resolution) + ` a
		cross join lateral (select ` + refs.VisibleKind("ask", "a.id::text", "$2") + ` as seen, ` + conversationRetracted("a.resolution") + ` as retracted) gate
		where a.id = ` + conversationPost("w.kind", "w.id", "ask") + `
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
	coalesce(c.body, m.body, a.question, held.stated->>'` + graphstore.AttributeText + `', ` + refs.StandingTextSQL("n", "$5") + `, ''),
	coalesce(n.supertag, k.kind), case when c.deleted_at is not null or m.deleted_at is not null then '` + stateDeleted + `'
		when retraction.retracted then '` + stateWithdrawn + `'
		when n.state = '` + graphstore.StateGone + `' then
			case when ` + conversationWithdrawn("n") + ` then '` + stateWithdrawn + `' else '` + stateRejected + `' end
		else coalesce(n.state, 'live') end,
	coalesce(n.visibility, 'project'),
	coalesce(c.created_at, m.created_at, a.created_at, n.made_at),
	coalesce(c.author, m.author, a.author, n.made_by), coalesce(c.edited_at, m.edited_at),
	coalesce(n.attributes, '{}'::jsonb), coalesce(held.stated, '{}'::jsonb),
	a.row_state, a.row_answer, a.node_answer, a.first_answered_at_text, a.resolution,
	served.addresses, informed.addresses,
	case when k.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `') then ` + graphstore.NodeRevisionSQL("k.kind", "k.id") + ` end,
	coalesce(above.words, ''), above.author,
	c.anchor is not null, coalesce(c.anchor->>'quote', ''), document.issue_key, document.project_key, document.session_id,
	document.slug, document.kind, document.is_primary, document.seen, document.gone,
	coalesce(removal.who, retraction.who), coalesce(removal.at, retraction.at),
	coalesce(c.deleted_at, m.deleted_at), coalesce(c.deleted_by, m.deleted_by),
	responds.to_kind, responds.to_id, higher.nodes
	from unnest($1::text[], $2::text[], $3::text[], $4::text[]) with ordinality k(kind, id, above_kind, above_id, position)
	left join graph_nodes n on n.kind = k.kind and n.id = k.id
	left join comments c on c.id = (case when k.kind = 'comment' then k.id end)::uuid
	left join messages m on m.id = (case when k.kind = 'message' then k.id end)::uuid
	left join ` + askrows.Judged(askrows.ID, askrows.Question, askrows.Author, askrows.CreatedAt,
	askrows.RowState, askrows.RowAnswer, askrows.NodeAnswer, askrows.FirstAnsweredAtText, askrows.Resolution) + ` a on a.id = (case when k.kind = 'ask' then k.id end)::uuid
	left join lateral (
		select s.who, s.at from graph_tuples s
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
		from artifacts d where c.anchor is not null and d.id = ` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `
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
		select array_agg(case when s.to_kind = '` + graphstore.KindConstraint + `' then 'dispatch://' || s.to_kind || '/' || s.to_id
			else 'dispatch://' || $7::text || '/' || s.to_kind || '/' || s.to_id end order by s.seq) as addresses from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
	`k.kind = '`+graphstore.KindRequirement+`' and t.from_kind = k.kind and t.from_id = k.id and t.kind = '`+graphstore.TupleInformedBy+`'
				and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) s where s.asserted and case s.to_kind
			when 'ask' then exists (select from ` + askrows.Judged(askrows.ID) + ` ia where ia.id = s.to_id::uuid)
				and ` + refs.VisibleKind("ask", "s.to_id", "$5") + `
			when 'comment' then exists (select from comments ic where ic.id = s.to_id::uuid and ic.deleted_at is null)
				and ` + refs.VisibleKind("comment", "s.to_id", "$5") + `
			when 'message' then exists (select from messages im where im.id = s.to_id::uuid and im.deleted_at is null)
				and ` + refs.VisibleKind("message", "s.to_id", "$5") + `
			when '` + graphstore.KindConstraint + `' then ` + refs.VisibleKind(graphstore.KindConstraint, "s.to_id", "$5") + `
			else false
		end
	) informed on true
	left join lateral (
		select jsonb_agg(jsonb_build_object('kind', u.to_kind, 'id', u.to_id, 'issue', held.issue, 'words', held.words,
			'removed', held.removed, 'seen', held.seen) order by u.stands desc, u.seq) as nodes
		from (
			select s.to_kind, s.to_id, bool_or(s.kind = '` + graphstore.TuplePartOf + `') as stands, min(s.seq) as seq from (
				` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_kind, t.to_id, t.seq, t.asserted`,
	`k.kind in ('`+graphstore.KindRequirement+`', '`+graphstore.KindCheck+`') and t.from_kind = k.kind and t.from_id = k.id
					and t.kind in ('`+graphstore.TuplePartOf+`', '`+graphstore.TupleServes+`') and t.to_kind in ('`+graphstore.KindRequirement+`', '`+refs.BlockNodeKind+`')`) + `
			) s where s.asserted group by s.to_kind, s.to_id
		) u
		cross join lateral (
			select o.to_id as issue, coalesce((select w.to_id from graph_tuples w
					where w.from_kind = q.kind and w.from_id = q.id and w.kind = '` + graphstore.AttributeText + `' and w.to_kind = '` + graphstore.KindValue + `'
					order by w.seq desc limit 1), '') as words,
				q.state = '` + graphstore.StateGone + `' as removed, ` + refs.VisibleRow("q", "$5") + ` and ` + access.ProjectClause("q.project_key", "$6") + ` as seen
			from graph_nodes q
			join graph_tuples o on o.from_kind = q.kind and o.from_id = q.id and o.kind = '` + graphstore.TupleOfIssue + `' and o.to_kind = '` + graphstore.KindIssue + `'
			where u.to_kind = '` + graphstore.KindRequirement + `' and q.kind = u.to_kind and q.id = u.to_id and o.asserted and o.to_id <> $7
			union all
			select d.issue_key, coalesce((select h.text from document_block_history h
					where h.artifact_id = d.id and h.block_id = named.block and h.present order by h.version desc limit 1), step.excerpt, ''),
				step.block_id is null or ` + refs.DocumentRetired("d.id") + ` or exists (select from artifact_deletions gone
					where gone.artifact_id = d.id and gone.deleted_at is not null),
				` + refs.VisibleKind("artifact", "d.ref_key", "$5") + ` and ` + access.DocumentClause("d", "$6") + `
			from artifacts d
			cross join lateral (select substr(u.to_id, strpos(u.to_id, '#') + 1) as block) named
			left join document_blocks step on step.artifact_id = d.id and step.block_id = named.block and step.type = 'plan_task'
			where u.to_kind = '` + refs.BlockNodeKind + `' and d.ref_key = split_part(u.to_id, '#', 1)
		) held
	) higher on true
	left join lateral (
		select case k.above_kind
			when '` + graphstore.KindIssue + `' then (select i.title from issues i where i.key = k.above_id)
			when 'comment' then (select pc.body from comments pc where pc.id = k.above_id::uuid)
			when 'message' then (select pm.body from messages pm where pm.id = k.above_id::uuid)
			when 'ask' then (select pa.question from ` + askrows.Judged(askrows.ID, askrows.Question) + ` pa where pa.id = k.above_id::uuid)
			when '` + graphstore.KindConstraint + `' then (select ` + refs.StandingTextSQL("pn", "$5") + `
				from graph_nodes pn where pn.kind = k.above_kind and pn.id = k.above_id)
			else (select case when pv.asserted then pv.to_id end from graph_tuples pv
				where pv.from_kind = k.above_kind and pv.from_id = k.above_id and pv.kind = '` + graphstore.AttributeText + `'
					and pv.to_kind = '` + graphstore.KindValue + `'
				order by pv.seq desc limit 1)
		end as words,
		case k.above_kind
			when 'comment' then (select pc.author from comments pc where pc.id = k.above_id::uuid)
			when 'message' then (select pm.author from messages pm where pm.id = k.above_id::uuid)
		end as author
	) above on true
	left join lateral (
		select r.to_kind, r.to_id from (` + graphstore.RespondsToSQL("k.kind", "k.id") + `) r
		where k.kind in ('` + graphstore.KindAsk + `', '` + graphstore.KindComment + `') and case r.to_kind
			when '` + graphstore.KindAsk + `' then ` + refs.VisibleKind(graphstore.KindAsk, "r.to_id", "$5") + `
			when '` + graphstore.KindComment + `' then ` + refs.VisibleKind(graphstore.KindComment, "r.to_id", "$5") + `
			else false end
	) responds on true
	order by k.position`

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
// current part_of, or is an ask, a root comment or a root message with no place of its own that a
// listed requirement or check of the issue stands under, found upward from the issue's
// requirements and checks. Below a node stand the asks, comments, messages, requirements and
// checks its current part_of names, and its replies by reply_to, answers, ask_id and in_reply_to.
// A requirement or a check its own writer withdrew, an ask that was retracted and a comment or a
// message that was deleted are listed while a listed node stands under them, and left out with
// nothing under them. The roots, and the children of each node, stand in one order: by the rank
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
			if row.kind == after.Kind && row.id == after.ID && row.aboveKind != "" {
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
	page.Nodes, err = s.conversationNodes(ctx, listed, project)
	if err == nil && superseded {
		err = s.supersede(ctx, page.Nodes)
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
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		return "dispatch://" + issue + "/" + kind + "/" + id
	case graphstore.KindRequirement, graphstore.KindCheck:
		return "dispatch://" + kind + "/" + id
	}
	return ""
}

func (s *StoreSource) conversationNodes(ctx context.Context, listed []conversationRow, project ConversationProjection) ([]displaymodel.IssueTreeNode, error) {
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
		var askState, firstAnswered, revision, respondsKind, respondsID *string
		var serves, informedBy []string
		var higher []byte
		var on conversationAnchor
		if err := rows.Scan(&position, &kind, &id, &text, &supertag, &state, &visibility, &madeAt, &author, &editedAt,
			&attributes, &values, &askState, &answer, &nodeAnswer, &firstAnswered, &resolution, &serves, &informedBy, &revision, &aboveWords, &aboveAuthor,
			&on.anchored, &on.quote, &on.issue, &on.project, &on.session, &on.slug, &on.kind, &on.primary, &on.seen, &on.gone,
			&removedBy, &removedAt, &deletedAt, &deletedBy, &respondsKind, &respondsID, &higher); err != nil {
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
		if err := conversationServesAbove(&n, higher, project); err != nil {
			return nil, err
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
		if revision != nil {
			n.Revision = *revision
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

func conversationServesAbove(n *displaymodel.IssueTreeNode, higher []byte, project ConversationProjection) error {
	if len(higher) == 0 {
		return nil
	}
	var served []struct {
		Kind, ID, Issue, Words string
		Removed, Seen          bool
	}
	if err := json.Unmarshal(higher, &served); err != nil {
		return fmt.Errorf("decode what %s/%s serves above its issue: %w", n.Kind, n.ID, err)
	}
	hidden := false
	for _, above := range served {
		entry := displaymodel.IssueTreeAbove{
			Address: ConversationAddress(n.Issue, above.Kind, above.ID), Kind: above.Kind, Issue: above.Issue, Removed: above.Removed,
		}
		if above.Kind == refs.BlockNodeKind {
			entry.Address, entry.Kind = refs.BlockNodeRef(above.ID), "plan_task"
			_, above.Words, _ = strings.Cut(above.Words, "\n")
		}
		if !above.Seen {
			n.Serves = slices.DeleteFunc(n.Serves, func(address string) bool { return address == entry.Address })
			if hidden {
				continue
			}
			entry, hidden = displaymodel.IssueTreeAbove{}, true
		} else {
			entry.FirstLine = strings.TrimSpace(contracts.FirstNonEmptyLine(project(model.Actor{}, above.Words)))
		}
		n.ServesAbove = append(n.ServesAbove, entry)
	}
	return nil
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
