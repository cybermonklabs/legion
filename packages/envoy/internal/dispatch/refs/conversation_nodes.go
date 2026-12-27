package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareNodeKind(graphstore.KindRequirement, resolvedKind(loadConversationNodes))
var _ = declareNodeKind(graphstore.KindCheck, resolvedKind(loadConversationNodes))

func conversationIssueSQL(kind, id string) string {
	return `(select owner.to_id from (` + CurrentFarEndSQL(kind, id, graphstore.TupleOfIssue) + `) owner where owner.to_kind='issue')`
}

func loadConversationNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	var viewer model.Viewer
	if who.Viewer != nil {
		viewer = *who.Viewer
	}
	viewerSQL, argument := "$5::jsonb", access.VisibilityArgument(viewer)
	if who.Credential != nil {
		var err error
		argument, err = access.CredentialArgument(who)
		if err != nil {
			return err
		}
		viewerSQL = access.ResolveArgumentSQL("$5")
	}
	filter := ""
	if kind == BlockNodeKind {
		filter = " and held.supertag='criterion'"
	}
	rows, err := q.Query(ctx, `with viewer as materialized (select `+viewerSQL+` as arg)
	select held.id, held.made_by, held.made_at, held.state, held.visibility,
		coalesce(held.project_key,''), `+conversationIssueSQL(`held.kind`, `held.id`)+`,
		coalesce(heads.last_transaction_id::text,''), `+conversationTextSQL(`held`, `$4`)+`,
		parent.to_kind,parent.to_id,(parent_row.project_key is null or
			`+access.ProjectClause("parent_row.project_key", "viewer.arg")+`), coalesce((select jsonb_agg(
			jsonb_build_object('kind',related.to_kind,'id',related.to_id,'removed',served.state='gone')
			order by related.to_kind,related.to_id) from (
			`+graphstore.CurrentTupleRead(`t.to_kind,t.to_id`, `t.to_kind,t.to_id,t.asserted`,
		`t.from_kind=held.kind and t.from_id=held.id and t.kind='serves'`)+`
		) related join graph_nodes served on served.kind=related.to_kind and served.id=related.to_id
		where related.asserted
			and `+access.ProjectClause("served.project_key", "viewer.arg")+`
			and `+VisibleRow(`served`, `$4`)+`),'[]'::jsonb)
	from graph_nodes held cross join viewer left join graph_node_heads heads on heads.kind=held.kind and heads.id=held.id
	left join lateral (`+CurrentFarEndSQL(`held.kind`, `held.id`, graphstore.TuplePartOf)+`) parent on true
	left join graph_nodes parent_row on parent_row.kind=parent.to_kind and parent_row.id=parent.to_id
	where `+heldNodesWhere(kind)+filter+` and `+access.ProjectClause("held.project_key", "viewer.arg")+
		` and `+VisibleRow("held", "$4"), kind, ids, graphstore.StateGone, VisibilityArg(who), argument)
	if err != nil {
		return err
	}
	var loaded []resolvedNode
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		var body string
		var pKind, pID *string
		var parentVisible bool
		var serves []struct {
			Kind, ID string
			Removed  bool
		}
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &node.Project,
			&node.IssueKey, &node.Revision, &body, &pKind, &pID, &parentVisible, &serves); err != nil {
			rows.Close()
			return err
		}
		node.Ref = conversationReference(kind, node.ID)
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			rows.Close()
			return err
		}
		if kind == BlockNodeKind && pKind != nil && (*pKind != "ask" && *pKind != "comment" && *pKind != "message") {
			continue
		}
		if parentVisible && pKind != nil && pID != nil {
			node.Parent = &model.NodeParent{Kind: *pKind, ID: *pID, Ref: conversationReference(*pKind, *pID)}
		}
		for _, target := range serves {
			ref := conversationReference(target.Kind, target.ID)
			node.Serves = append(node.Serves, ref)
			if target.Removed {
				node.RemovedServes = append(node.RemovedServes, ref)
			}
		}
		loaded = append(loaded, resolvedNode{GraphNode: node, text: body, wholeText: true})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	targets := make([]Target, 0, len(loaded))
	for _, node := range loaded {
		targets = append(targets, Target{Kind: node.Kind, ID: node.ID})
	}
	attributes, err := conversationReadFields(ctx, q, targets)
	if err != nil {
		return err
	}
	for _, node := range loaded {
		node.Fields = attributes[Target{Kind: node.Kind, ID: node.ID}]
		if kind == BlockNodeKind {
			if node.Fields == nil {
				node.Fields = map[string]string{}
			}
			node.Fields["type"] = graphstore.CriterionSupertag
			_, node.BlockID, _ = strings.Cut(node.ID, "#")
		}
		if node.Parent != nil {
			present, err := graphstore.ConversationSourcePresent(ctx, q, node.Parent.Kind, node.Parent.ID)
			if err != nil {
				return err
			}
			if !present {
				node.Parent.Removed = true
			} else if parent, visible, err := Node(ctx, q, who, node.Parent.Kind, node.Parent.ID, true); err != nil {
				return err
			} else if visible {
				node.Parent.Ref, node.Parent.NamedDocument = parent.Ref, parent.NamedDocument
				node.Parent.IssueKey = parent.IssueKey
			} else {
				node.Parent = nil
			}
		}
		if node.Parent == nil || node.Parent.Removed {
			for name := range node.Fields {
				if strings.HasPrefix(name, "source_") {
					delete(node.Fields, name)
				}
			}
		}
		nodes[[2]string{node.Kind, node.ID}] = node
	}
	return nil
}

