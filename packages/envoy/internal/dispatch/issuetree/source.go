package issuetree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	q              store.Queryer
	issue          string
	actor          any
	reads          model.Viewer
	viewer         []byte
	beforeTime     *time.Time
	beforeID       string
	window         *CommentWindow
	artifactOrders map[string]string
	placed         map[branchOwner]bool
	held           []string
	kept           []string
}

type branchOwner struct{ kind, id string }

func NewStoreSource(q store.Queryer, issue string, who model.Actor, viewer model.Viewer) *StoreSource {
	return &StoreSource{q: q, issue: issue, actor: refs.VisibilityArg(who), reads: viewer, viewer: access.VisibilityArgument(viewer),
		placed: map[branchOwner]bool{}}
}

func (s *StoreSource) ArtifactOrderID(order string) (string, bool) {
	id, ok := s.artifactOrders[order]
	return id, ok
}

// ResolveArtifactOrder answers the place in the issue's order of the document a cursor names. A
// caller can write a cursor by hand, so a document the reader may not see answers as one the issue
// does not hold. One retired or marked deleted since the page keeps its place.
func (s *StoreSource) ResolveArtifactOrder(ctx context.Context, artifactID string) (string, bool, error) {
	id, err := uuid.Parse(artifactID)
	if err != nil {
		return "", false, nil
	}
	var order string
	err = s.q.QueryRow(ctx, `select '3' || a.created_at::text || '/' || a.ref_key
		from artifacts a where a.id=$1::uuid and a.issue_key=$2 and a.kind='doc'
		and `+refs.VisibleKind("artifact", "a.ref_key", "$3")+` and `+access.DocumentClause("a", "$4"),
		id.String(), s.issue, s.actor, s.viewer).Scan(&order)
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

func rootComment(held string) string {
	return `(c.deleted_at is null or c.id::text=any(` + held + `)) and c.reply_to is null and c.answers is null and c.ask_id is null and c.artifact_id is null`
}

var readRootCommentWindow = `
	with recent as (
		select c.created_at,c.id
		from comments c
		where c.issue_key=$1 and ` + rootComment("$6::text[]") + ` and ` + refs.VisibleKind("comment", "c.id::text", "$2") + `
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
	if err := s.loadHeld(ctx); err != nil {
		return nil, err
	}
	rows, err := s.q.Query(ctx, readRootCommentWindow, s.issue, s.actor, s.beforeTime, beforeID, rootCommentWindowSize, s.heldArgument())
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
	if err := s.loadHeld(ctx); err != nil {
		return Position{}, err
	}
	row := s.q.QueryRow(ctx, `
	select k.kind from (
		select 'comment' kind from comments c where c.id=`+store.CanonicalUUID("$1")+`
		union all select 'ask' from `+askrows.Judged(askrows.ID, askrows.IssueKey)+` a where a.id=`+store.CanonicalUUID("$1")+`
		union all select 'artifact' from artifacts a where a.ref_key=$1
		union all select 'block' from document_blocks d where d.node_id=$1
		union all select `+graphstore.AddressKindSQL("n.kind", "n.id")+` from graph_nodes n where n.id=$1
		  and n.kind not in ('artifact','ask','block','comment','message','issue')
	) k where `+visiblePlacement("k.kind", "$1", "$2", "$3", "$4", "$5::text[]", "$6::text[]")+`
	order by k.kind limit 1`, id, s.issue, s.actor, s.viewer, s.heldArgument(), s.keptArgument())
	var kind string
	if err := row.Scan(&kind); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Position{}, nil
		}
		return Position{}, err
	}
	s.placed[branchOwner{kind, id}] = true
	return Position{Kind: kind, ID: id}, nil
}

var placedIssue = `select exists(select from issues i where i.key=$1 and ` + VisibleIssue("i", "$2", "$3") + `)`

var placedOwners = `select p.kind,p.id from unnest($1::text[],$2::text[]) p(kind,id) where ` + visiblePlacement("p.kind", "p.id", "$3", "$4", "$5", "$6::text[]", "$7::text[]")

var readHeldComments = `with recursive thread(root,kind,id,live) as (
	select c.id::text,'comment'::text,c.id,false from comments c
	where c.issue_key=$1 and c.deleted_at is not null and ` + refs.VisibleKind("comment", "c.id::text", "$2") + `
	union all
	select a.id::text,'ask',a.id,false from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Resolution) + ` a
	where a.issue_key=$1 and ` + conversationRetracted("a.resolution") + ` and ` + refs.VisibleKind("ask", "a.id::text", "$2") + `
	union
	select th.root,'comment',below.id,below.deleted_at is null from thread th
	cross join lateral (
		select r.id,r.deleted_at from comments r where th.kind='comment' and r.answers=th.id
		union all
		select r.id,r.deleted_at from comments r where th.kind='comment' and r.answers is null and r.reply_to=th.id
		union all
		select r.id,r.deleted_at from comments r where th.kind='ask' and r.answers is null and r.reply_to is null and r.ask_id=th.id
	) below
	where ` + refs.VisibleKind("comment", "below.id::text", "$2") + `
), alive as (
	select coalesce(array_agg(distinct th.root),'{}'::text[]) as roots from thread th where th.live
), holding as (
	select th.root,min(th.kind) filter (where th.id::text=th.root) as kind,bool_or(th.live) as live,bool_or(hit.found) as spec
	from thread th
	cross join lateral (select exists (
		select from (` + graphstore.CurrentTupleRead(`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
	`t.to_kind=any(`+graphstore.PostKindsSQL("th.kind")+`) and t.to_id=th.id::text and t.kind='part_of' and t.to_kind<>'value' and t.from_kind in `+treeSpecKinds) + `) edge
		join graph_nodes n on n.kind=edge.from_kind and n.id=edge.from_id
		where edge.asserted and ` + treeNodeShown("n", "$2", "$3", "(select alive.roots from alive)::text[]") + ` and ` + refs.VisibleNode("n.kind", "n.id", "$2") + `
		and ` + access.ProjectClause("n.project_key", "$3") + `) as found) hit
	group by th.root
)
select root,kind='comment' and spec,live or spec from holding where live or spec`

func (s *StoreSource) loadHeld(ctx context.Context) error {
	if s.held != nil {
		return nil
	}
	rows, err := s.q.Query(ctx, readHeldComments, s.issue, s.actor, s.viewer)
	if err != nil {
		return fmt.Errorf("read the deleted posts that hold a node the reader sees: %w", err)
	}
	s.held, s.kept = []string{}, []string{}
	var id string
	var held, kept bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &held, &kept}, func() error {
		if held {
			s.held = append(s.held, id)
		}
		if kept {
			s.kept = append(s.kept, id)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the deleted posts that hold a node the reader sees: %w", err)
	}
	return nil
}

func (s *StoreSource) heldArgument() []string {
	if s.held == nil {
		return []string{}
	}
	return s.held
}

func (s *StoreSource) keptArgument() []string {
	if s.kept == nil {
		return []string{}
	}
	return s.kept
}

// place decides, once for the source's snapshot, whether each position stands in the reader's
// visible tree. A row that a placed branch lists is placed by that listing. Children answers a
// position that is not placed with no rows, and arguments sends it with no kind, which no arm of
// candidates reads.
func (s *StoreSource) place(ctx context.Context, positions []Position) error {
	defer access.Span(ctx)()
	if err := s.loadHeld(ctx); err != nil {
		return err
	}
	var kinds, ids []string
	for _, p := range positions {
		owner := branchOwner{p.Kind, p.ID}
		if _, known := s.placed[owner]; known {
			continue
		}
		if p.Kind == "issue" && p.ID == s.issue {
			var placed bool
			if err := s.q.QueryRow(ctx, placedIssue, s.issue, s.actor, s.viewer).Scan(&placed); err != nil {
				return fmt.Errorf("read the visible issue of a tree: %w", err)
			}
			s.placed[owner] = placed
			continue
		}
		s.placed[owner] = false
		kinds, ids = append(kinds, p.Kind), append(ids, p.ID)
	}
	if len(kinds) == 0 {
		return nil
	}
	rows, err := s.q.Query(ctx, placedOwners, kinds, ids, s.issue, s.actor, s.viewer, s.heldArgument(), s.keptArgument())
	if err != nil {
		return fmt.Errorf("read the visible branches of a tree: %w", err)
	}
	var owner branchOwner
	if _, err := pgx.ForEachRow(rows, []any{&owner.kind, &owner.id}, func() error {
		s.placed[owner] = true
		return nil
	}); err != nil {
		return fmt.Errorf("read the visible branches of a tree: %w", err)
	}
	return nil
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
		case role == "decisions" || doc.Slug == refs.RetiredDecisionsSlug:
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
	select * from behind where $4='issue' or behind.ref_key=split_part($5,'#',1) or `+refs.MayHoldBlocks("behind.id", "array['check','requirement']")+`
)`)

