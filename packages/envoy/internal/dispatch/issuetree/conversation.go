package issuetree

import (
	"context"
	"encoding/json"
	"fmt"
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
// limit's nodes in pre-order from the page's start (Nodes), how many nodes the walk lists from
// that start to its end (Listed), and how many root threads the reader sees that the read leaves
// out because no person wrote in them (AgentThreads), not counting the threads on a document's
// text, which the read holds only where a requirement or check stands in them. Found is false where the page was to start
// after a node the issue no longer holds. Placement is the last sequence number of the tuples that
// place the issue's requirements and checks (of_issue, part_of, rank): a page read after a page
// with another Placement may lose or repeat nodes.
type ConversationPage struct {
	Nodes        []displaymodel.IssueTreeNode
	Listed       int
	AgentThreads int
	Found        bool
	Placement    int64
}

const (
	kindRequirement = "requirement"
	kindCheck       = "check"
	attributeRank   = "rank"
)

func conversationNodeShown(alias string) string {
	return alias + `.state <> '` + graphstore.StateGone + `' and ` + refs.VisibleRow(alias, "$2") +
		` and ` + access.ProjectClause(alias+`.project_key`, "$3")
}

func conversationPersonAuthored(author string) string {
	return `(` + author + `->>'kind' = 'user' and coalesce(` + author + `->'act'->>'session', '') = ''
		and coalesce(` + author + `->'act'->>'agent', '') = '')`
}

func conversationKey(alias string) string {
	return `(` + alias + `.band || case when ` + alias + `.band = '2' then coalesce(` + alias + `.rank, '') || chr(1) else '' end || ` +
		`to_char(` + alias + `.made_at at time zone 'UTC', 'YYYYMMDDHH24MISSUS') || ` + alias + `.id || '/' || ` + alias + `.kind)`
}

var conversationWalk = `with recursive items as materialized (
	select 'comment'::text as kind, c.id::text as id,
		case when c.answers is not null or c.reply_to is not null then 'comment' when c.ask_id is not null then 'ask' end as parent_kind,
		coalesce(c.answers, c.reply_to, c.ask_id)::text as parent_id,
		c.created_at as made_at, '1' as band, null::text as rank, c.anchor is not null as anchored,
		` + conversationPersonAuthored("c.author") + ` as by_person,
		c.deleted_at is null and ` + refs.VisibleKind("comment", "c.id::text", "$2") + ` as shown
	from comments c where c.issue_key = $1
	union all
	select 'message', m.id::text, case when m.in_reply_to is not null then 'message' end, m.in_reply_to::text,
		m.created_at, '1', null, false, ` + conversationPersonAuthored("m.author") + `,
		m.deleted_at is null and ` + refs.VisibleKind("message", "m.id::text", "$2") + `
	from messages m where m.issue_key = $1
	union all
	select 'ask', a.id::text, null, null, a.created_at, '1', null, false, false, ` + refs.VisibleKind("ask", "a.id::text", "$2") + `
	from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.CreatedAt) + ` a where a.issue_key = $1
	union all
	select n.kind, n.id, null, null, n.made_at, '1', null, false, false, ` + conversationNodeShown("n") + `
	from (` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TuplePartOf+`'
		and t.from_kind = '`+graphstore.KindConstraint+`'`) + `) placed
	join graph_nodes n on n.kind = placed.from_kind and n.id = placed.from_id
	where placed.asserted
	union all
	select n.kind, n.id, part.to_kind, part.to_id, n.made_at, '2',
		(select case when v.asserted then v.to_id end from graph_tuples v
		where v.from_kind = n.kind and v.from_id = n.id and v.kind = '` + attributeRank + `' and v.to_kind = '` + graphstore.KindValue + `'
		order by v.seq desc limit 1), false, false, ` + conversationNodeShown("n") + `
	from (` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = 'of_issue'
		and t.from_kind in ('`+kindRequirement+`', '`+kindCheck+`')`) + `) owned
	join graph_nodes n on n.kind = owned.from_kind and n.id = owned.from_id
	cross join lateral (` + refs.CurrentFarEndSQL("n.kind", "n.id", graphstore.TuplePartOf) + `) part
	where owned.asserted
), below as materialized (
	select jsonb_object_agg(grouped.parent, grouped.children) as children
	from (
		select i.parent_kind || '/' || i.parent_id as parent,
			jsonb_agg(jsonb_build_array(i.kind, i.id, i.band, i.shown, i.by_person, ` + conversationKey("i") + `)) as children
		from items i where i.parent_kind is not null group by i.parent_kind, i.parent_id
	) grouped
), walk as (
	select i.kind, i.id, i.band, i.shown, i.by_person, i.kind as root_kind, i.id as root_id, i.anchored as on_text,
		array[` + conversationKey("i") + `] as path, null::text as above_kind, null::text as above_id
	from items i where i.parent_kind is null
	union all
	select child->>0, child->>1, child->>2, (child->>3)::boolean, (child->>4)::boolean, w.root_kind, w.root_id, w.on_text,
		w.path || (child->>5),
		case when w.shown then w.kind else w.above_kind end,
		case when w.shown then w.id else w.above_id end
	from walk w cross join below b cross join lateral jsonb_array_elements(b.children -> (w.kind || '/' || w.id)) child
), threads as (
	select root_kind, root_id, bool_or(on_text) as on_text, bool_or(shown) as seen,
		root_kind not in ('comment', 'message') or bool_or(shown and (band = '2' or (by_person and not on_text))) as kept
	from walk group by root_kind, root_id
), tree as materialized (
	select w.kind, w.id, w.path, w.above_kind, w.above_id
	from walk w join threads t on t.root_kind = w.root_kind and t.root_id = w.root_id
	where t.kept and w.shown
), placed as (
	select w.path from walk w where w.kind = $4 and w.id = $5 limit 1
), listed as (
	select tree.* from tree where $4::text is null or tree.path > (select p.path from placed p) collate "C"
), placement as (
	select coalesce(max(greatest(o.seq, coalesce(moved.seq, 0))), 0) as mark
	from graph_tuples o
	left join lateral (
		select max(p.seq) as seq from graph_tuples p
		where p.from_kind = o.from_kind and p.from_id = o.from_id and p.kind in ('` + graphstore.TuplePartOf + `', '` + attributeRank + `')
	) moved on true
	where o.to_kind = '` + graphstore.KindIssue + `' and o.to_id = $1 and o.kind = 'of_issue' and o.from_kind in ('` + kindRequirement + `', '` + kindCheck + `')
), counts as materialized (
	select jsonb_object_agg(grouped.above_kind || '/' || grouped.above_id, grouped.children) as by_parent
	from (
		select above_kind, above_id, count(*) as children from tree where above_kind is not null group by above_kind, above_id
	) grouped
)
select (select count(*) from listed), (select count(*) from threads where seen and not kept and not on_text), exists (select from placed),
	(select mark from placement),
	page.kind, page.id, page.above_kind, page.above_id,
	coalesce((select (c.by_parent ->> (page.kind || '/' || page.id))::int from counts c), 0)
from (select) one
left join lateral (
	select l.kind, l.id, l.above_kind, l.above_id, l.path
	from listed l
	order by l.path collate "C"
	limit $6
) page on true
order by page.path collate "C"`

var conversationBodies = `select k.position, k.kind, k.id,
	coalesce(c.body, m.body, a.question, held.stated->>'` + graphstore.AttributeText + `', ` + refs.StandingTextSQL("n", "$5") + `, ''),
	coalesce(n.supertag, k.kind), coalesce(n.state, 'live'), coalesce(n.visibility, 'project'),
	coalesce(c.created_at, m.created_at, a.created_at, n.made_at),
	coalesce(c.author, m.author, a.author, n.made_by), coalesce(c.edited_at, m.edited_at),
	coalesce(n.attributes, '{}'::jsonb), coalesce(held.stated, '{}'::jsonb),
	a.row_state, a.row_answer, a.node_answer,
	served.addresses,
	case when k.kind in ('` + kindRequirement + `', '` + kindCheck + `') then ` + graphstore.NodeRevisionSQL("k.kind", "k.id") + ` end,
	coalesce(above.words, ''), above.author,
	c.anchor is not null, coalesce(c.anchor->>'quote', ''), document.issue_key, document.project_key, document.session_id,
	document.slug, document.kind, document.is_primary, document.seen, document.gone
	from unnest($1::text[], $2::text[], $3::text[], $4::text[]) with ordinality k(kind, id, above_kind, above_id, position)
	left join graph_nodes n on n.kind = k.kind and n.id = k.id
	left join comments c on c.id = (case when k.kind = 'comment' then k.id end)::uuid
	left join messages m on m.id = (case when k.kind = 'message' then k.id end)::uuid
	left join ` + askrows.Judged(askrows.ID, askrows.Question, askrows.Author, askrows.CreatedAt,
	askrows.RowState, askrows.RowAnswer, askrows.NodeAnswer) + ` a on a.id = (case when k.kind = 'ask' then k.id end)::uuid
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
			where k.kind in ('` + kindRequirement + `', '` + kindCheck + `')
				and t.from_kind = k.kind and t.from_id = k.id and t.to_kind = '` + graphstore.KindValue + `'
			order by t.kind, t.seq desc
		) v where v.asserted
	) held on true
	left join lateral (
		select array_agg('dispatch://' || s.to_kind || '/' || s.to_id order by s.seq) as addresses from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
	`k.kind = '`+kindCheck+`' and t.from_kind = k.kind and t.from_id = k.id and t.kind = 'serves'
				and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) s where s.asserted
	) served on true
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
	order by k.position`

type conversationRow struct {
	kind, id, aboveKind, aboveID string
	children                     int
}

// ConversationProjection gives the text a reader may see of a post by author: the stored text, or
// that text with what the reader may not see taken out.
type ConversationProjection func(author model.Actor, text string) string

// Conversation reads one page of the issue's conversation (displaymodel.IssueTreeRead, view
// conversation): its nodes after the node after names, or from the first where after is nil, at
// most limit of them, each with the node it stands under, the issue where it stands under no node.
// Each post's text, and the text of the post a node stands under, passes through project.
func (s *StoreSource) Conversation(ctx context.Context, after *displaymodel.IssueTreeEnd, limit int, project ConversationProjection) (ConversationPage, error) {
	var afterKind, afterID any
	if after != nil {
		afterKind, afterID = after.Kind, after.ID
	}
	rows, err := s.q.Query(ctx, conversationWalk, s.issue, s.actor, s.viewer, afterKind, afterID, limit)
	if err != nil {
		return ConversationPage{}, fmt.Errorf("walk the conversation of %s: %w", s.issue, err)
	}
	defer rows.Close()
	var page ConversationPage
	var listed []conversationRow
	for rows.Next() {
		var kind, id, aboveKind, aboveID *string
		var children int
		if err := rows.Scan(&page.Listed, &page.AgentThreads, &page.Found, &page.Placement, &kind, &id, &aboveKind, &aboveID, &children); err != nil {
			return ConversationPage{}, fmt.Errorf("read the conversation walk of %s: %w", s.issue, err)
		}
		if kind == nil || id == nil {
			continue
		}
		row := conversationRow{kind: *kind, id: *id, aboveKind: graphstore.KindIssue, aboveID: s.issue, children: children}
		if aboveKind != nil && aboveID != nil {
			row.aboveKind, row.aboveID = *aboveKind, *aboveID
		}
		listed = append(listed, row)
	}
	if err := rows.Err(); err != nil {
		return ConversationPage{}, err
	}
	rows.Close()
	if after == nil {
		page.Found = true
	}
	page.Nodes, err = s.conversationNodes(ctx, listed, project)
	return page, err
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
	rows, err := s.q.Query(ctx, conversationBodies, kinds, ids, aboveKinds, aboveIDs, s.actor, s.viewer)
	if err != nil {
		return nil, fmt.Errorf("read the conversation nodes of %s: %w", s.issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var position int
		var kind, id, text, supertag, state, visibility, aboveWords string
		var madeAt *time.Time
		var editedAt *time.Time
		var author, aboveAuthor, attributes, values, answer, nodeAnswer []byte
		var askState, revision *string
		var serves []string
		var on conversationAnchor
		if err := rows.Scan(&position, &kind, &id, &text, &supertag, &state, &visibility, &madeAt, &author, &editedAt,
			&attributes, &values, &askState, &answer, &nodeAnswer, &serves, &revision, &aboveWords, &aboveAuthor,
			&on.anchored, &on.quote, &on.issue, &on.project, &on.session, &on.slug, &on.kind, &on.primary, &on.seen, &on.gone); err != nil {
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
			Author: []model.Actor{}, Attributes: map[string]string{},
			Parent: &displaymodel.IssueTreeParent{Kind: row.aboveKind, ID: row.aboveID, Supertag: row.aboveKind,
				FirstLine: strings.TrimSpace(contracts.FirstNonEmptyLine(project(above, aboveWords)))},
			On: on.place(),
		}
		if revision != nil {
			n.Revision = *revision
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
				n.Answer = &displaymodel.IssueTreeAnswer{
					By: model.Actor{Kind: "user", ID: current.User, Act: current.Act},
					At: current.At, Selected: selected, Text: current.Text,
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
			case graphstore.AttributeText, attributeRank, graphstore.AttributeVisibility, graphstore.AttributeState,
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
	if rank, ok := valueOf(values, attributeRank); ok {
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