func conversationReference(kind, id string) string {
	if kind == BlockNodeKind {
		owner, block, hasBlock := strings.Cut(id, "#")
		issue, slug, hasDocument := strings.Cut(owner, "/")
		if hasBlock && hasDocument {
			return BlockRef(ArtifactRef(&issue, "", nil, slug, "", false), block)
		}
	}
	return StoreRef(kind, id)
}

type ConversationPage struct {
	Nodes     []model.GraphNode `json:"nodes" required:"true" nullable:"false"`
	Next      string            `json:"next,omitempty"`
	MaySettle bool              `json:"may_settle,omitempty"`
	MayWrite  bool              `json:"may_write,omitempty"`
}

const conversationPageSize = 200
const conversationPageBytes = 2_000_000

type ConversationRead struct {
	After, Kind string
	Ancestors   bool
}

func ReadConversationPage(ctx context.Context, q store.Queryer, who model.Actor, issue string, read ConversationRead) (ConversationPage, error) {
	var projects []string
	all := false
	if who.Viewer != nil {
		projects, all = who.Viewer.Sees, who.Viewer.All
	}
	rows, err := q.Query(ctx, `with recursive lineage(key,parent_key,project_key) as (
		select key,parent_key,project_key from issues where key=$1
		union
		select ancestor.key,ancestor.parent_key,ancestor.project_key from issues ancestor
		join lineage child on ancestor.key=child.parent_key where $6::boolean
	), readable as (
		select lineage.key from lineage join projects p on p.key=lineage.project_key
		where lineage.key=$1 or ((p.visibility='public' or lineage.project_key=(select project_key from lineage where key=$1))
			and ($7::boolean or lineage.project_key=any($8::text[])))
	)
	select owned.from_kind, owned.from_id
		from (`+graphstore.CurrentTupleRead(`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
		`t.to_kind='issue' and t.to_id in (select key from readable) and t.kind='of_issue' and t.from_kind in ('requirement','check','block')
		and t.from_id collate "C">$2 and ($5='' or t.from_kind=$5)`)+`) owned
		join graph_nodes live on live.kind=owned.from_kind and live.id=owned.from_id
		where owned.asserted and live.state<>'gone' and (owned.from_kind<>'block' or live.supertag='criterion')
			and `+VisibleRow("live", "$3")+`
		order by owned.from_id collate "C" limit $4`, issue, read.After, VisibilityArg(who), conversationPageSize+1, read.Kind, read.Ancestors, all, projects)
	if err != nil {
		return ConversationPage{}, err
	}
	var targets []Target
	for rows.Next() {
		var node Target
		if err := rows.Scan(&node.Kind, &node.ID); err != nil {
			rows.Close()
			return ConversationPage{}, err
		}
		targets = append(targets, node)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ConversationPage{}, err
	}
	resolved, err := resolveTargets(ctx, q, who, true, targets)
	if err != nil {
		return ConversationPage{}, err
	}
	page := ConversationPage{Nodes: []model.GraphNode{}}
	remaining, last := conversationPageBytes-256, ""
	for _, target := range targets {
		held, ok := resolved[[2]string{target.Kind, target.ID}]
		if !ok {
			last = target.ID
			continue
		}
		held.Text = held.text
		item := held.GraphNode
		encoded, err := json.Marshal(item)
		if err != nil {
			return ConversationPage{}, err
		}
		if len(encoded) >= conversationPageBytes-256 {
			return ConversationPage{}, fmt.Errorf("conversation node %s exceeds its read budget", item.ID)
		}
		if len(page.Nodes) == conversationPageSize || len(encoded)+1 > remaining {
			page.Next = last
			break
		}
		page.Nodes = append(page.Nodes, item)
		remaining -= len(encoded) + 1
		last = target.ID
	}
	return page, nil
}

func conversationReadFields(ctx context.Context, q store.Queryer, targets []Target) (map[Target]map[string]string, error) {
	var kinds, ids []string
	for _, node := range targets {
		kinds, ids = append(kinds, node.Kind), append(ids, node.ID)
	}
	fields := make(map[Target]map[string]string)
	if len(ids) == 0 {
		return fields, nil
	}
	rows, err := q.Query(ctx, `select node.kind,node.id,value.kind,value.to_id
		from unnest($1::text[],$2::text[]) as node(kind,id) cross join lateral (
			`+graphstore.CurrentTupleRead(`t.kind`, `t.kind,t.to_id,t.asserted`,
		`t.from_kind=node.kind and t.from_id=node.id and t.to_kind='value'
		and t.kind not in ('project','state','visibility','parties','text')`)+`
		) value where value.asserted`, kinds, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var node Target
		var name, value string
		if err := rows.Scan(&node.Kind, &node.ID, &name, &value); err != nil {
			return nil, err
		}
		if fields[node] == nil {
			fields[node] = make(map[string]string)
		}
		fields[node][name] = value
	}
	return fields, rows.Err()
}