// IndexOwed names the documents that the branch at position draws blocks from, or their counts, and
// whose newest version the block index does not hold yet. Beside the branch's own document those are
// the documents with checks or requirements, because a check stands under a requirement only
// while it serves no other one.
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

const roleDocument = `(a.is_primary or coalesce(a.role,'') in ('verification','plan','decisions') or a.slug in ('verification-md','plan-md','` + refs.RetiredDecisionsSlug + `'))`

func eligibleBlock(alias, actor string) string {
	return fmt.Sprintf("octet_length(%s.node_id)<=%d and ", alias, graphstore.MaxAddressBytes) +
		refs.VisibleKind("block", alias+".node_id", actor)
}

// VisibleIssue is the SQL test that a reader may see the issue row alias: actor and viewer name the
// parameters that hold the reader and the projects they see.
func VisibleIssue(alias, actor, viewer string) string {
	return refs.VisibleKind("issue", alias+".key", actor) + ` and ` + access.ProjectClause(alias+".project_key", viewer)
}

func visibleTreePosition(position, issue, actor, viewer, deleted, kept string) string {
	kind, id := position+".kind", position+".id"
	return `(case ` + kind + `
		when 'issue' then exists (
			select from issues placement_issue where placement_issue.key=` + id + ` and placement_issue.key=` + issue + `
			and ` + VisibleIssue("placement_issue", actor, viewer) + `)
		when 'artifact' then exists (
			select from artifacts placement_document
			where placement_document.ref_key=` + id + ` and placement_document.issue_key=` + issue + `
			and ` + visibleDocumentWith("placement_document", actor, viewer) + `)
		when 'block' then exists (
			select from document_blocks placement_block join artifacts placement_document on placement_document.id=placement_block.artifact_id
			where placement_block.node_id=` + id + ` and placement_document.issue_key=` + issue + ` and placement_document.kind='doc'
			and ` + refs.VisibleKind("block", "placement_block.node_id", actor) + `
			and ` + visibleDocumentWith("placement_document", actor, viewer) + `)
		when 'comment' then exists (
			select from comments placement_comment where placement_comment.id=` + store.CanonicalUUID(id) + ` and placement_comment.issue_key=` + issue + `
			and (` + deleted + `)
			and ` + refs.VisibleKind("comment", "placement_comment.id::text", actor) + `)
		when 'ask' then exists (
			select from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` placement_ask where placement_ask.id=` + store.CanonicalUUID(id) + ` and placement_ask.issue_key=` + issue + `
			and ` + refs.VisibleKind("ask", "placement_ask.id::text", actor) + `)
		else exists (
			select from graph_nodes placement_node where placement_node.kind=` + kind + ` and placement_node.id=` + id + `
			and ` + treeNodeShown("placement_node", actor, viewer, kept) + ` and ` + refs.VisibleNode("placement_node.kind", "placement_node.id", actor) + `
			and ` + access.ProjectClause("placement_node.project_key", viewer) + `)
		end)`
}

var treeSpecKinds = `(` + store.QuoteLiterals(refs.ConversationNodeKinds) + `)`

const treeGraphArmExcluded = `('artifact','ask','block','comment','issue','message')`

func treeNodeListedAlone(alias string) string {
	return `(` + alias + `.kind not in ` + treeGraphArmExcluded + ` and (` + alias + `.state<>'` + graphstore.StateGone + `' or ` +
		alias + `.kind in ` + treeSpecKinds + ` and not ` + conversationWithdrawn(alias) + `))`
}

func treeNodeBelow(parent, alias, actor, viewer, test string) string {
	return `exists (
		select from (` + graphstore.CurrentTupleRead(`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
		`t.to_kind=`+parent+`.kind and t.to_id=`+parent+`.id and t.kind='part_of' and t.to_kind<>'value'`) + `) ` + alias + `_edge
		join graph_nodes ` + alias + ` on ` + alias + `.kind=` + alias + `_edge.from_kind and ` + alias + `.id=` + alias + `_edge.from_id
		where ` + alias + `_edge.asserted and ` + refs.VisibleNode(alias+".kind", alias+".id", actor) + `
		and ` + access.ProjectClause(alias+".project_key", viewer) + ` and ` + test + `)`
}

