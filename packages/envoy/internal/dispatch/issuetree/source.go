package issuetree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoreSource serves one issue for one reader and a single database snapshot.
type StoreSource struct {
	q          store.Queryer
	issue      string
	actor      any
	reads      model.Viewer
	viewer     []byte
	beforeTime *time.Time
	beforeID   string
	window     *CommentWindow
}

func NewStoreSource(q store.Queryer, issue string, who model.Actor, viewer model.Viewer) *StoreSource {
	return &StoreSource{q: q, issue: issue, actor: refs.VisibilityArg(who), reads: viewer, viewer: access.VisibilityArgument(viewer)}
}

// Visibility or retirement may change after a page, but its checkpoint must keep its place.
func (s *StoreSource) ResolveArtifactOrder(ctx context.Context, artifactID string) (string, bool, error) {
	id, err := uuid.Parse(artifactID)
	if err != nil {
		return "", false, nil
	}
	var order string
	err = s.q.QueryRow(ctx, `select '3' || a.created_at::text || '/' || a.ref_key
		from artifacts a where a.id=$1::uuid and a.issue_key=$2 and a.kind='doc'`, id.String(), s.issue).Scan(&order)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the document checkpoint: %w", err)
	}
	return order, true, nil
}

func visible(kind, id string) string { return refs.VisibleKind(kind, id, "$4") }

func visibleDocumentWith(a, actor, viewer string) string {
	return refs.VisibleKind("artifact", a+".ref_key", actor) + ` and ` + access.DocumentClause(a, viewer) +
		` and not exists (select from artifact_retirements r where r.artifact_id=` + a + `.id)` +
		` and not exists (select from artifact_deletions d where d.artifact_id=` + a + `.id and d.deleted_at is not null)`
}

func (s *StoreSource) Before(at time.Time, id string) { s.beforeTime = &at; s.beforeID = id }

// CommentPosition orders root comments with equal timestamps by their IDs.
type CommentPosition struct {
	MadeAt time.Time
	ID     string
}

// CommentWindow bounds the root comments of one issue page. A root cursor
// carries these endpoints so a new comment cannot shift an in-progress page.
type CommentWindow struct {
	Oldest   *CommentPosition
	Newest   *CommentPosition
	HasOlder bool
}

const rootCommentWindowSize = 200
const liveRootComment = `c.deleted_at is null and c.reply_to is null and c.answers is null and c.ask_id is null and c.artifact_id is null`

var readRootCommentWindow = `
	with recent as (
		select c.created_at,c.id
		from comments c
		where c.issue_key=$1 and ` + liveRootComment + ` and ` + refs.VisibleKind("comment", "c.id::text", "$2") + `
		  and ($3::timestamptz is null or (c.created_at,c.id)<($3,$4::uuid))
		order by c.created_at desc,c.id desc limit $5 + 1
	), placed as (
		select created_at,id,row_number() over (order by created_at desc,id desc) as position,count(*) over () as held
		from recent
	)
	select created_at,id::text,held>$5 from placed
	where position in (1,least(held,$5))
	order by position`

func (s *StoreSource) LoadCommentWindow(ctx context.Context) (*CommentWindow, error) {
	var beforeID any
	if s.beforeTime != nil {
		beforeID = s.beforeID
	}
	rows, err := s.q.Query(ctx, readRootCommentWindow, s.issue, s.actor, s.beforeTime, beforeID, rootCommentWindowSize)
	if err != nil {
		return nil, fmt.Errorf("read root comment window: %w", err)
	}
	defer rows.Close()
	window := &CommentWindow{}
	for rows.Next() {
		var pos CommentPosition
		if err := rows.Scan(&pos.MadeAt, &pos.ID, &window.HasOlder); err != nil {
			return nil, fmt.Errorf("decode root comment window: %w", err)
		}
		if window.Newest == nil {
			window.Newest = &pos
		}
		window.Oldest = &pos
	}
	return window, rows.Err()
}

func (s *StoreSource) UseCommentWindow(window *CommentWindow) { s.window = window }

