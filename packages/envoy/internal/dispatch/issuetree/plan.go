package issuetree

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

var planIssues = `with recursive held(key,title,status,parent,path,visible,closed,rank) as (
	select i.key,i.title,i.status,''::text,array[i.key],true,(i.closed_at is not null or i.status='done'),''::text collate "C"
	from issues i where i.key=$1
	union all
	select i.key,i.title,i.status,case when h.visible then h.key else h.parent end,
	       h.path||i.key,` + refs.VisibleKind("issue", "i.key", "$2") + ` and ` + access.ProjectClause("i.project_key", "$3") + `,
	       h.closed or i.closed_at is not null or i.status='done',(h.rank||i.rank||chr(1)||i.key||chr(1)) collate "C"
	from held h join issues i on i.parent_key=h.key where not i.key=any(h.path)
)
select h.key,h.title,h.status,h.parent,h.closed,
       array(select l.target_key from issue_links l join held target on target.key=l.target_key and target.visible
             where l.issue_key=h.key and l.kind='blocked_by' order by l.target_key)
from held h where h.visible order by h.rank collate "C"`

var planDocuments = `select distinct on(a.issue_key) a.id::text,v.number,b.version
from artifacts a
join lateral (select number from artifact_versions where artifact_id=a.id order by number desc limit 1) v on true
left join document_block_versions b on b.artifact_id=a.id
where a.issue_key=any($1) and a.kind='doc' and (a.role='plan' or a.slug='plan-md') and ` + visibleDocumentWith("a", "$2", "$3") + `
order by a.issue_key,(a.role is not distinct from 'plan') desc,a.created_at desc,a.id`

var planBlocks = `with recursive plans(artifact_id,version) as (
	select * from unnest($1::uuid[],$2::integer[])
), closed_blocks(artifact_id,block_id) as (
	select d.artifact_id,d.block_id
	from plans a join document_blocks d on d.artifact_id=a.artifact_id
	join graph_nodes n on n.kind='block' and n.id=d.node_id and n.state='overtaken'
	where ` + refs.VisibleKind("block", "d.node_id", "$3") + `
	union
	select d.artifact_id,d.block_id
	from closed_blocks c join document_blocks d on d.artifact_id=c.artifact_id and d.parent_block_id=c.block_id
)
select a.issue_key,d.node_id,d.block_id,d.type,coalesce(n.state,'live'),coalesce(n.visibility,'project'),
       n.made_at,n.made_by,coalesce(n.attributes,'{}'::jsonb),a.id::text,a.slug,d.position,p.version,c.block_id is not null
from plans p join artifacts a on a.id=p.artifact_id join document_blocks d on d.artifact_id=a.id
left join graph_nodes n on n.kind='block' and n.id=d.node_id
left join closed_blocks c on c.artifact_id=d.artifact_id and c.block_id=d.block_id
where d.type in ('plan_task','plan_role') and n.state is distinct from 'gone' and ` + refs.VisibleKind("block", "d.node_id", "$3") + `
order by a.issue_key,d.position nulls last,d.node_id`

var planPointers = `select distinct source.id,link.kind,link.to_id
from unnest($1::text[],$2::uuid[],$3::text[]) source(id,artifact,block)
cross join lateral (
	select r.kind,r.to_id from block_refs r where r.artifact_id=source.artifact and r.block_id=source.block
		and r.to_kind='block' and r.kind in ('needs','serves')
) link
left join document_blocks target on target.node_id=link.to_id
left join artifacts a on a.id=target.artifact_id
left join issues i on i.key=a.issue_key
where (link.kind='needs' and link.to_id=any($1)) or
	(link.kind='serves' and target.type='requirement' and ` + refs.VisibleKind("block", "target.node_id", "$4") + ` and ` +
	visibleDocumentWith("a", "$4", "$5") + ` and ` + refs.VisibleKind("issue", "i.key", "$4") + ` and ` + access.ProjectClause("i.project_key", "$5") + `)
order by source.id,link.kind,link.to_id`

