package issuetree

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var conversationSuperseded = `exists (select from graph_tuples s
	where s.to_kind = '` + graphstore.KindIssue + `' and s.to_id = $1 and s.kind = '` + graphstore.TupleOfIssue + `'
		and s.from_kind = '` + graphstore.KindSupersession + `')`

func answerTuple(ask, kind, bound string) string {
	return `from graph_tuples t where t.from_kind = '` + graphstore.KindAsk + `' and t.from_id = ` + store.SearchValue(ask) + ` and t.kind = '` + kind + `' and ` + bound
}

func conversationResponders(kind, id string) string {
	return `select r.from_kind, r.from_id, false from graph_tuples r
		where r.to_kind = ` + store.SearchValue(kind) + ` and r.to_id = ` + store.SearchValue(id) + ` and r.kind = '` + graphstore.TupleRespondsTo + `' and r.to_kind <> '` + graphstore.KindValue + `'
			and exists (select from (` + graphstore.RespondsToSQL("r.from_kind", "r.from_id") + `) now where now.to_kind = r.to_kind and now.to_id = r.to_id)`
}

func conversationMadeAt(kind, id string) string {
	return `(select coalesce((select c.created_at from comments c where c.id = post.comment_id),
		(select a.created_at from ` + askrows.Judged(askrows.ID, askrows.CreatedAt) + ` a where a.id = post.ask_id),
		(select n.made_at from graph_nodes n where n.kind = ` + store.SearchValue(kind) + ` and n.id = ` + store.SearchValue(id) + `)) as at
		from ` + postIDs(kind, id) + ` offset 0)`
}

// conversationSupersessions reads every mark of the issue that is not gone. A mark on an answer
// takes the rows from the first answer given after the mark before it on the same ask. A mark
// that is gone counts there too where an answer was given after it, so taking back the first of
// two marks gives its answer's rows back and leaves the second the rows it had; one taken back
// with no answer after it bounds nothing, so the answer marked again has its rows back.
var conversationSupersessions = `with recursive every_mark as materialized (
	select n.id, n.state, n.made_by, n.made_at, ` + graphstore.PostKindSQL("head.to_kind") + ` as head_kind, head.to_id as head_id, head.seq,
		exists (select from graph_tuples f where f.from_kind = n.kind and f.from_id = n.id and f.kind = '` + graphstore.AttributeOf + `') as of_answer
	from graph_tuples s
	join graph_nodes n on n.kind = s.from_kind and n.id = s.from_id
	join graph_tuples head on head.from_kind = n.kind and head.from_id = n.id and head.kind = '` + graphstore.TuplePartOf + `'
	where s.to_kind = '` + graphstore.KindIssue + `' and s.to_id = $1 and s.kind = '` + graphstore.TupleOfIssue + `'
		and s.from_kind = '` + graphstore.KindSupersession + `'
), marks as materialized (
	select * from every_mark where state <> '` + graphstore.StateGone + `'
), runs as materialized (
	select m.id, m.head_id, first.at as first_at, last.at as last_at, next.at as replaced_at,
		coalesce((select t.to_id ` + answerTuple("m.head_id", graphstore.TupleSelected, "t.seq < m.seq order by t.seq desc limit 1") + `), '[]') as selected,
		(select case when t.asserted then t.to_id end ` + answerTuple("m.head_id", graphstore.TupleAnswer, "t.seq < m.seq order by t.seq desc limit 1") + `) as words,
		giver.to_id as login, giver.who
	from marks m
	cross join lateral (
		select greatest(
			(select max(p.seq) from every_mark p where p.of_answer and p.head_id = m.head_id and p.seq < m.seq
				and (p.state <> '` + graphstore.StateGone + `' or exists (select ` + answerTuple("m.head_id", graphstore.TupleAnsweredAt, "t.asserted and t.seq > p.seq and t.seq < m.seq") + `))),
			(select max(t.seq) ` + answerTuple("m.head_id", graphstore.TupleAnsweredAt, "not t.asserted and t.seq < m.seq") + `), 0) as seq
	) since
	cross join lateral (
		select t.to_id::timestamptz as at ` + answerTuple("m.head_id", graphstore.TupleAnsweredAt, "t.asserted and t.seq > since.seq and t.seq < m.seq order by t.seq limit 1") + `
	) first
	cross join lateral (
		select t.to_id::timestamptz as at ` + answerTuple("m.head_id", graphstore.TupleAnsweredAt, "t.asserted and t.seq < m.seq order by t.seq desc limit 1") + `
	) last
	left join lateral (
		select t.to_id::timestamptz as at ` + answerTuple("m.head_id", graphstore.TupleAnsweredAt, "t.asserted and t.seq > m.seq order by t.seq limit 1") + `
	) next on true
	left join lateral (
		select t.to_id, ` + store.TupleWriterSQL("t") + ` as who ` + answerTuple("m.head_id", graphstore.TupleAnsweredBy, "t.asserted and t.seq < m.seq order by t.seq desc limit 1") + `
	) giver on true
	where m.of_answer
), branch(mark, kind, id) as (
	select m.id, m.head_kind, m.head_id from marks m where not m.of_answer
	union
	select run.id, below.kind, below.id from runs run
	cross join lateral (` + conversationChildren(`'ask'`, "run.head_id") + `) below
	cross join lateral ` + conversationMadeAt("below.kind", "below.id") + ` made
	where made.at >= run.first_at and (run.replaced_at is null or made.at < run.replaced_at)
	union
	select b.mark, next.kind, next.id from branch b
	cross join lateral (
		` + conversationChildren("b.kind", "b.id") + `
		union all
		` + conversationResponders("b.kind", "b.id") + `
	) next
)
select m.id,
	case when m.state = '` + graphstore.StateProposed + `' and held.requirement then m.state else '` + graphstore.StateSettled + `' end,
	m.made_by, m.made_at, m.head_kind || '/' || m.head_id, held.members,
	r.first_at, r.last_at, r.replaced_at, r.selected, r.words, r.login, r.who
from marks m
left join runs r on r.id = m.id
cross join lateral (
	select coalesce(array_agg(b.kind || '/' || b.id), '{}') as members,
		coalesce(bool_or(n.state <> '` + graphstore.StateGone + `'), false) as requirement
	from branch b
	left join graph_nodes n on b.kind = '` + graphstore.KindRequirement + `' and n.kind = b.kind and n.id = b.id
	where b.mark = m.id
) held`

