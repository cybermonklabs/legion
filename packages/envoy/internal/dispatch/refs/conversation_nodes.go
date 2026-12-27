package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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

// A credential is resolved inside the same snapshot as the protected rows.
// Internal readers and already-bound requests supply a viewer instead.
func graphReadScope(who model.Actor, param string) (string, []byte, error) {
	if who.Credential != nil {
		argument, err := access.CredentialArgument(who)
		return access.ResolveArgumentSQL(param), argument, err
	}
	var viewer model.Viewer
	if who.Viewer != nil {
		viewer = *who.Viewer
	}
	return param + "::jsonb", access.VisibilityArgument(viewer), nil
}

// The common writer locks the criterion before accepting a requirement under it.
// Its exchange at that placement, not the criterion's current parent, licensed the write.
func criterionExchangeSQL() string {
	return `case when held.kind='requirement' and parent.to_kind='block'
		and parent_row.supertag='criterion' and parent_row.project_key=held.project_key
		and ` + VisibleRow("parent_row", "$4") + ` then (
			select 'dispatch://'||exchange.to_kind||'/'||exchange.to_id
			from (` + graphstore.CurrentTupleRead(`t.to_kind,t.to_id`, `t.to_kind,t.to_id,t.asserted`,
		`t.from_kind='block' and t.from_id=parent.to_id and t.kind='part_of'
			and t.to_kind in ('ask','comment','message') and t.seq < parent.seq`) + `) exchange
			join graph_nodes origin on origin.kind=exchange.to_kind and origin.id=exchange.to_id
			where exchange.asserted and origin.project_key=held.project_key
				and ` + VisibleRow("origin", "$4") + `
		) end`
}

func loadConversationNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	viewerSQL, argument, err := graphReadScope(who, "$5")
	if err != nil {
		return err
	}
	filter := ""
	if kind == BlockNodeKind {
		filter = " and held.supertag='criterion'"
	}
	rows, err := q.Query(ctx, `with viewer as materialized (select `+viewerSQL+` as arg)
	select held.id, held.made_by, held.made_at, held.state, held.visibility,
		coalesce(held.project_key,''), `+conversationIssueSQL(`held.kind`, `held.id`)+`,
		coalesce(heads.last_transaction_id::text,''), `+conversationTextSQL(`held`, `$4`)+`,
		case revision.writer_kind
			when 'person' then jsonb_build_object('kind','user','id',revision.person_id,
				'act',case when revision.session_id is not null or revision.acting_credential_id is not null
					then jsonb_build_object('session',revision.session_id,'session_proven',revision.session_proven,
						'token_id',revision.acting_credential_id) end)
			when 'session' then jsonb_build_object('kind','session','id',revision.session_id,
				'proven',revision.session_proven,'owner',revision.person_id)
			when 'service' then jsonb_build_object('kind','service','id',revision.service)
		end, heads.last_changed_at,
		`+criterionExchangeSQL()+`,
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
	left join graph_transactions revision on revision.id=heads.last_transaction_id
	left join lateral (`+currentPlacementSQL(`held.kind`, `held.id`, graphstore.TuplePartOf)+`) parent on true
	left join graph_nodes parent_row on parent_row.kind=parent.to_kind and parent_row.id=parent.to_id
	where `+heldNodesWhere(kind)+filter+` and `+access.ProjectClause("held.project_key", "viewer.arg")+
		` and `+VisibleRow("held", "$4"), kind, ids, graphstore.StateGone, VisibilityArg(who), argument)
	if err != nil {
		return err
	}
	var loaded []resolvedNode
	var exchanges map[string]string
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy, changedBy []byte
		var madeAt time.Time
		var changedAt *time.Time
		var body string
		var pKind, pID, exchange *string
		var parentVisible bool
		var serves []struct {
			Kind, ID string
			Removed  bool
		}
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &node.Project,
			&node.IssueKey, &node.Revision, &body, &changedBy, &changedAt, &exchange, &pKind, &pID, &parentVisible, &serves); err != nil {
			rows.Close()
			return err
		}
		node.Ref = conversationReference(kind, node.ID)
		if err := setMadeAndChanged(&node, madeBy, madeAt, changedBy, changedAt, storedActor); err != nil {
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
		if exchange != nil {
			if exchanges == nil {
				exchanges = make(map[string]string)
			}
			exchanges[node.ID] = *exchange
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
	for index := range loaded {
		node := &loaded[index]
		node.Fields = attributes[Target{Kind: node.Kind, ID: node.ID}]
		if kind == BlockNodeKind {
			if node.Fields == nil {
				node.Fields = map[string]string{}
			}
			node.Fields["type"] = graphstore.CriterionSupertag
			_, node.BlockID, _ = strings.Cut(node.ID, "#")
		}
	}
	if err := resolveConversationParents(ctx, q, who, loaded, func(node *resolvedNode) *model.GraphNode { return &node.GraphNode }); err != nil {
		return err
	}
	for _, node := range loaded {
		if exchange, ok := exchanges[node.ID]; ok && node.Parent != nil {
			if node.Fields == nil {
				node.Fields = make(map[string]string)
			}
			node.Fields["source_exchange"] = exchange
		}
		nodes[[2]string{node.Kind, node.ID}] = node
	}
	return nil
}

// A conversation source needs its address and removal mark, not the post body,
// editor, document history or anchors. Read all such addresses at one cut.
func conversationPostParents(ctx context.Context, q store.Queryer, who model.Actor, posts []graphstore.NodeKey) (map[graphstore.NodeKey]*model.NodeParent, error) {
	if len(posts) == 0 {
		return nil, nil
	}
	viewerSQL, argument, err := graphReadScope(who, "$4")
	if err != nil {
		return nil, err
	}
	kinds, ids := make([]string, len(posts)), make([]string, len(posts))
	for i, post := range posts {
		kinds[i], ids[i] = post.Kind, post.ID
	}
	// Do not plan the other post tables or their visibility predicates when
	// all the requested parents are the same kind.
	var sources []string
	for _, kind := range [...]string{graphstore.KindComment, graphstore.KindMessage, graphstore.KindAsk} {
		if !slices.Contains(kinds, kind) {
			continue
		}
		table := kind + "s"
		removed := "post.deleted_at is not null"
		if kind == graphstore.KindAsk {
			removed = "post.state='retracted'"
		}
		sources = append(sources, `select p.kind,p.id,owner.key,post.id is null or `+removed+`
			from posts p
			left join `+table+` post on post.id=p.uuid
			left join issues owner on owner.key=post.issue_key
			where p.kind='`+kind+`'
			  and (post.issue_key is null or `+access.ProjectClause("owner.project_key", "(select arg from viewer)")+`)
			  and `+VisibleKind(kind, "p.id", "$3"))
	}
	rows, err := q.Query(ctx, `with viewer as materialized (select `+viewerSQL+` as arg),
		posts as materialized (
			select kind,id,case when pg_input_is_valid(id,'uuid') then id::uuid end as uuid
			from unnest($1::text[], $2::text[]) p(kind,id)
		)
		`+strings.Join(sources, " union all "), kinds, ids, VisibilityArg(who), argument)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := make(map[graphstore.NodeKey]*model.NodeParent, len(posts))
	for rows.Next() {
		parent := &model.NodeParent{}
		if err := rows.Scan(&parent.Kind, &parent.ID, &parent.IssueKey, &parent.Removed); err != nil {
			return nil, err
		}
		if parent.Removed {
			parent.Ref = StoreRef(parent.Kind, parent.ID)
		} else {
			parent.Ref = itemRef(parent.Kind, parent.IssueKey, "", "", parent.ID)
		}
		found[graphstore.NodeKey{Kind: parent.Kind, ID: parent.ID}] = parent
	}
	return found, rows.Err()
}

func resolveConversationParents[T any](ctx context.Context, q store.Queryer, who model.Actor, loaded []T, nodeOf func(*T) *model.GraphNode) error {
	sources := make(map[graphstore.NodeKey]struct{}, len(loaded))
	var sourceKeys, posts []graphstore.NodeKey
	for index := range loaded {
		node := nodeOf(&loaded[index])
		if node.Parent == nil {
			continue
		}
		key := graphstore.NodeKey{Kind: node.Parent.Kind, ID: node.Parent.ID}
		if _, found := sources[key]; !found {
			sources[key] = struct{}{}
			if postSource(key.Kind) {
				posts = append(posts, key)
			} else {
				sourceKeys = append(sourceKeys, key)
			}
		}
	}
	postParents, err := conversationPostParents(ctx, q, who, posts)
	if err != nil {
		return err
	}
	present, err := graphstore.ConversationSourcesPresent(ctx, q, sourceKeys)
	if err != nil {
		return err
	}
	var visibleSources []Target
	for _, key := range sourceKeys {
		if present[key] {
			visibleSources = append(visibleSources, Target{Kind: key.Kind, ID: key.ID})
		}
	}
	parents, err := Nodes(ctx, q, who, visibleSources)
	if err != nil {
		return err
	}
	for index := range loaded {
		node := nodeOf(&loaded[index])
		if node.Parent != nil {
			key := graphstore.NodeKey{Kind: node.Parent.Kind, ID: node.Parent.ID}
			if postSource(key.Kind) {
				node.Parent = postParents[key]
			} else if !present[key] {
				node.Parent.Removed = true
			} else if parent, visible := parents[Target{Kind: key.Kind, ID: key.ID}]; visible {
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

type ConversationProjectionNode struct {
	model.GraphNode
	Requirements []ServedConversationRequirement
	external     bool
}

type ServedConversationRequirement struct {
	ID, Text string
	Removed  bool
	external bool
}

func readConversationProjection(ctx context.Context, q store.Queryer, who model.Actor, issue, kind string) ([]ConversationProjectionNode, error) {
	var viewer model.Viewer
	if who.Viewer != nil {
		viewer = *who.Viewer
	}
	rows, err := q.Query(ctx, `
		with owned as materialized (`+graphstore.CurrentTupleRead(
		`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
		`t.to_kind='issue' and t.to_id=$1 and t.kind='of_issue' and t.from_kind in ('requirement','check') and t.from_kind=$2`)+`),
		subjects as materialized (
			select n.kind,n.id,n.state,n.visibility,n.made_by
			from graph_nodes n
			where n.kind=$2 and n.id=any(array(select from_id from owned where asserted))
			  and n.state<>'gone' and `+access.ProjectClause("n.project_key", "$4")+`
		),
		parents as (`+CurrentConversationParentsSQL("subjects")+`),
		visible as materialized (
			select n.kind,n.id,n.state,parent.to_kind,parent.to_id
			from subjects n left join parents parent on parent.kind=n.kind and parent.id=n.id
			where `+VisibleConversationSourceRow(kind, "n", "parent", "$3")+`
		),
		subject_facts as materialized (
			select distinct on (t.from_id,t.kind,t.to_kind,
				case when t.to_kind='value' then '' else t.to_id end)
				t.from_id,t.kind,t.to_kind,t.to_id,t.asserted
			from graph_tuples t
			where t.from_kind=$2 and t.from_id=any(array(select id from visible)) and (
				(t.kind='text' and t.to_kind='value')
				or ($2='check' and (
					(t.kind='serves' and t.to_kind='requirement')
					or (t.to_kind='value' and t.kind in ('when','negative_control','ci_check','ci_repo','surface','run','subject','program','branches'))
				)))
			order by t.from_id,t.kind,t.to_kind,
				case when t.to_kind='value' then '' else t.to_id end, t.seq desc
		),
		serves as materialized (
			select f.from_id,f.to_id from subject_facts f
			where f.kind='serves' and f.to_kind='requirement' and f.asserted
		),
		targets as materialized (
			select n.kind,n.id,n.state,n.visibility,n.made_by
			from graph_nodes n
			where n.kind='requirement' and n.id=any(array(select to_id from serves))
			  and `+access.ProjectClause("n.project_key", "$4")+`
		),
		target_parents as (`+CurrentConversationParentsSQL("targets")+`),
		visible_targets as materialized (
			select n.id,n.state,case when n.state='gone' then '' else `+FindingTextSQL("n")+` end as text,
				coalesce(source.to_kind in ('ask','comment','message') and `+conversationIssueSQL(`n.kind`, `n.id`)+`=$1,false) as local_post
			from targets n
			left join target_parents source on source.kind=n.kind and source.id=n.id
			where `+VisibleConversationSourceRow(graphstore.KindRequirement, "n", "source", "$3")+`
		)
		select arm,id,key,data,parent_kind,parent_id,parent_visible
		from (
			select 0 as arm,n.id,n.state as key,coalesce(h.last_transaction_id::text,'') as data,
				coalesce(n.to_kind,'') as parent_kind,coalesce(n.to_id,'') as parent_id,
				(p.project_key is null or `+access.ProjectClause("p.project_key", "$4")+`) as parent_visible
			from visible n
			left join graph_node_heads h on h.kind=n.kind and h.id=n.id
			left join graph_nodes p on p.kind=n.to_kind and p.id=n.to_id
			union all
			select 1,from_id,kind,to_id,'','',false
			from subject_facts where to_kind='value' and asserted
			union all
			select 2,from_id,to_id,'','','',false from serves
			union all
			select 3,id,state,text,'','',local_post from visible_targets
		) projection
		order by arm,id collate "C",key`, issue, kind, VisibilityArg(who), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanConversationProjection(rows, issue, kind)
}

func scanConversationProjection(rows pgx.Rows, issue, kind string) ([]ConversationProjectionNode, error) {
	const (
		nodeRow = iota
		valueRow
		linkRow
		targetRow
	)
	var nodes []ConversationProjectionNode
	offsets := map[string]int{}
	served := map[string][]string{}
	targets := map[string]ServedConversationRequirement{}
	for rows.Next() {
		var arm int
		var id, key, data, parentKind, parentID string
		var parentVisible bool
		if err := rows.Scan(&arm, &id, &key, &data, &parentKind, &parentID, &parentVisible); err != nil {
			return nil, err
		}
		switch arm {
		case nodeRow:
			node := ConversationProjectionNode{GraphNode: model.GraphNode{
				Kind: kind, ID: id, Ref: StoreRef(kind, id), IssueKey: &issue,
				State: key, Revision: data, Fields: map[string]string{},
			}}
			if parentVisible && parentKind != "" && parentID != "" {
				node.Parent = &model.NodeParent{Kind: parentKind, ID: parentID, Ref: conversationReference(parentKind, parentID)}
			}
			offsets[id] = len(nodes)
			nodes = append(nodes, node)
		case valueRow:
			offset, found := offsets[id]
			if !found {
				return nil, fmt.Errorf("conversation field for unlisted %s %s", kind, id)
			}
			if key == graphstore.AttributeText {
				nodes[offset].Text = data
			} else {
				nodes[offset].Fields[key] = data
			}
		case linkRow:
			served[id] = append(served[id], key)
		case targetRow:
			targets[id] = ServedConversationRequirement{ID: id, Text: data, Removed: key == graphstore.StateGone, external: !parentVisible}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for index := range nodes {
		node := &nodes[index]
		for _, id := range served[node.ID] {
			target, visible := targets[id]
			if !visible {
				node.external = true
				continue
			}
			node.external = node.external || target.external
			node.Requirements = append(node.Requirements, target)
			address := StoreRef(graphstore.KindRequirement, target.ID)
			node.Serves = append(node.Serves, address)
			if target.Removed {
				node.RemovedServes = append(node.RemovedServes, address)
			}
		}
	}
	return nodes, nil
}

// CurrentConversationParentsSQL takes a relation with unique (kind, id) rows.
// It picks the same first asserted endpoint as CurrentFarEndSQL for every row.
func CurrentConversationParentsSQL(subjects string) string {
	return `select distinct on (kind,id) kind,id,to_kind,to_id from (
		select distinct on (t.from_kind,t.from_id,t.to_kind,t.to_id)
			t.from_kind as kind,t.from_id as id,t.to_kind,t.to_id,t.asserted
		from ` + subjects + ` s join graph_tuples t on t.from_kind=s.kind and t.from_id=s.id
		where t.kind='part_of' and t.to_kind<>'value'
		order by t.from_kind,t.from_id,t.to_kind,t.to_id,t.seq desc
	) current where asserted order by kind,id,to_kind,to_id`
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

// ConversationNodesByID resolves the page's typed rows under the caller's
// transaction and project grants. A hidden or missing row has no entry.
func ConversationNodesByID(ctx context.Context, q store.Queryer, who model.Actor, targets []Target) (map[Target]model.GraphNode, error) {
	resolved, err := resolveTargets(ctx, q, who, true, targets)
	if err != nil {
		return nil, err
	}
	nodes := make(map[Target]model.GraphNode, len(resolved))
	for key, held := range resolved {
		if !graphstore.IsConversationNode(held.Kind) && (held.Kind != BlockNodeKind || held.Fields["type"] != graphstore.CriterionSupertag) {
			continue
		}
		held.Text = held.text
		nodes[Target{Kind: key[0], ID: key[1]}] = held.GraphNode
	}
	return nodes, nil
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
	resolved, err := ConversationNodesByID(ctx, q, who, targets)
	if err != nil {
		return ConversationPage{}, err
	}
	page := ConversationPage{Nodes: []model.GraphNode{}}
	remaining, last := conversationPageBytes-256, ""
	for _, target := range targets {
		item, ok := resolved[target]
		if !ok {
			last = target.ID
			continue
		}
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