// planNeedRows reads the stored qualified plan needs of the Plan's issues ($1) into other issues
// (workflowstore.QualifiedNeedsOfStatement), each target an issue the reader may see ($2, $3), as a
// blocked_by target must be. A target outside the read's issues still answers, as a serves pointer
// names a requirement outside them.
var planNeedRows = `select e.waiter,e.task,e.target,e.reference
from (` + workflowstore.QualifiedNeedsOfStatement + `) e
join issues i on i.key=e.target
where ` + refs.VisibleKind("issue", "i.key", "$2") + ` and ` + access.ProjectClause("i.project_key", "$3") + `
order by e.waiter collate "C",e.target collate "C",e.task collate "C",e.reference collate "C"`

// PlanNeedsKind is the kind of the tuple from a waiting task, or its issue where the Plan holds
// no row of the task, to the issue a stored qualified plan need of its selected plan names.
const PlanNeedsKind = "plan_needs"

type planIssue struct {
	key, title, status, parent string
	closed                     bool
	tasks                      []string
	needs                      []string
	planNeeds                  []displaymodel.IssueTreeTuple
}

type planBlock struct {
	node     displaymodel.IssueTreeNode
	pointers []displaymodel.IssueTreeTuple
	closed   bool
}

type Plan struct {
	Nodes    []displaymodel.IssueTreeNode
	Pointers map[string][]displaymodel.IssueTreeTuple
}

func (s *StoreSource) planDocuments(ctx context.Context, keys []string) ([]string, []int, error) {
	rows, err := s.q.Query(ctx, planDocuments, keys, s.actor, s.viewer)
	if err != nil {
		return nil, nil, fmt.Errorf("read Plan document versions: %w", err)
	}
	defer rows.Close()
	var documents []string
	var versions []int
	for rows.Next() {
		var id string
		var newest int
		var indexed *int
		if err := rows.Scan(&id, &newest, &indexed); err != nil {
			return nil, nil, err
		}
		if indexed == nil || *indexed != newest {
			return nil, nil, ErrDocumentOrderOwed
		}
		documents = append(documents, id)
		versions = append(versions, newest)
	}
	return documents, versions, rows.Err()
}