func (s *StoreSource) ResolveBranch(ctx context.Context, id string) (Position, error) {
	row := s.q.QueryRow(ctx, `with recursive placed(kind,id) as (
		select n.kind,n.id from graph_nodes n where n.id=$1 and n.state<>'gone'
		  and `+refs.VisibleNode("n.kind", "n.id", "$3")+`
		union
		select edge.to_kind,edge.to_id from placed p
		cross join lateral (`+graphstore.CurrentTupleRead(`t.to_kind,t.to_id`, `t.to_kind,t.to_id,t.asserted`,
		`t.from_kind=p.kind and t.from_id=p.id and t.kind='part_of' and t.to_kind<>'value'`)+`) edge
		where edge.asserted and `+refs.VisibleNode("edge.to_kind", "edge.to_id", "$3")+`
	)
	select k.kind from (
		select 'comment' kind from comments c where c.id::text=$1 and c.issue_key=$2 and c.deleted_at is null and `+refs.VisibleKind("comment", "c.id::text", "$3")+`
		union all select 'ask' from `+askrows.Judged(askrows.ID, askrows.IssueKey)+` a where a.id::text=$1 and a.issue_key=$2 and `+refs.VisibleKind("ask", "a.id::text", "$3")+`
		union all select 'message' from messages m where m.id::text=$1 and m.issue_key=$2 and m.deleted_at is null and `+refs.VisibleKind("message", "m.id::text", "$3")+`
		union all select 'artifact' from artifacts a where a.ref_key=$1 and a.issue_key=$2 and `+visibleDocumentWith("a", "$3", "$4")+`
		union all select 'block' from document_blocks d join artifacts a on a.id=d.artifact_id
		  where d.node_id=$1 and a.issue_key=$2 and `+visibleDocumentWith("a", "$3", "$4")+` and `+refs.VisibleKind("block", "d.node_id", "$3")+`
		union all select `+graphstore.AddressKindSQL("n.kind", "n.id")+` from graph_nodes n where n.id=$1 and n.state<>'gone'
		  and `+access.ProjectClause("n.project_key", "$4")+`
		  and n.kind not in ('artifact','ask','block','comment','message','issue') and `+refs.VisibleNode("n.kind", "n.id", "$3")+`
		  and exists(select from placed p where p.kind='issue' and p.id=$2)
	) k order by k.kind limit 1`, id, s.issue, s.actor, s.viewer)
	var kind string
	if err := row.Scan(&kind); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Position{}, nil
		}
		return Position{}, err
	}
	return Position{Kind: kind, ID: id}, nil
}

func (s *StoreSource) Documents(ctx context.Context) (*displaymodel.IssueTreeDocuments, []displaymodel.IssueTreeDocumentNode, error) {
	rows, err := s.q.Query(ctx, `select a.id::text,a.slug,a.is_primary,coalesce(a.role,''),
		case when `+roleDocument+` then 0 else (select count(*) from document_blocks d where d.artifact_id=a.id and `+refs.VisibleKind("block", "d.node_id", "$2")+`) end
		from artifacts a where a.issue_key=$1 and a.kind='doc' and `+visibleDocumentWith("a", "$2", "$3")+`
		order by a.created_at,a.id`, s.issue, s.actor, s.viewer)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	roles := &displaymodel.IssueTreeDocuments{}
	list := []displaymodel.IssueTreeDocumentNode{}
	for rows.Next() {
		var doc displaymodel.IssueTreeDocumentNode
		var primary bool
		var role string
		if err := rows.Scan(&doc.ArtifactID, &doc.Slug, &primary, &role, &doc.BlockCount); err != nil {
			return nil, nil, err
		}
		switch {
		case primary:
			roles.Spec = &doc.ArtifactID
		case role == "verification" || doc.Slug == "verification-md":
			roles.Verification = &doc.ArtifactID
		case role == "plan" || doc.Slug == "plan-md":
			roles.Plan = &doc.ArtifactID
		case role == "decisions" || doc.Slug == "decisions-md":
		default:
			list = append(list, doc)
		}
	}
	return roles, list, rows.Err()
}

var treeIndexOwed = `with behind as materialized (
	select a.id,a.issue_key,a.slug,a.ref_key,true as named
	from artifacts a where a.issue_key=$1 and a.kind='doc' and ` + visibleDocumentWith("a", "$2", "$3") + ` and ` + refs.BlockIndexBehind("a.id") + `
)
select ` + refs.IndexOwed(`(
	select * from behind where $4='issue' or behind.ref_key=split_part($5,'#',1) or `+refs.MayHoldBlocks("behind.id", "array['check']")+`
)`)

// IndexOwed names the documents that the branch at position draws blocks from, or their counts, and
// whose newest version the block index does not hold yet. Beside the branch's own document those are
// the documents with checks, because a check stands under the requirement that it serves.
func (s *StoreSource) IndexOwed(ctx context.Context, position Position) (*displaymodel.IndexOwed, error) {
	switch position.Kind {
	case "issue", "artifact", "block":
	default:
		return nil, nil
	}
	if s.beforeTime != nil {
		return nil, nil
	}
	return s.indexOwed(ctx, treeIndexOwed, s.issue, s.actor, s.viewer, position.Kind, position.ID)
}