type conversationSupersession struct {
	mark    displaymodel.IssueTreeSupersession
	head    string
	members map[string]bool
	answer  *displaymodel.IssueTreeSupersededAnswer
}

func (s *StoreSource) supersede(ctx context.Context, nodes []displaymodel.IssueTreeNode) error {
	marks, err := s.supersessions(ctx)
	if err != nil {
		return err
	}
	for index := range nodes {
		n := &nodes[index]
		row := n.Kind + "/" + n.ID
		for _, m := range marks {
			if n.Superseded == nil && m.members[row] {
				n.Superseded = &displaymodel.IssueTreeSuperseded{By: m.mark.ID, State: m.mark.State}
			}
			switch {
			case m.head != row:
			case m.answer == nil:
				n.Supersession = &m.mark
			default:
				n.SupersededAnswers = append(n.SupersededAnswers, *m.answer)
				if n.Supersession == nil && n.Answer != nil && m.answer.ReplacedAt == nil {
					n.Supersession = &m.mark
				}
			}
		}
		slices.SortFunc(n.SupersededAnswers, func(a, b displaymodel.IssueTreeSupersededAnswer) int { return a.FirstAt.Compare(b.FirstAt) })
	}
	return nil
}

func (s *StoreSource) supersessions(ctx context.Context) ([]conversationSupersession, error) {
	rows, err := s.q.Query(ctx, conversationSupersessions, s.issue)
	if err != nil {
		return nil, fmt.Errorf("read the supersessions of %s: %w", s.issue, err)
	}
	defer rows.Close()
	var marks []conversationSupersession
	for rows.Next() {
		var m conversationSupersession
		var by, selected, who []byte
		var members []string
		var firstAt, lastAt, replacedAt *time.Time
		var words, login *string
		if err := rows.Scan(&m.mark.ID, &m.mark.State, &by, &m.mark.At, &m.head, &members,
			&firstAt, &lastAt, &replacedAt, &selected, &words, &login, &who); err != nil {
			return nil, fmt.Errorf("read a supersession of %s: %w", s.issue, err)
		}
		if m.mark.By, err = conversationActor(by); err != nil {
			return nil, fmt.Errorf("decode who wrote the supersession %s: %w", m.mark.ID, err)
		}
		m.members = make(map[string]bool, len(members))
		for _, member := range members {
			m.members[member] = true
		}
		if firstAt != nil {
			m.mark.Of = graphstore.OfAnswer
			giver, err := conversationActor(who)
			if err != nil {
				return nil, fmt.Errorf("decode who gave the answer the supersession %s names: %w", m.mark.ID, err)
			}
			m.answer = &displaymodel.IssueTreeSupersededAnswer{ReplacedAt: replacedAt, Supersession: m.mark}
			m.answer.At, m.answer.FirstAt, m.answer.Text = *lastAt, *firstAt, words
			m.answer.By = model.Actor{Kind: "user", Act: giver.Act}
			if login != nil {
				m.answer.By.ID = *login
			}
			if err := json.Unmarshal(selected, &m.answer.Selected); err != nil {
				return nil, fmt.Errorf("decode the options of the answer the supersession %s names: %w", m.mark.ID, err)
			}
		}
		marks = append(marks, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the supersessions of %s: %w", s.issue, err)
	}
	rows.Close()
	if err := s.reviseSupersessions(ctx, marks); err != nil {
		return nil, err
	}
	slices.SortFunc(marks, func(a, b conversationSupersession) int {
		holds := func(m conversationSupersession) int {
			if m.mark.State == graphstore.StateSettled {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(holds(a), holds(b)), cmp.Compare(len(a.members), len(b.members)), cmp.Compare(a.mark.ID, b.mark.ID))
	})
	return marks, nil
}

func (s *StoreSource) reviseSupersessions(ctx context.Context, marks []conversationSupersession) error {
	kinds, ids := make([]string, len(marks)), make([]string, len(marks))
	for index, m := range marks {
		kinds[index], ids[index] = graphstore.KindSupersession, m.mark.ID
	}
	revisions, err := s.conversationRevisions(ctx, kinds, ids)
	if err != nil {
		return err
	}
	for index := range marks {
		m := &marks[index]
		m.mark.Revision = revisions[index].node
		if m.answer != nil {
			m.answer.Supersession = m.mark
		}
	}
	return nil
}