func (s *StoreSource) Plan(ctx context.Context) (Plan, error) {
	rows, err := s.q.Query(ctx, planIssues, s.issue, s.actor, s.viewer)
	if err != nil {
		return Plan{}, fmt.Errorf("read Plan issue scope: %w", err)
	}
	defer rows.Close()
	var keys []string
	issues := make(map[string]*planIssue)
	for rows.Next() {
		i := new(planIssue)
		if err := rows.Scan(&i.key, &i.title, &i.status, &i.parent, &i.closed, &i.needs); err != nil {
			return Plan{}, err
		}
		keys = append(keys, i.key)
		issues[i.key] = i
	}
	if err := rows.Err(); err != nil {
		return Plan{}, err
	}
	rows.Close()
	edges, err := s.planNeeds(ctx, keys)
	if err != nil {
		return Plan{}, err
	}
	documents, versions, err := s.planDocuments(ctx, keys)
	if err != nil {
		return Plan{}, err
	}
	if len(documents) == 0 {
		attachPlanNeeds(edges, issues, nil)
		return projectPlan(keys, issues, nil), nil
	}
	rows, err = s.q.Query(ctx, planBlocks, documents, versions, s.actor)
	if err != nil {
		return Plan{}, fmt.Errorf("read indexed Plan tasks: %w", err)
	}
	defer rows.Close()
	blocks := make(map[string]*planBlock)
	var ids, docs, blockIDs []string
	for rows.Next() {
		b := new(planBlock)
		n := &b.node
		var madeAt *time.Time
		var actor, attributes []byte
		var position *int
		document := new(displaymodel.IssueTreeDocument)
		if err := rows.Scan(&n.Issue, &n.ID, &n.BlockID, &n.Supertag, &n.State, &n.Visibility, &madeAt, &actor, &attributes, &document.ArtifactID, &document.Slug, &position, &document.Version, &b.closed); err != nil {
			return Plan{}, err
		}
		if position == nil {
			return Plan{}, ErrDocumentOrderOwed
		}
		document.Position, document.TextVersion = *position, document.Version
		n.Document, n.Kind, n.Role, n.MadeAt = document, "block", "query", madeAt
		n.Parent = &displaymodel.IssueTreeParent{ID: n.Issue, Kind: "issue", Supertag: "issue", FirstLine: issues[n.Issue].title}
		n.Author = []model.Actor{}
		if len(actor) > 0 {
			var by model.Actor
			if err := json.Unmarshal(actor, &by); err != nil {
				return Plan{}, err
			}
			if by.Kind != "" {
				n.Author = append(n.Author, by)
			}
		}
		var stored map[string]json.RawMessage
		if err := json.Unmarshal(attributes, &stored); err != nil {
			return Plan{}, err
		}
		n.Attributes = map[string]string{}
		for key, value := range stored {
			if key == "text" || key == "rank" || key == graphstore.AttributePlace {
				continue
			}
			var text string
			if json.Unmarshal(value, &text) != nil {
				text = string(value)
			}
			n.Attributes[key] = text
		}
		blocks[n.ID] = b
		issues[n.Issue].tasks = append(issues[n.Issue].tasks, n.ID)
		ids, docs, blockIDs = append(ids, n.ID), append(docs, document.ArtifactID), append(blockIDs, n.BlockID)
	}
	if err := rows.Err(); err != nil {
		return Plan{}, err
	}
	rows.Close()
	rows, err = s.q.Query(ctx, planPointers, ids, docs, blockIDs, s.actor, s.viewer)
	if err != nil {
		return Plan{}, fmt.Errorf("read Plan task pointers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var link displaymodel.IssueTreeTuple
		if err := rows.Scan(&link.From.ID, &link.Kind, &link.To.ID); err != nil {
			return Plan{}, err
		}
		link.From.Kind, link.To.Kind = "block", "block"
		b := blocks[link.From.ID]
		b.pointers = append(b.pointers, link)
	}
	if err := rows.Err(); err != nil {
		return Plan{}, err
	}
	attachPlanNeeds(edges, issues, blocks)
	return projectPlan(keys, issues, blocks), nil
}

func (s *StoreSource) planNeeds(ctx context.Context, keys []string) ([]workflowstore.QualifiedNeedEdge, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := s.q.Query(ctx, planNeedRows, keys, s.actor, s.viewer)
	if err != nil {
		return nil, fmt.Errorf("read Plan qualified needs: %w", err)
	}
	return workflowstore.ScanQualifiedNeedEdges(rows)
}

// attachPlanNeeds puts each stored qualified plan need on the Plan row of its waiting task, the
// task block of the waiter whose block id is the task's key, else on the waiter's issue row.
func attachPlanNeeds(edges []workflowstore.QualifiedNeedEdge, issues map[string]*planIssue, blocks map[string]*planBlock) {
	for _, edge := range edges {
		waiter := issues[edge.Waiter]
		if waiter == nil {
			continue
		}
		link := displaymodel.IssueTreeTuple{Kind: PlanNeedsKind, From: displaymodel.IssueTreeEnd{Kind: "issue", ID: edge.Waiter},
			To: displaymodel.IssueTreeEnd{Kind: "issue", ID: edge.Target}}
		task := slices.IndexFunc(waiter.tasks, func(id string) bool {
			b := blocks[id]
			return b.node.Supertag == "plan_task" && b.node.BlockID == edge.Task
		})
		if task < 0 {
			waiter.planNeeds = append(waiter.planNeeds, link)
			continue
		}
		b := blocks[waiter.tasks[task]]
		link.From = displaymodel.IssueTreeEnd{Kind: "block", ID: b.node.ID}
		b.pointers = append(b.pointers, link)
	}
}

type planVertex struct {
	issue, block string
	done         bool
}

type planSchedule struct {
	vertices   []planVertex
	needs      [][]int
	components [][]int
}

func newPlanSchedule(keys []string, issues map[string]*planIssue, blocks map[string]*planBlock) planSchedule {
	var g planSchedule
	starts, ends, tasks := make(map[string]int), make(map[string]int), make(map[string]int)
	add := func(v planVertex) int {
		id := len(g.vertices)
		g.vertices = append(g.vertices, v)
		g.needs = append(g.needs, nil)
		return id
	}
	for _, key := range keys {
		i := issues[key]
		if i.closed {
			continue
		}
		starts[key] = add(planVertex{issue: key})
		for _, id := range i.tasks {
			b := blocks[id]
			if b.node.Supertag == "plan_task" && !b.closed {
				tasks[id] = add(planVertex{issue: key, block: id})
			}
		}
		ends[key] = add(planVertex{issue: key, done: true})
	}
	for _, key := range keys {
		i := issues[key]
		start, ok := starts[key]
		if !ok {
			continue
		}
		finish := ends[key]
		g.needs[finish] = append(g.needs[finish], start)
		if parent, ok := starts[i.parent]; ok {
			g.needs[start] = append(g.needs[start], parent)
			g.needs[ends[i.parent]] = append(g.needs[ends[i.parent]], finish)
		}
		for _, key := range i.needs {
			if need, ok := ends[key]; ok {
				g.needs[start] = append(g.needs[start], need)
			}
		}
		for _, id := range i.tasks {
			vertex, ok := tasks[id]
			if !ok {
				continue
			}
			g.needs[finish] = append(g.needs[finish], vertex)
			g.needs[vertex] = append(g.needs[vertex], start)
			for _, link := range blocks[id].pointers {
				if need, ok := tasks[link.To.ID]; ok && link.Kind == "needs" {
					g.needs[vertex] = append(g.needs[vertex], need)
				}
			}
		}
	}
	g.findComponents()
	return g
}

func (g *planSchedule) findComponents() {
	n := len(g.vertices)
	index, low, active := make([]int, n), make([]int, n), make([]bool, n)
	var stack []int
	next := 0
	var visit func(int)
	visit = func(v int) {
		next++
		index[v], low[v], active[v] = next, next, true
		stack = append(stack, v)
		for _, need := range g.needs[v] {
			if index[need] == 0 {
				visit(need)
				low[v] = min(low[v], low[need])
			} else if active[need] {
				low[v] = min(low[v], index[need])
			}
		}
		if low[v] != index[v] {
			return
		}
		start := len(stack) - 1
		for stack[start] != v {
			start--
		}
		members := slices.Clone(stack[start:])
		stack = stack[:start]
		slices.Sort(members)
		for _, member := range members {
			active[member] = false
		}
		g.components = append(g.components, members)
	}
	for v := range n {
		if index[v] == 0 {
			visit(v)
		}
	}
}

func projectPlan(keys []string, issues map[string]*planIssue, blocks map[string]*planBlock) Plan {
	projected := Plan{Nodes: []displaymodel.IssueTreeNode{}, Pointers: make(map[string][]displaymodel.IssueTreeTuple)}
	index := make(map[string]int, len(keys))
	emitIssue := func(key string) {
		i := issues[key]
		n := displaymodel.IssueTreeNode{Kind: "issue", ID: key, Issue: key, Supertag: "issue", Role: "context", State: "live", Visibility: "project", Text: i.title, Author: []model.Actor{}, Attributes: map[string]string{"status": i.status}}
		if i.parent != "" {
			n.Parent = &displaymodel.IssueTreeParent{ID: i.parent, Kind: "issue", Supertag: "issue", FirstLine: issues[i.parent].title}
		}
		index[key] = len(projected.Nodes)
		projected.Nodes = append(projected.Nodes, n)
		if len(i.planNeeds) > 0 {
			projected.Pointers[key] = i.planNeeds
		}
	}
	emitBlock := func(id string) {
		b := blocks[id]
		projected.Nodes = append(projected.Nodes, b.node)
		if len(b.pointers) > 0 {
			projected.Pointers[id] = b.pointers
		}
	}
	emitUnscheduled := func(key string) {
		for _, id := range issues[key].tasks {
			b := blocks[id]
			if b.node.PlanPosition == nil {
				emitBlock(id)
			}
		}
	}
	g := newPlanSchedule(keys, issues, blocks)
	position := 0
	for _, component := range g.components {
		var cycle []string
		if len(component) > 1 || slices.Contains(g.needs[component[0]], component[0]) {
			for _, member := range component {
				if id := g.vertices[member].block; id != "" {
					cycle = append(cycle, id)
				}
			}
		}
		for _, member := range component {
			v := g.vertices[member]
			position++
			at := position
			switch {
			case v.block != "":
				b := blocks[v.block]
				b.node.PlanPosition, b.node.PlanCycle = &at, cycle
				emitBlock(v.block)
			case v.done:
				projected.Nodes[index[v.issue]].PlanDone = &at
				emitUnscheduled(v.issue)
			default:
				emitIssue(v.issue)
				projected.Nodes[index[v.issue]].PlanStart = &at
			}
		}
	}
	for _, key := range keys {
		if issues[key].closed {
			emitIssue(key)
			emitUnscheduled(key)
		}
	}
	return projected
}

var planIndexOwed = `with behind as materialized (
	select distinct a.id,a.issue_key,a.slug,true as named
	from document_blocks task
	join block_refs r on r.artifact_id=task.artifact_id and r.block_id=task.block_id and r.kind='serves' and r.to_kind='block'
	join artifacts a on a.ref_key=split_part(r.to_id,'#',1) and a.kind='doc'
	join issues i on i.key=a.issue_key
	where task.node_id=any($1) and ` + visibleDocumentWith("a", "$2", "$3") + ` and ` + refs.VisibleKind("issue", "i.key", "$2") + `
	and ` + access.ProjectClause("i.project_key", "$3") + ` and ` + refs.BlockIndexBehind("a.id") + `
)
select ` + refs.IndexOwed("behind")

// PlanIndexOwed names the documents that a task of nodes serves a block of and whose newest version
// the block index does not hold yet: a requirement that is new there is missing from the task's links.
func (s *StoreSource) PlanIndexOwed(ctx context.Context, nodes []displaymodel.IssueTreeNode) (*displaymodel.IndexOwed, error) {
	var tasks []string
	for _, node := range nodes {
		if node.Kind == "block" {
			tasks = append(tasks, node.ID)
		}
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	return s.indexOwed(ctx, planIndexOwed, tasks, s.actor, s.viewer)
}

func (s *StoreSource) PlanWords(ctx context.Context, nodes []displaymodel.IssueTreeNode) error {
	var ids []string
	byID := make(map[string]int)
	for i, n := range nodes {
		if n.Kind == "block" {
			ids = append(ids, n.ID)
			byID[n.ID] = i
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.q.Query(ctx, `select d.node_id,coalesce(t.text,d.excerpt)
		from document_blocks d left join lateral (
			select text from document_block_history where artifact_id=d.artifact_id and block_id=d.block_id order by version desc limit 1
		) t on true where d.node_id=any($1)`, ids)
	if err != nil {
		return fmt.Errorf("read the selected Plan rows' words: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return err
		}
		nodes[byID[id]].Text = text
	}
	return rows.Err()
}