func (s *StoreSource) indexOwed(ctx context.Context, statement string, args ...any) (*displaymodel.IndexOwed, error) {
	var owed *displaymodel.IndexOwed
	if err := s.q.QueryRow(ctx, statement, args...).Scan(&owed); err != nil {
		return nil, fmt.Errorf("read the documents of the tree that the block index is behind of: %w", err)
	}
	return owed, nil
}

func visibleDocument(a string) string {
	return visibleDocumentWith(a, "$4", "$5")
}

var typedBlock = `(` + store.QuoteLiterals(refs.IssueTreeBlockTypes) + `)`

const roleDocument = `(a.is_primary or a.role in ('verification','plan','decisions') or a.slug in ('verification-md','plan-md','decisions-md'))`

var candidates = `
	select 'comment' as kind,c.id::text as id, '1' || c.created_at::text || '/' || c.id::text as order_key
	from comments c where p.kind='issue' and c.issue_key=p.id and ` + liveRootComment + `
	and ` + visible("comment", "c.id::text") + `
	and ($7::timestamptz is null or (c.created_at,c.id)<($7,$8::uuid))
	and not $9::boolean
	and ($10::timestamptz is null or (c.created_at,c.id)>=($10,$11::uuid))
	and ($12::timestamptz is null or (c.created_at,c.id)<=($12,$13::uuid))
	union all
	select 'comment',c.id::text,'1' || c.created_at::text || '/' || c.id::text
	from comments c where p.kind='comment' and c.issue_key=$6 and c.deleted_at is null and c.answers::text=p.id and ` + visible("comment", "c.id::text") + `
	union all
	select 'comment',c.id::text,'1' || c.created_at::text || '/' || c.id::text
	from comments c where p.kind='comment' and c.issue_key=$6 and c.deleted_at is null and c.answers is null and c.reply_to::text=p.id and ` + visible("comment", "c.id::text") + `
	union all
	select 'comment',c.id::text,'1' || c.created_at::text || '/' || c.id::text
	from comments c where p.kind='ask' and c.issue_key=$6 and c.deleted_at is null and c.answers is null and c.reply_to is null and c.ask_id::text=p.id and ` + visible("comment", "c.id::text") + `
	union all
	select 'ask',a.id::text,'1' || a.created_at::text || '/' || a.id::text
	from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.CreatedAt) + ` a where $7::timestamptz is null and p.kind='issue' and a.issue_key=p.id and ` + visible("ask", "a.id::text") + `
	union all
	select 'message',m.id::text,'1' || m.created_at::text || '/' || m.id::text
	from messages m where $7::timestamptz is null and p.kind='issue' and m.issue_key=p.id and m.deleted_at is null and m.in_reply_to is null and ` + visible("message", "m.id::text") + `
	union all
	select 'message',m.id::text,'1' || m.created_at::text || '/' || m.id::text
	from messages m where p.kind='message' and m.issue_key=$6 and m.deleted_at is null and m.in_reply_to::text=p.id and ` + visible("message", "m.id::text") + `
	union all
	select 'artifact',a.ref_key,'3' || a.created_at::text || '/' || a.ref_key
	from artifacts a where $7::timestamptz is null and p.kind='issue' and a.issue_key=p.id and a.kind='doc' and not ` + roleDocument + ` and ` + visibleDocument("a") + `
	union all
	select 'block',d.node_id,'2/' || (case when a.is_primary then '0' when a.role='verification' then '1' when a.role='plan' then '2' else '3' end) || '/' || a.id::text || '/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from artifacts a join document_blocks d on d.artifact_id=a.id
	where $7::timestamptz is null and p.kind='issue' and a.issue_key=p.id and a.kind='doc' and ` + roleDocument + ` and d.parent_block_id is null
	and d.type in ` + typedBlock + ` and ` + visibleDocument("a") + ` and ` + visible("block", "d.node_id") + `
	and (d.type<>'check' or 1<>(
		select count(distinct target.node_id) from block_refs r join document_blocks target on target.node_id=r.to_id and target.type='requirement'
		join artifacts spec on spec.id=target.artifact_id
		where r.artifact_id=d.artifact_id and r.block_id=d.block_id and r.kind='serves' and r.to_kind='block'
		and spec.issue_key=$6 and ` + visibleDocument("spec") + ` and ` + visible("block", "target.node_id") + `
	))
	union all
	select 'block',d.node_id,'2/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from artifacts a join document_blocks d on d.artifact_id=a.id
	where p.kind='artifact' and a.ref_key=p.id and a.issue_key=$6 and d.parent_block_id is null
	and d.type in ` + typedBlock + ` and ` + visibleDocument("a") + ` and ` + visible("block", "d.node_id") + `
	union all
	select 'block',d.node_id,'2/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from document_blocks parent join document_blocks d on d.artifact_id=parent.artifact_id and d.parent_block_id=parent.block_id
	join artifacts a on a.id=d.artifact_id
	where p.kind='block' and parent.node_id=p.id and a.issue_key=$6 and d.type in ` + typedBlock + `
	and ` + visibleDocument("a") + ` and ` + visible("block", "d.node_id") + `
	union all
	select 'block',d.node_id,'2/' || a.id::text || '/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from block_refs r join document_blocks d on d.artifact_id=r.artifact_id and d.block_id=r.block_id join artifacts a on a.id=d.artifact_id
	where p.kind='block' and r.to_kind='block' and r.to_id=p.id and r.kind='serves' and d.type='check'
	and d.parent_block_id is null and a.issue_key=$6 and ` + visibleDocument("a") + ` and ` + visible("block", "d.node_id") + `
	and p.id=(select min(eligible.node_id)
		from block_refs same
		join document_blocks eligible on eligible.node_id=same.to_id and eligible.type='requirement'
		join artifacts governing on governing.id=eligible.artifact_id
		where same.artifact_id=d.artifact_id and same.block_id=d.block_id and same.kind='serves' and same.to_kind='block'
			and governing.issue_key=$6 and ` + visibleDocument("governing") + ` and ` + visible("block", "eligible.node_id") + `
		having count(distinct eligible.node_id)=1)
	union all
	select ` + graphstore.AddressKindSQL("n.kind", "n.id") + `,n.id,'4' || n.made_at::text || '/' || n.kind || '/' || n.id
	from (` + graphstore.CurrentTupleRead(`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
	`t.to_kind=p.kind and t.to_id=p.id and t.kind='part_of' and t.to_kind<>'value'`) + `) edge
	join graph_nodes n on n.kind=edge.from_kind and n.id=edge.from_id
	where not ($7::timestamptz is not null and p.kind='issue')
	  and edge.asserted and n.state<>'gone' and n.kind not in ('artifact','ask','block','comment','issue','message')
	  and ` + refs.VisibleNode("n.kind", "n.id", "$4") + ` and ` + access.ProjectClause("n.project_key", "$5")