func treePostBelow(parent, actor, kept string) string {
	post := parent + `_post`
	return `exists (
		select from (` + graphstore.CurrentTupleRead(`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
		`t.to_kind=`+parent+`.kind and t.to_id=`+parent+`.id and t.kind='part_of' and t.to_kind<>'value' and t.from_kind in ('ask','comment','message')`) + `) ` + post + `
		where ` + post + `.asserted and case when ` + post + `.from_kind='ask' then exists (
			select from ` + askrows.Judged(askrows.ID, askrows.Resolution) + ` ` + post + `_ask where ` + post + `_ask.id=` + store.CanonicalUUID(post+".from_id") + `
			and ` + refs.VisibleKind("ask", post+"_ask.id::text", actor) + ` and (not ` + conversationRetracted(post+"_ask.resolution") + ` or ` + post + `_ask.id::text=any(` + kept + `)))
		else exists (
			select from comments ` + post + `_comment where ` + post + `_comment.id=` + store.CanonicalUUID(post+".from_id") + `
			and (` + post + `_comment.deleted_at is null or ` + post + `_comment.id::text=any(` + kept + `)) and ` + post + `_comment.answers is null and ` + post + `_comment.reply_to is null and ` + post + `_comment.ask_id is null
			and ` + refs.VisibleKind("comment", post+"_comment.id::text", actor) + `) end)`
}

func treeNodeShown(alias, actor, viewer, kept string) string {
	withdrawnHolding := alias + `_below.kind in ` + treeSpecKinds + ` and ` + alias + `_below.state='` + graphstore.StateGone + `' and ` +
		conversationWithdrawn(alias+`_below`) + ` and (` + treeNodeBelow(alias+`_below`, alias+`_held`, actor, viewer, treeNodeListedAlone(alias+`_held`)) +
		` or ` + treePostBelow(alias+`_below`, actor, kept) + `)`
	return `(` + alias + `.state<>'` + graphstore.StateGone + `' or ` + alias + `.kind in ` + treeSpecKinds + ` and (not ` + conversationWithdrawn(alias) +
		` or ` + treeNodeBelow(alias, alias+`_below`, actor, viewer, `(`+treeNodeListedAlone(alias+`_below`)+` or `+withdrawnHolding+`)`) +
		` or ` + treePostBelow(alias, actor, kept) + `))`
}

func visiblePlacement(kind, id, issue, actor, viewer, held, kept string) string {
	return `exists (
		with recursive placed(kind,id) as (
			select initial.kind,initial.id from (values ((` + kind + `)::text,(` + id + `)::text)) initial(kind,id)
			where ` + visibleTreePosition("initial", issue, actor, viewer, `placement_comment.deleted_at is null or placement_comment.id::text=any(`+held+`)`, kept) + `
			union
			select placement_parent.kind,placement_parent.id from placed child
			cross join lateral (
				select ` + graphstore.PostKindSQL("edge.to_kind") + ` as kind,edge.to_id as id
				from (` + graphstore.CurrentTupleRead(`t.to_kind,t.to_id`, `t.to_kind,t.to_id,t.asserted`,
		`t.from_kind=child.kind and t.from_id=child.id and t.kind='part_of' and t.to_kind<>'value'
		and child.kind not in ('issue','artifact','block','comment','ask','message')`) + `) edge
				where edge.asserted
				union all
				select 'issue',a.issue_key from artifacts a where child.kind='artifact' and a.ref_key=child.id
				union all
				select case when d.parent_block_id is null then 'artifact' else 'block' end,
					case when d.parent_block_id is null then a.ref_key else parent.node_id end
				from document_blocks d join artifacts a on a.id=d.artifact_id
				left join document_blocks parent on parent.artifact_id=d.artifact_id and parent.block_id=d.parent_block_id
				where child.kind='block' and d.node_id=child.id
				union all
				select case when coalesce(c.answers,c.reply_to) is not null then 'comment' when c.ask_id is not null then 'ask' else 'issue' end,
					coalesce(coalesce(c.answers,c.reply_to,c.ask_id)::text,c.issue_key)
				from comments c where child.kind='comment' and c.id=` + store.CanonicalUUID("child.id") + `
				union all
				select 'issue',a.issue_key from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` a where child.kind='ask' and a.id=` + store.CanonicalUUID("child.id") + `
			) placement_parent
			where ` + visibleTreePosition("placement_parent", issue, actor, viewer, "true", kept) + `
		)
		select from placed where kind='issue' and id=` + issue + `)`
}

var selectedRequirementParent = `(select min(eligible.node_id)
	from block_refs same
	join document_blocks eligible on eligible.node_id=same.to_id and eligible.type='requirement'
	join artifacts governing on governing.id=eligible.artifact_id
	where d.type='check' and d.parent_block_id is null
		and same.artifact_id=d.artifact_id and same.block_id=d.block_id
		and same.kind='serves' and same.to_kind='block'
		and governing.issue_key=$6 and ` + visibleDocument("governing") + `
		and ` + eligibleBlock("eligible", "$4") + `
		and exists (
			with recursive chain(block_id,parent_block_id) as (
				select eligible.block_id,eligible.parent_block_id
				union
				select ancestor.block_id,ancestor.parent_block_id
				from chain join document_blocks ancestor
				  on ancestor.artifact_id=eligible.artifact_id and ancestor.block_id=chain.parent_block_id
				where ancestor.type in ` + typedBlock + ` and ` + eligibleBlock("ancestor", "$4") + `
			)
			select from chain where parent_block_id is null
		)
	having count(distinct eligible.node_id)=1)`

var candidates = `select 'comment' as kind,c.id::text as id, '1' || c.created_at::text || '/' || c.id::text as order_key
	from comments c where p.kind='issue' and c.issue_key=p.id and ` + rootComment("$14::text[]") + `
	and ` + visible("comment", "c.id::text") + `
	and ($7::timestamptz is null or (c.created_at,c.id)<($7,$8::uuid))
	and not $9::boolean
	and ($10::timestamptz is null or (c.created_at,c.id)>=($10,$11::uuid))
	and ($12::timestamptz is null or (c.created_at,c.id)<=($12,$13::uuid))
	union all
	select 'comment',c.id::text,'1' || c.created_at::text || '/' || c.id::text
	from comments c where p.kind='comment' and c.issue_key=$6 and (c.deleted_at is null or c.id::text=any($14::text[])) and c.answers::text=p.id and ` + visible("comment", "c.id::text") + `
	union all
	select 'comment',c.id::text,'1' || c.created_at::text || '/' || c.id::text
	from comments c where p.kind='comment' and c.issue_key=$6 and (c.deleted_at is null or c.id::text=any($14::text[])) and c.answers is null and c.reply_to::text=p.id and ` + visible("comment", "c.id::text") + `
	union all
	select 'comment',c.id::text,'1' || c.created_at::text || '/' || c.id::text
	from comments c where p.kind='ask' and c.issue_key=$6 and (c.deleted_at is null or c.id::text=any($14::text[])) and c.answers is null and c.reply_to is null and c.ask_id::text=p.id and ` + visible("comment", "c.id::text") + `
	union all
	select 'ask',a.id::text,'1' || a.created_at::text || '/' || a.id::text
	from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.CreatedAt) + ` a where $7::timestamptz is null and p.kind='issue' and a.issue_key=p.id and ` + visible("ask", "a.id::text") + `
	union all
	select 'artifact',a.ref_key,'3' || a.created_at::text || '/' || a.ref_key
	from artifacts a where $7::timestamptz is null and p.kind='issue' and a.issue_key=p.id and a.kind='doc' and not ` + roleDocument + ` and ` + visibleDocument("a") + `
	union all
	select 'block',d.node_id,'2/' || (case when a.is_primary then '0' when a.role='verification' then '1' when a.role='plan' then '2' else '3' end) || '/' || a.id::text || '/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from artifacts a join document_blocks d on d.artifact_id=a.id
	where $7::timestamptz is null and p.kind='issue' and a.issue_key=p.id and a.kind='doc' and ` + roleDocument + ` and d.parent_block_id is null
	and d.type in ` + typedBlock + ` and ` + visibleDocument("a") + ` and ` + eligibleBlock("d", "$4") + `
	and ` + selectedRequirementParent + ` is null
	union all
	select 'block',d.node_id,'2/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from artifacts a join document_blocks d on d.artifact_id=a.id
	where p.kind='artifact' and a.ref_key=p.id and a.issue_key=$6 and d.parent_block_id is null
	and d.type in ` + typedBlock + ` and ` + visibleDocument("a") + ` and ` + eligibleBlock("d", "$4") + `
	and ` + selectedRequirementParent + ` is null
	union all
	select 'block',d.node_id,'2/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from document_blocks parent join document_blocks d on d.artifact_id=parent.artifact_id and d.parent_block_id=parent.block_id
	join artifacts a on a.id=d.artifact_id
	where p.kind='block' and parent.node_id=p.id and a.issue_key=$6 and d.type in ` + typedBlock + `
	and ` + visibleDocument("a") + ` and ` + eligibleBlock("d", "$4") + `
	union all
	select 'block',d.node_id,'2/' || a.id::text || '/' || lpad(coalesce(d.position,0)::text,10,'0') || '/' || d.node_id
	from block_refs r join document_blocks d on d.artifact_id=r.artifact_id and d.block_id=r.block_id join artifacts a on a.id=d.artifact_id
	where p.kind='block' and r.to_kind='block' and r.to_id=p.id and r.kind='serves' and d.type='check'
	and d.parent_block_id is null and a.issue_key=$6 and ` + visibleDocument("a") + ` and ` + eligibleBlock("d", "$4") + `
	and p.id=` + selectedRequirementParent + `
	union all
	select ` + graphstore.AddressKindSQL("n.kind", "n.id") + `,n.id,'4' || n.made_at::text || '/' || n.kind || '/' || n.id
	from (` + graphstore.CurrentTupleRead(`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
	`t.to_kind=any(`+graphstore.PostKindsSQL("p.kind")+`) and t.to_id=p.id and t.kind='part_of' and t.to_kind<>'value'`) + `) edge
	join graph_nodes n on n.kind=edge.from_kind and n.id=edge.from_id
	where not ($7::timestamptz is not null and p.kind='issue')
	  and edge.asserted and ` + treeNodeShown("n", "$4", "$5", "$15::text[]") + ` and n.kind not in ` + treeGraphArmExcluded + `
	  and ` + refs.VisibleNode("n.kind", "n.id", "$4") + ` and ` + access.ProjectClause("n.project_key", "$5")

const parentsInput = `unnest($1::text[],$2::text[],$3::text[]) with ordinality p(kind,id,after,position)`

var countTreeSource = `select p.position, count(k.kind), count(k.kind) filter(where k.order_key collate "C" > p.after collate "C")
	from ` + parentsInput + ` left join lateral (select distinct * from (` + candidates + `) source) k on true
	group by p.position order by p.position`

var readTreeSource = `select p.position,k.kind,k.id,k.order_key,
	coalesce(c.body,ask.question,bt.text,a.name,n.attributes->>'text',n.attributes->>'heading',n.attributes->>'verdict',''),
	coalesce(d.type,n.supertag,k.kind),coalesce(n.state,'live'),coalesce(n.visibility,'project'),
	coalesce(n.made_at,c.created_at,ask.created_at,a.created_at),
	coalesce(n.made_by,c.author,ask.author,a.created_by),coalesce(n.attributes,'{}'::jsonb),
	d.block_id,d.artifact_id::text,da.slug,d.position,stands.version,a.id::text,c.author,c.deleted_at,c.deleted_by
	from ` + parentsInput + `
	cross join lateral (select * from (select distinct * from (` + candidates + `) source) distinct_keys where order_key collate "C" > p.after collate "C" order by order_key collate "C" limit $16) k
	left join graph_nodes n on n.kind=case when k.kind='lens_block' then 'block' else k.kind end and n.id=k.id
	left join comments c on k.kind='comment' and c.id::text=k.id
	left join ` + askrows.Judged(askrows.ID, askrows.Question, askrows.Author, askrows.CreatedAt) + ` ask on k.kind='ask' and ask.id::text=k.id
	left join artifacts a on k.kind='artifact' and a.ref_key=k.id
	left join document_blocks d on k.kind='block' and d.node_id=k.id
	left join document_block_versions indexed on indexed.artifact_id=d.artifact_id
	left join lateral (select ` + refs.BlockTextVersion("d", "indexed") + ` as version) stands on true
	left join artifacts da on da.id=d.artifact_id
	left join lateral (
		select t.text from document_block_history t
		where t.artifact_id=d.artifact_id and t.block_id=d.block_id and t.version<=stands.version
		order by t.version desc limit 1
	) bt on true
	order by p.position,k.order_key collate "C"`

func (s *StoreSource) arguments(positions []Position) []any {
	kinds, ids, after := make([]string, len(positions)), make([]string, len(positions)), make([]string, len(positions))
	for i, p := range positions {
		if s.placed[branchOwner{p.Kind, p.ID}] {
			kinds[i], ids[i], after[i] = p.Kind, p.ID, p.After
		}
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
		s.window != nil && s.window.Oldest == nil, oldestAt, oldestID, newestAt, newestID, s.heldArgument(), s.keptArgument()}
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
	if err := s.place(ctx, positions); err != nil {
		return nil, err
	}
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
		var artifactID *string
		var position, textVersion *int
		var made, deletedAt *time.Time
		var deletedBy []byte
		n := &child.Node
		if err := rows.Scan(&i, &n.Kind, &n.ID, &child.Order, &n.Text, &n.Supertag, &n.State, &n.Visibility, &made, &actor, &attrs, &block, &document, &slug, &position, &textVersion, &artifactID, &commentAuthor, &deletedAt, &deletedBy); err != nil {
			return nil, fmt.Errorf("read tree node: %w", err)
		}
		if n.Kind == "artifact" && artifactID != nil {
			if s.artifactOrders == nil {
				s.artifactOrders = make(map[string]string)
			}
			s.artifactOrders[child.Order] = *artifactID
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
		if deletedAt != nil {
			by, err := conversationActor(deletedBy)
			if err != nil {
				return nil, fmt.Errorf("decode who deleted comment %s: %w", n.ID, err)
			}
			n.Text, n.State, n.DeletedAt = "", stateDeleted, deletedAt
			if by.Kind != "" {
				n.DeletedBy = &by
			}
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
			if position == nil || textVersion == nil {
				return nil, ErrDocumentOrderOwed
			}
			n.BlockID = *block
			n.Document = &displaymodel.IssueTreeDocument{ArtifactID: *document, Slug: *slug, Position: *position, TextVersion: *textVersion}
		}
		result[i-1].Rows = append(result[i-1].Rows, child)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := s.fillSpecNodes(ctx, positions, result); err != nil {
		return nil, err
	}
	for i := range result {
		for j := range result[i].Rows {
			n := &result[i].Rows[j].Node
			s.placed[branchOwner{n.Kind, n.ID}] = true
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

func (s *StoreSource) fillSpecNodes(ctx context.Context, positions []Position, result []Children) error {
	var listed []conversationRow
	var nodes []*displaymodel.IssueTreeNode
	for i := range result {
		for j := range result[i].Rows {
			if n := &result[i].Rows[j].Node; slices.Contains(refs.ConversationNodeKinds, n.Kind) {
				listed = append(listed, conversationRow{kind: n.Kind, id: n.ID, aboveKind: positions[i].Kind, aboveID: positions[i].ID})
				nodes = append(nodes, n)
			}
		}
	}
	if len(listed) == 0 {
		return nil
	}
	held, err := s.conversationNodes(ctx, listed, func(author model.Actor, text string) string { return refs.ShownCommentBody(s.reads, author, text) })
	if err != nil {
		return err
	}
	for index, n := range nodes {
		h := held[index]
		n.Text, n.State, n.Attributes, n.Rank, n.Revision = h.Text, h.State, h.Attributes, h.Rank, h.Revision
		n.Serves, n.InformedBy = h.Serves, h.InformedBy
		n.RejectedBy, n.RejectedAt, n.WithdrawnBy, n.WithdrawnAt = h.RejectedBy, h.RejectedAt, h.WithdrawnBy, h.WithdrawnAt
	}
	return nil
}