const parentsInput = `unnest($1::text[],$2::text[],$3::text[]) with ordinality p(kind,id,after,position)`

var countTreeSource = `select p.position, count(k.kind), count(k.kind) filter(where k.order_key collate "C" > p.after collate "C")
	from ` + parentsInput + ` left join lateral (select distinct * from (` + candidates + `) source) k on true
	group by p.position order by p.position`

var readTreeSource = `select p.position,k.kind,k.id,k.order_key,
	coalesce(c.body,m.body,ask.question,bt.text,a.name,n.attributes->>'text',n.attributes->>'heading',n.attributes->>'verdict',''),
	coalesce(d.type,n.supertag,k.kind),coalesce(n.state,'live'),coalesce(n.visibility,'project'),
	coalesce(n.made_at,c.created_at,m.created_at,ask.created_at,a.created_at),
	coalesce(n.made_by,c.author,m.author,ask.author,a.created_by),coalesce(n.attributes,'{}'::jsonb),
	d.block_id,d.artifact_id::text,da.slug,d.position,c.author
	from ` + parentsInput + `
	cross join lateral (select * from (select distinct * from (` + candidates + `) source) distinct_keys where order_key collate "C" > p.after collate "C" order by order_key collate "C" limit $14) k
	left join graph_nodes n on n.kind=case when k.kind='lens_block' then 'block' else k.kind end and n.id=k.id
	left join comments c on k.kind='comment' and c.id::text=k.id
	left join messages m on k.kind='message' and m.id::text=k.id
	left join ` + askrows.Judged(askrows.ID, askrows.Question, askrows.Author, askrows.CreatedAt) + ` ask on k.kind='ask' and ask.id::text=k.id
	left join artifacts a on k.kind='artifact' and a.ref_key=k.id
	left join document_blocks d on k.kind='block' and d.node_id=k.id
	left join artifacts da on da.id=d.artifact_id
	left join lateral (select t.text from document_block_history t where t.artifact_id=d.artifact_id and t.block_id=d.block_id order by t.version desc limit 1) bt on true
	order by p.position,k.order_key collate "C"`

func (s *StoreSource) arguments(positions []Position) []any {
	kinds, ids, after := make([]string, len(positions)), make([]string, len(positions)), make([]string, len(positions))
	for i, p := range positions {
		kinds[i], ids[i], after[i] = p.Kind, p.ID, p.After
	}
	var before any
	if s.beforeTime != nil {
		before = s.beforeID
	}
	var oldestAt, oldestID, newestAt, newestID any
	if s.window != nil && s.window.Oldest != nil && s.window.Newest != nil {
		oldestAt, oldestID = s.window.Oldest.MadeAt, s.window.Oldest.ID
		newestAt, newestID = s.window.Newest.MadeAt, s.window.Newest.ID
	}
	return []any{kinds, ids, after, s.actor, s.viewer, s.issue, s.beforeTime, before,
		s.window != nil && s.window.Oldest == nil, oldestAt, oldestID, newestAt, newestID}
}

func (s *StoreSource) counts(ctx context.Context, positions []Position, answers []Children) error {
	if len(positions) == 0 {
		return nil
	}
	rows, err := s.q.Query(ctx, countTreeSource, s.arguments(positions)...)
	if err != nil {
		return fmt.Errorf("count visible children: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var at, total, remaining int
		if err := rows.Scan(&at, &total, &remaining); err != nil {
			return err
		}
		answers[at-1].Total, answers[at-1].Remaining = total, remaining
	}
	return rows.Err()
}

func (s *StoreSource) Children(ctx context.Context, positions []Position, limit int) ([]Children, error) {
	result := make([]Children, len(positions))
	if err := s.counts(ctx, positions, result); err != nil {
		return nil, err
	}
	rows, err := s.q.Query(ctx, readTreeSource, append(s.arguments(positions), limit)...)
	if err != nil {
		return nil, fmt.Errorf("read tree source children: %w", err)
	}
	defer rows.Close()
	var next []Position
	var loaded []*displaymodel.IssueTreeNode
	for rows.Next() {
		var i int
		var child Child
		var actor, attrs, commentAuthor []byte
		var block, document, slug *string
		var position *int
		var made *time.Time
		n := &child.Node
		if err := rows.Scan(&i, &n.Kind, &n.ID, &child.Order, &n.Text, &n.Supertag, &n.State, &n.Visibility, &made, &actor, &attrs, &block, &document, &slug, &position, &commentAuthor); err != nil {
			return nil, fmt.Errorf("read tree node: %w", err)
		}
		p := positions[i-1]
		n.MadeAt, n.Role = made, "tree"
		n.Parent = &displaymodel.IssueTreeParent{Kind: p.Kind, ID: p.ID, Supertag: p.Kind}
		n.Author = []model.Actor{}
		if len(actor) != 0 {
			var who model.Actor
			if err := json.Unmarshal(actor, &who); err != nil {
				return nil, err
			}
			if who.Kind != "" {
				n.Author = append(n.Author, who)
			}
		}
		if len(commentAuthor) != 0 {
			var author model.Actor
			if err := json.Unmarshal(commentAuthor, &author); err != nil {
				return nil, fmt.Errorf("decode the author of comment %s: %w", n.ID, err)
			}
			n.Text = refs.ShownCommentBody(s.reads, author, n.Text)
		}
		n.Attributes = make(map[string]string)
		var values map[string]json.RawMessage
		if err := json.Unmarshal(attrs, &values); err != nil {
			return nil, err
		}
		for key, value := range values {
			if key == "text" || key == "rank" || key == graphstore.AttributePlace {
				continue
			}
			var text string
			if json.Unmarshal(value, &text) != nil {
				text = string(value)
			}
			n.Attributes[key] = text
		}
		if block != nil && document != nil && slug != nil {
			if position == nil {
				return nil, ErrDocumentOrderOwed
			}
			n.BlockID = *block
			n.Document = &displaymodel.IssueTreeDocument{ArtifactID: *document, Slug: *slug, Position: *position}
		}
		result[i-1].Rows = append(result[i-1].Rows, child)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range result {
		for j := range result[i].Rows {
			n := &result[i].Rows[j].Node
			next = append(next, Position{Kind: n.Kind, ID: n.ID})
			loaded = append(loaded, n)
		}
	}
	counts := make([]Children, len(next))
	if err := s.counts(ctx, next, counts); err != nil {
		return nil, err
	}
	for i, n := range loaded {
		n.ChildCount = counts[i].Total
	}
	return result, nil
}
