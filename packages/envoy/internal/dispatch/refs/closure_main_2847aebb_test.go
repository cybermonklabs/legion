package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func main2847aebbClosure(t testing.TB, ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (References, error) {
	t.Helper()
	return frozenClosure(ctx, q, who, issueKey, origins, refstest.Main2847aebbClosure(t))
}

func frozenClosure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins, frozen refstest.Main2847aebbClosureStatements) (References, error) {
	tagged := taggedQueryer{q}
	args := closureArgs(issueKey, who)
	out, err := readLinkRows(ctx, tagged, frozen.Out, args)
	if err != nil {
		return References{}, fmt.Errorf("read the links out of %s's own content: %w", issueKey, err)
	}
	in, err := readLinkRows(ctx, tagged, frozen.In, args)
	if err != nil {
		return References{}, fmt.Errorf("read the links into %s and its own content: %w", issueKey, err)
	}
	lookups := make([]edgeRow, 0, len(out)+len(in))
	for _, rows := range [...][]linkRow{out, in} {
		for _, row := range rows {
			lookups = append(lookups, edgeRow{otherKind: row.kind, otherID: row.id})
			if row.movedTo != nil {
				lookups = append(lookups, edgeRow{otherKind: graphstore.KindLens, otherID: *row.movedTo})
			}
		}
	}
	nodes, err := resolveNodesWith(ctx, tagged, who, true, noScopes, lookups, main2847aebbRegistry(frozen))
	if err != nil {
		return References{}, err
	}
	if err := incorporatedClosureDocuments(ctx, tagged, who, nodes); err != nil {
		return References{}, err
	}
	members := []Member{}
	for _, row := range out {
		node, found := nodes[[2]string{row.kind, row.id}]
		if !found {
			continue
		}
		if row.movedTo != nil {
			if lens, seen := nodes[[2]string{graphstore.KindLens, *row.movedTo}]; seen {
				members = append(members, Member{Kind: graphstore.KindLens, Address: lens.Ref, RefKey: row.id, Depth: 1, Via: row.via})
				continue
			}
		}
		if node.Kind == graphstore.KindArtifact {
			members = append(members, Member{Kind: graphstore.KindArtifact, Address: node.Ref, RefKey: node.refKey, Depth: 1, Via: row.via})
		}
	}
	slices.SortFunc(members, func(left, right Member) int { return strings.Compare(left.RefKey, right.RefKey) })
	return References{
		Members:    members,
		Links:      related(out, nodes, origins),
		LinkedFrom: related(in, nodes, origins),
	}, nil
}

func incorporatedClosureDocuments(ctx context.Context, q store.Queryer, who model.Actor, nodes map[[2]string]resolvedNode) error {
	comments, err := incorporatedCommentScopes(ctx, q, who, nodes)
	if err != nil {
		return err
	}
	scopes := map[Target]model.NamedDocument{}
	named := func(kind, id string) (model.NamedDocument, error) {
		key := Target{kind, id}
		if held, found := scopes[key]; found {
			return held, nil
		}
		var document string
		var err error
		switch kind {
		case "artifact":
			document = id
		case "comment":
			document = comments[id]
		case "ask", "message":
			var scope ScopeMeta
			scope, err = ScopeOf(ctx, q, who, kind, id)
			document = scope.Document
		}
		if err != nil {
			return model.NamedDocument{}, fmt.Errorf("name the document of %s %s: %w", kind, id, err)
		}
		scope := model.NamedDocument{QuestionDocument: model.TextScope{Named: true, Document: document}}
		scopes[key] = scope
		return scope, nil
	}
	for key, node := range nodes {
		switch key[0] {
		case "issue", "artifact", "ask", "comment", "message", "block", "ask_block", "comment_block", "message_block":
		default:
			continue
		}
		node.NamedDocument = model.NamedDocument{}
		switch node.Kind {
		case "artifact", "ask", "comment", "message":
			var err error
			node.NamedDocument, err = named(node.Kind, node.ID)
			if err != nil {
				return err
			}
		}
		if node.Parent != nil {
			parent := *node.Parent
			kind, id := parent.Kind, parent.ID
			if kind == "block" {
				holder, item, _, ok := ParseItemBlockNode(id)
				kind, id = "", ""
				if ok {
					kind, id = string(holder), item
				}
				if node.Kind == "message" {
					var replyTo *string
					if err := q.QueryRow(ctx, `select in_reply_to::text from messages where id = $1::uuid`, node.ID).Scan(&replyTo); err != nil {
						return fmt.Errorf("read the parent of message %s: %w", node.ID, err)
					}
					kind, id = "", ""
					if replyTo != nil {
						kind, id = "message", *replyTo
					}
				}
			}
			var err error
			parent.NamedDocument, err = named(kind, id)
			if err != nil {
				return err
			}
			node.Parent = &parent
		}
		nodes[key] = node
	}
	return nil
}

type closureCommentScope struct {
	own, parent, spec                *string
	visible, ownVisible, specVisible bool
}

func incorporatedCommentScopes(ctx context.Context, q store.Queryer, who model.Actor, nodes map[[2]string]resolvedNode) (map[string]string, error) {
	ids := map[string]bool{}
	add := func(id string) {
		if canonical, ok := canonicalUUID(id); ok {
			ids[canonical] = true
		}
	}
	for _, node := range nodes {
		if node.Kind == "comment" {
			add(node.ID)
		}
		if node.Parent != nil {
			if node.Parent.Kind == "comment" {
				add(node.Parent.ID)
			}
			if node.Parent.Kind == "block" {
				kind, id, _, ok := ParseItemBlockNode(node.Parent.ID)
				if ok && kind == ItemComment {
					add(id)
				}
			}
		}
	}
	held := map[string]closureCommentScope{}
	pending := make([]string, 0, len(ids))
	for id := range ids {
		pending = append(pending, id)
	}
	for len(pending) > 0 {
		rows, err := q.Query(ctx, `
			select c.id::text, `+commentOwnScope+`::text, c.reply_to::text, cs.id::text,
			       `+VisibleKind("comment", "c.id::text", "$2")+`,
			       `+VisibleKind("artifact", "own.ref_key", "$2")+`,
			       `+VisibleKind("artifact", "cs.ref_key", "$2")+`
			from comments c `+commentOwnScopeJoin+` `+commentSpecJoin+`
			left join artifacts own on own.id = `+commentOwnScope+`
			where c.id = any($1::uuid[])`, pending, VisibilityArg(who))
		if err != nil {
			return nil, fmt.Errorf("read the frozen oracle's comment scope rows: %w", err)
		}
		pending = nil
		for rows.Next() {
			var id string
			var row closureCommentScope
			if err := rows.Scan(&id, &row.own, &row.parent, &row.spec, &row.visible, &row.ownVisible, &row.specVisible); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan the frozen oracle's comment scope rows: %w", err)
			}
			held[id] = row
			if row.visible && row.own == nil && row.parent != nil && !ids[*row.parent] {
				ids[*row.parent] = true
				pending = append(pending, *row.parent)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	resolved := map[string]string{}
	for start := range ids {
		id := start
		path := map[string]bool{}
		var document string
	walk:
		for {
			if cached, found := resolved[id]; found {
				document = cached
				break
			}
			if path[id] {
				break
			}
			path[id] = true
			row, found := held[id]
			if !found || !row.visible {
				break
			}
			switch {
			case row.own != nil:
				if row.ownVisible {
					document = *row.own
				}
				break walk
			case row.parent != nil:
				id = *row.parent
			default:
				if row.spec != nil && row.specVisible {
					document = *row.spec
				}
				break walk
			}
		}
		for id := range path {
			resolved[id] = document
		}
	}
	return resolved, nil
}

type main2847aebbLoader func(ctx context.Context, q store.Queryer, who model.Actor, kind string, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error

func (load main2847aebbLoader) nodeLoader() nodeLoader {
	if load == nil {
		return nil
	}
	return func(ctx context.Context, q store.Queryer, who model.Actor, kind string, byRefKey bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
		return load(ctx, q, who, kind, byRefKey, ids, nodes)
	}
}

var main2847aebbStandingKinds = []string{"constraint", "lens", "lens_block", "risk"}

func main2847aebbRegistry(frozen refstest.Main2847aebbClosureStatements) map[string]nodeKind {
	var registry map[string]nodeKind
	reasoning := func(statement, storedKind string) main2847aebbLoader {
		return func(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbReasoning(ctx, q, statement, storedKind, registry, who, kind, ids, nodes)
		}
	}
	itemBlocks := func(statement string, item ItemKind) main2847aebbLoader {
		return func(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbItemBlocks(ctx, q, statement, who, item, kind, ids, nodes)
		}
	}
	stored := func(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbStoreNodes(ctx, q, frozen.Store, who, kind, ids, nodes)
	}
	held := map[string]main2847aebbLoader{
		"issue": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, keys []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbIssues(ctx, q, frozen.Issue, who, keys, nodes)
		},
		"artifact": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbArtifacts(ctx, q, frozen, who, byRefKey, ids, nodes)
		},
		"ask": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbAsks(ctx, q, frozen.Ask, who, ids, nodes)
		},
		"comment": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbComments(ctx, q, frozen.Comment, who, ids, nodes)
		},
		"message": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbMessages(ctx, q, frozen.Message, who, ids, nodes)
		},
		"component": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbComponents(ctx, q, frozen.Component, who, ids, nodes)
		},
		BlockNodeKind: func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbBlocks(ctx, q, frozen, who, ids, nodes)
		},
		"ask_block":     itemBlocks(frozen.AskBlock, ItemAsk),
		"comment_block": itemBlocks(frozen.CommentBlock, ItemComment),
		"message_block": func(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbMessageBlocks(ctx, q, frozen.MessageBlock, who, kind, ids, nodes)
		},
		"result": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbResults(ctx, q, frozen.Result, who, ids, nodes)
		},
		"person":  stored,
		"session": stored,
		"role":    stored,
		"page":    stored,
		"lens_kind": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbLensKinds(ctx, q, frozen.LensKind, who, ids, nodes)
		},
		"constraint": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbConstraints(ctx, q, frozen.Constraint, who, ids, nodes)
		},
		"lens":       reasoning(frozen.Lens, "lens"),
		"lens_block": reasoning(frozen.LensBlock, BlockNodeKind),
		"risk":       reasoning(frozen.Risk, "risk"),
		"interaction": func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return main2847aebbInteractions(ctx, q, frozen.Interaction, who, ids, nodes)
		},
	}
	for _, kind := range refstest.Main2847aebbUnresolvedKinds {
		held[kind] = func(_ context.Context, _ store.Queryer, _ model.Actor, kind string, _ bool, ids []string, _ map[[2]string]resolvedNode) error {
			return fmt.Errorf("main 2847aebb has no loader for %s; comparison of %v is excluded", kind, ids)
		}
	}
	loaders := make(map[string]nodeLoader, len(held))
	for kind, load := range held {
		loaders[kind] = load.nodeLoader()
	}
	registry = withLoaders(loaders)
	for kind := range registry {
		if _, kept := held[kind]; !kept {
			delete(registry, kind)
		}
	}
	return registry
}

func main2847aebbResolve(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, rows []edgeRow, registry map[string]nodeKind) (map[[2]string]resolvedNode, error) {
	byKind := make(map[string][]string)
	seen := make(map[[2]string]struct{})
	for _, row := range rows {
		key := [2]string{row.otherKind, row.otherID}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		byKind[row.otherKind] = append(byKind[row.otherKind], row.otherID)
	}
	nodes := make(map[[2]string]resolvedNode, len(seen))
	for kind, ids := range byKind {
		load := registry[kind].load
		if load == nil {
			continue
		}
		if err := load(ctx, q, who, kind, byRefKey, noScopes, ids, nodes); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

func main2847aebbVisibilityArg(who model.Actor) any {
	encoded, proved := graphstore.ActingCredentialBytes(who)
	if !proved {
		return nil
	}
	var credential struct {
		Kind    string          `json:"kind"`
		ID      string          `json:"id"`
		Owner   *string         `json:"owner"`
		Service *string         `json:"service"`
		Author  json.RawMessage `json:"author"`
	}
	if err := json.Unmarshal(encoded, &credential); err != nil {
		panic("decode the acting credential graphstore encodes: " + err.Error())
	}
	encoded, err := json.Marshal(credential)
	if err != nil {
		panic("encode the acting credential as main 2847aebb did: " + err.Error())
	}
	return encoded
}

func main2847aebbIssueParent(key *string) *model.NodeParent {
	if key == nil {
		return nil
	}
	return &model.NodeParent{Kind: "issue", ID: *key, Ref: "dispatch://" + *key}
}

func main2847aebbDocumentParent(document documentParent) *model.NodeParent {
	if document.id == nil {
		return nil
	}
	return &model.NodeParent{Kind: "artifact", ID: *document.id,
		Ref: ArtifactRef(document.issueKey, document.project, document.session, *document.slug, *document.kind, *document.primary)}
}

func main2847aebbPinnedParent(pinned pinnedParent, nodeID string) (*model.NodeParent, int) {
	if pinned.version == nil {
		return nil, 0
	}
	named := main2847aebbDocumentParent(pinned.document)
	switch {
	case pinned.itemProject != nil && pinned.itemSlug != nil:
		named = itemBlockParent(pinned.itemIssue, *pinned.itemProject, *pinned.itemSlug, nodeID, model.NamedDocument{})
	case named == nil:
		return nil, 0
	case pinned.block != nil:
		named = &model.NodeParent{Kind: BlockNodeKind, ID: nodeID, Ref: BlockRef(named.Ref, *pinned.block)}
	}
	if named.Ref != "" {
		named.Ref += "@v" + strconv.Itoa(*pinned.version)
	}
	return named, *pinned.version
}

func main2847aebbComponents(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load component nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var project, id, title string
		var madeAt, changedAt *time.Time
		var parent *string
		var stored StoredNode
		if err := rows.Scan(&project, &id, &title, &madeAt, &changedAt, &parent, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan component node: %w", err)
		}
		address := project + "/" + id
		node := model.GraphNode{
			Kind: "component", ID: address, Project: project, Ref: componentRef(project, id),
			MadeBy: []model.Actor{}, MadeAt: madeAt, ChangedBy: []model.Actor{}, ChangedAt: changedAt,
		}
		setStored(&node, stored)
		if parent != nil {
			node.Parent = &model.NodeParent{Kind: "component", ID: project + "/" + *parent, Ref: componentRef(project, *parent)}
		}
		nodes[[2]string{"component", address}] = resolvedNode{GraphNode: node, text: title}
	}
	return rows.Err()
}

func main2847aebbItemBlocks(ctx context.Context, q store.Queryer, statement string, who model.Actor, item ItemKind, kind string, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, false, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load %s block nodes: %w", string(item), err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID, blockID, excerpt, itemID, project, slug, name, askPart string
		var issueKey *string
		var madeAt, removedAt *time.Time
		var changedAt time.Time
		var changedRevision int
		var author []byte
		var stored StoredNode
		var marks postMarks
		if err := rows.Scan(append([]any{&nodeID, &blockID, &excerpt, &madeAt, &changedRevision, &changedAt, &removedAt,
			&itemID, &issueKey, &project, &slug, &name, &author, &askPart, &stored.State, &stored.Visibility}, marks.targets()...)...); err != nil {
			return fmt.Errorf("scan %s block node: %w", string(item), err)
		}
		authors, err := storedActor(author)
		if err != nil {
			return fmt.Errorf("decode the author of block %s: %w", nodeID, err)
		}
		node := model.GraphNode{
			Kind:           "block",
			ID:             nodeID,
			BlockID:        blockID,
			IssueKey:       issueKey,
			Project:        project,
			Ref:            BlockRef(itemRef(string(item), issueKey, project, slug, itemID), blockID),
			ChangedVersion: changedRevision,
			MadeBy:         authors,
			MadeAt:         madeAt,
			ChangedBy:      authors,
			ChangedAt:      &changedAt,
			Parent:         itemParentNamed(string(item), issueKey, project, slug, itemID, model.NamedDocument{}),
			ParentVersion:  &changedRevision,
			EditedAt:       marks.editedAt,
		}
		if node.DeletedAt, node.DeletedBy, err = marks.deleted(); err != nil {
			return fmt.Errorf("block node %s: %w", nodeID, err)
		}
		setStored(&node, stored)
		nodes[[2]string{kind, nodeID}] = resolvedNode{
			GraphNode: node, text: excerpt, askPart: askPart, documentName: projectDocumentName(issueKey, project, slug, name),
		}
	}
	return rows.Err()
}

func main2847aebbMessageBlocks(ctx context.Context, q store.Queryer, statement string, who model.Actor, kind string, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load message block nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID, blockID, excerpt, messageID, project string
		var issueKey *string
		var author []byte
		var madeAt, changedAt time.Time
		var stored StoredNode
		var marks postMarks
		if err := rows.Scan(append([]any{&nodeID, &blockID, &excerpt, &madeAt, &changedAt, &messageID, &issueKey, &project, &author,
			&stored.State, &stored.Visibility}, marks.targets()...)...); err != nil {
			return fmt.Errorf("scan message block node: %w", err)
		}
		authors, err := storedActor(author)
		if err != nil {
			return fmt.Errorf("decode the author of message block %s: %w", nodeID, err)
		}
		node := model.GraphNode{
			Kind:      "block",
			ID:        nodeID,
			BlockID:   blockID,
			IssueKey:  issueKey,
			Project:   project,
			Ref:       BlockRef(itemRef("message", issueKey, project, "", messageID), blockID),
			MadeBy:    authors,
			MadeAt:    &madeAt,
			ChangedBy: authors,
			ChangedAt: &changedAt,
			Parent:    itemParentNamed("message", issueKey, project, "", messageID, model.NamedDocument{}),
			EditedAt:  marks.editedAt,
		}
		if node.DeletedAt, node.DeletedBy, err = marks.deleted(); err != nil {
			return fmt.Errorf("message block node %s: %w", nodeID, err)
		}
		setStored(&node, stored)
		nodes[[2]string{kind, nodeID}] = resolvedNode{GraphNode: node, text: excerpt}
	}
	return rows.Err()
}

func main2847aebbResults(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	if !allowsResultNodes(ctx) {
		return nil
	}
	rows, err := q.Query(ctx, statement, ids, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load result nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, checkIssueKey, project, verdict, observed, commitSHA string
		var actor []byte
		var createdAt time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &checkIssueKey, &project, &verdict, &observed, &commitSHA, &actor, &createdAt, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan result node: %w", err)
		}
		node := model.GraphNode{
			Kind: "result", ID: id, IssueKey: new(checkIssueKey), Project: project,
			Ref: StoreRef("result", id), Parent: main2847aebbIssueParent(&checkIssueKey),
		}
		if err := setMadeAndChanged(&node, actor, createdAt, nil, nil, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		summary := strings.TrimSpace(observed)
		if summary == "" {
			short := commitSHA
			if len(short) > 12 {
				short = short[:12]
			}
			summary = strings.TrimSpace(verdict + " " + short)
		}
		nodes[[2]string{"result", id}] = resolvedNode{GraphNode: node, text: summary}
	}
	return rows.Err()
}

func main2847aebbStoreNodes(ctx context.Context, q store.Queryer, statement string, who model.Actor, kind string, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, kind, ids, graphstore.StateGone, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load %s nodes: %w", kind, err)
	}
	defer rows.Close()
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility); err != nil {
			return fmt.Errorf("scan %s node: %w", kind, err)
		}
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{kind, node.ID}] = resolvedNode{GraphNode: node}
	}
	return rows.Err()
}

func main2847aebbLensKinds(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, "lens_kind", ids, graphstore.StateGone, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load lens_kind nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		node := model.GraphNode{Kind: "lens_kind"}
		var madeBy []byte
		var madeAt time.Time
		var words string
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &words); err != nil {
			return fmt.Errorf("scan lens_kind node: %w", err)
		}
		node.Ref = StoreRef("lens_kind", node.ID)
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{"lens_kind", node.ID}] = resolvedNode{GraphNode: node, text: words}
	}
	return rows.Err()
}

func main2847aebbConstraints(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, "constraint", ids, graphstore.StateGone, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load constraint nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		node := model.GraphNode{Kind: "constraint"}
		var madeBy []byte
		var madeAt time.Time
		var project *string
		var body string
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &body, &node.IssueKey); err != nil {
			return fmt.Errorf("scan constraint node: %w", err)
		}
		node.Ref = StoreRef("constraint", node.ID)
		if project != nil {
			node.Project = *project
		}
		node.Parent = main2847aebbIssueParent(node.IssueKey)
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{"constraint", node.ID}] = resolvedNode{GraphNode: node, text: body}
	}
	return rows.Err()
}

func main2847aebbInteractions(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, "interaction", ids, graphstore.StateGone, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load interaction nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		node := model.GraphNode{Kind: "interaction"}
		var madeBy []byte
		var madeAt time.Time
		var project *string
		var words string
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &words); err != nil {
			return fmt.Errorf("scan interaction node: %w", err)
		}
		node.Ref = StoreRef("interaction", node.ID)
		if project != nil {
			node.Project = *project
		}
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{"interaction", node.ID}] = resolvedNode{GraphNode: node, text: words, wholeText: true}
	}
	return rows.Err()
}

func main2847aebbReasoning(ctx context.Context, q store.Queryer, statement, storedKind string, registry map[string]nodeKind, who model.Actor, kind string, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, storedKind, ids, graphstore.StateGone, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load %s nodes: %w", kind, err)
	}
	var placed []placedNode
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		var project, parentKind, parentID *string
		var body string
		var pinned pinnedParent
		if err := rows.Scan(append([]any{&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &body,
			&parentKind, &parentID, &node.IssueKey}, pinned.targets()...)...); err != nil {
			rows.Close()
			return fmt.Errorf("scan %s node: %w", kind, err)
		}
		node.Ref = StoreRef(kind, node.ID)
		if project != nil {
			node.Project = *project
		}
		if kind == "lens_block" {
			_, node.BlockID, _ = graphstore.ParseFindingID(node.ID)
		}
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			rows.Close()
			return err
		}
		one := placedNode{node: resolvedNode{GraphNode: node, text: body}}
		if parentKind != nil && parentID != nil {
			one.parentKind, one.parentID = standingAddressKind(*parentKind, *parentID), *parentID
			one.pinned, one.version = main2847aebbPinnedParent(pinned, *parentID)
		}
		placed = append(placed, one)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load %s nodes: %w", kind, err)
	}
	var lookups []edgeRow
	for _, one := range placed {
		if one.parentKind != "" && one.pinned == nil && !slices.Contains(main2847aebbStandingKinds, one.parentKind) {
			lookups = append(lookups, edgeRow{otherKind: one.parentKind, otherID: one.parentID})
		}
	}
	var parents map[[2]string]resolvedNode
	if len(lookups) > 0 {
		if parents, err = main2847aebbResolve(ctx, q, who, true, lookups, registry); err != nil {
			return err
		}
	}
	for _, one := range placed {
		node := one.node
		switch {
		case one.parentKind == "":
		case one.pinned != nil:
			node.Parent, node.ParentVersion = one.pinned, &one.version
		case slices.Contains(main2847aebbStandingKinds, one.parentKind):
			node.Parent = &model.NodeParent{Kind: one.parentKind, ID: one.parentID, Ref: StoreRef(one.parentKind, one.parentID)}
		default:
			if parent, found := parents[[2]string{one.parentKind, one.parentID}]; found {
				node.Parent = &model.NodeParent{Kind: parent.Kind, ID: parent.ID, Ref: parent.Ref}
			}
		}
		nodes[[2]string{node.Kind, node.ID}] = node
	}
	return nil
}

func main2847aebbIssues(ctx context.Context, q store.Queryer, statement string, who model.Actor, keys []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, keys, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load issue nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, project, title, status string
		var createdBy, changedBy []byte
		var createdAt time.Time
		var changedAt *time.Time
		var parentKey *string
		var stored StoredNode
		if err := rows.Scan(&key, &project, &title, &status, &createdBy, &createdAt, &parentKey, &changedBy, &changedAt, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan issue node: %w", err)
		}
		node := model.GraphNode{Kind: "issue", ID: key, IssueKey: new(key), Project: project, Ref: "dispatch://" + key, Parent: issueParent(parentKey)}
		if err := setMadeAndChanged(&node, createdBy, createdAt, changedBy, changedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		nodes[[2]string{"issue", key}] = resolvedNode{GraphNode: node, text: title, status: status}
	}
	return rows.Err()
}

func main2847aebbArtifacts(ctx context.Context, q store.Queryer, frozen refstest.Main2847aebbClosureStatements, who model.Actor, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error {
	statement, addressed := frozen.ArtifactMany, any(ids)
	if !byRefKey {
		statement = frozen.ArtifactManyID
	}
	if len(ids) == 1 {
		statement, addressed = frozen.ArtifactOne, ids[0]
		if !byRefKey {
			statement = frozen.ArtifactOneID
		}
	}
	rows, err := q.Query(ctx, statement, addressed, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load artifact nodes: %w", err)
	}
	defer rows.Close()
	var retiredIssues map[string]string
	for rows.Next() {
		var id, refKey, project, slug, name, kind string
		var issueKey, session *string
		var primary, retired bool
		var createdBy, authors, deletedBy []byte
		var createdAt time.Time
		var versionAt, deletedAt *time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &refKey, &issueKey, &project, &session, &slug, &name, &kind, &primary, &createdBy, &createdAt, &authors, &versionAt, &deletedAt, &deletedBy, &stored.State, &stored.Visibility, &retired); err != nil {
			return fmt.Errorf("scan artifact node: %w", err)
		}
		lookup := id
		if byRefKey {
			lookup = refKey
		}
		if byRefKey && retired && deletedAt == nil && issueKey != nil {
			if retiredIssues == nil {
				retiredIssues = make(map[string]string)
			}
			retiredIssues[lookup] = *issueKey
			continue
		}
		node := model.GraphNode{Kind: "artifact", ID: id, IssueKey: issueKey, Project: project, Ref: ArtifactRef(issueKey, project, session, slug, kind, primary)}
		if err := setMadeAndChanged(&node, createdBy, createdAt, authors, versionAt, storedActors); err != nil {
			return err
		}
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("decode the deleted mark of document %s: %w", id, err)
		}
		setStored(&node, stored)
		switch {
		case issueKey != nil:
			node.Parent = issueParent(issueKey)
		case session != nil:
			node.Parent = &model.NodeParent{Kind: "session", ID: *session}
		}
		nodes[[2]string{"artifact", lookup}] = resolvedNode{GraphNode: node, text: name, refKey: refKey}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(retiredIssues) == 0 {
		return nil
	}
	keys := make([]string, 0, len(retiredIssues))
	for _, key := range retiredIssues {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	issues := make(map[[2]string]resolvedNode, len(keys))
	if err := main2847aebbIssues(ctx, q, frozen.Issue, who, keys, issues); err != nil {
		return err
	}
	for lookup, key := range retiredIssues {
		if issue, found := issues[[2]string{"issue", key}]; found {
			nodes[[2]string{"artifact", lookup}] = issue
		}
	}
	return nil
}

func main2847aebbAsks(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load ask nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, slug, name, question string
		var issueKey *string
		var author, editedBy []byte
		var createdAt time.Time
		var editedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &question, &author, &createdAt, &editedAt, &editedBy}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan ask node: %w", err)
		}
		node := model.GraphNode{Kind: "ask", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("ask", issueKey, project, slug, id)}
		if err := setMadeAndChanged(&node, author, createdAt, editedBy, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		node.Parent = issueParent(issueKey)
		if parent := document.parent(); parent != nil {
			node.Parent, node.ParentVersion = parent, version
		}
		nodes[[2]string{"ask", id}] = resolvedNode{GraphNode: node, text: question, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

func main2847aebbComments(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load comment nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, slug, name, body string
		var issueKey, replyTo, replyBlock, askID *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &replyTo, &replyBlock, &askID}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan comment node: %w", err)
		}
		node := model.GraphNode{Kind: "comment", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("comment", issueKey, project, slug, id), EditedAt: editedAt}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("comment node %s: %w", id, err)
		}
		switch parent := document.parent(); {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, slug, *replyBlock, model.NamedDocument{})
		case replyTo != nil:
			node.Parent = itemParentNamed("comment", issueKey, project, slug, *replyTo, model.NamedDocument{})
		case askID != nil:
			node.Parent = itemParentNamed("ask", issueKey, project, slug, *askID, model.NamedDocument{})
		case parent != nil:
			node.Parent, node.ParentVersion = parent, version
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"comment", id}] = resolvedNode{GraphNode: node, text: body, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

func main2847aebbMessages(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, main2847aebbVisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load message nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, body string
		var issueKey, inReplyTo, replyBlock *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &issueKey, &project, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &inReplyTo, &replyBlock,
			&stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan message node: %w", err)
		}
		node := model.GraphNode{Kind: "message", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("message", issueKey, project, "", id), EditedAt: editedAt}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("message node %s: %w", id, err)
		}
		switch {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, "", *replyBlock, model.NamedDocument{})
		case inReplyTo != nil:
			node.Parent = itemParentNamed("message", issueKey, project, "", *inReplyTo, model.NamedDocument{})
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"message", id}] = resolvedNode{GraphNode: node, text: body}
	}
	return rows.Err()
}

func main2847aebbLoaderStatement(frozen refstest.Main2847aebbClosureStatements, kind string, who model.Actor, ids []string) (string, []any) {
	switch kind {
	case "comment":
		return frozen.Comment, []any{ids, main2847aebbVisibilityArg(who)}
	case "ask":
		return frozen.Ask, []any{ids, main2847aebbVisibilityArg(who)}
	case "message":
		return frozen.Message, []any{ids, main2847aebbVisibilityArg(who)}
	case BlockNodeKind:
		switch {
		case len(ids) == 1:
			return frozen.BlockOne, []any{ids[0], main2847aebbVisibilityArg(who)}
		case len(ids) > blockNodesKeptPlan:
			return frozen.BlockDescribed, []any{pgx.QueryExecModeDescribeExec, ids, main2847aebbVisibilityArg(who), blockDocuments(ids)}
		}
		return frozen.BlockKept, []any{ids, main2847aebbVisibilityArg(who), blockDocuments(ids)}
	}
	panic("main 2847aebb64af's frozen statements hold no loader of kind " + kind)
}

func main2847aebbBlocks(ctx context.Context, q store.Queryer, frozen refstest.Main2847aebbClosureStatements, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	statement, args := main2847aebbLoaderStatement(frozen, BlockNodeKind, who, ids)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("load block nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID, blockID, excerpt, textSum string
		var changedVersion int
		var changedAt time.Time
		var changedBy []byte
		var document documentParent
		var first blockFirst
		var stored StoredNode
		targets := append([]any{&nodeID, &blockID, &excerpt, &textSum, &changedVersion, &changedAt, &changedBy}, document.targets()...)
		if err := rows.Scan(append(append(targets, first.targets()...), &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan block node: %w", err)
		}
		changers, err := storedActors(changedBy)
		if err != nil {
			return fmt.Errorf("decode the last change of block %s: %w", nodeID, err)
		}
		parent := document.parent()
		node := model.GraphNode{
			Kind:           "block",
			ID:             nodeID,
			BlockID:        blockID,
			IssueKey:       document.issueKey,
			Project:        document.project,
			Ref:            BlockRef(parent.Ref, blockID),
			Document:       parent.Ref,
			ChangedVersion: changedVersion,
			ChangedBy:      changers,
			ChangedAt:      &changedAt,
			Parent:         parent,
			ParentVersion:  &changedVersion,
		}
		if node.MadeBy, node.MadeAt, err = first.maker(); err != nil {
			return fmt.Errorf("decode the maker of block %s: %w", nodeID, err)
		}
		setStored(&node, stored)
		nodes[[2]string{"block", nodeID}] = resolvedNode{GraphNode: node, text: excerpt, textSum: textSum}
	}
	return rows.Err()
}

type main2847aebbPlacement struct {
	issue, parentKind, parentID, parentRef string
	version                                int
}

func main2847aebbPlacementOf(node model.GraphNode) main2847aebbPlacement {
	placement := main2847aebbPlacement{version: -1}
	if node.IssueKey != nil {
		placement.issue = *node.IssueKey
	}
	if node.Parent != nil {
		placement.parentKind, placement.parentID, placement.parentRef = node.Parent.Kind, node.Parent.ID, node.Parent.Ref
	}
	if node.ParentVersion != nil {
		placement.version = *node.ParentVersion
	}
	return placement
}

// TestTheReferencesReadPlacesReasoningNodesAsMain2847aebb holds the issue key, the parent and the
// parent version of each reasoning node that links into an issue in the references read (Closure)
// to main 2847aebb's read (main2847aebbClosure), for every reader of edgeReaders: a lens on a
// retired document, which main names at the document's last version, and a finding and a risk
// standing under that lens.
func TestTheReferencesReadPlacesReasoningNodesAsMain2847aebb(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2"} {
		s.issue(key, nil, s.at(0))
	}
	retired, retiredKey := s.document("ACME-2", "retired-md", s.at(1))
	execFixture(t, s.tx, "version the retired document twice", `
		insert into artifact_versions (artifact_id, number, authors) values ($1::uuid, 1, '[]'), ($1::uuid, 2, '[]')`, retired)
	execFixture(t, s.tx, "retire the document", `insert into artifact_retirements (artifact_id) values ($1::uuid)`, retired)
	const lens, risk = "66666666-6666-4666-8666-666666666661", "66666666-6666-4666-8666-666666666662"
	finding := graphstore.FindingID(lens, "f1")
	s.storeNode(graphstore.KindLens, lens, "ACME", s.at(2))
	s.storeNode(BlockNodeKind, finding, "ACME", s.at(2))
	s.storeNode(graphstore.KindRisk, risk, "ACME", s.at(2))
	s.storeTuple(graphstore.KindLens, lens, graphstore.TuplePartOf, graphstore.KindArtifact, retiredKey, s.at(2))
	s.storeTuple(BlockNodeKind, finding, graphstore.TuplePartOf, graphstore.KindLens, lens, s.at(2))
	s.storeTuple(graphstore.KindRisk, risk, graphstore.TuplePartOf, graphstore.KindLens, lens, s.at(2))
	rows := [][2]string{{graphstore.KindLens, lens}, {graphstore.KindLensBlock, finding}, {graphstore.KindRisk, risk}}
	for _, row := range rows {
		s.mention(row[0], row[1], "ACME-1", s.at(3))
	}
	s.commit()
	placements := func(answer References) map[[2]string]main2847aebbPlacement {
		placed := map[[2]string]main2847aebbPlacement{}
		for _, link := range answer.LinkedFrom {
			placed[[2]string{link.Node.Kind, link.Node.ID}] = main2847aebbPlacementOf(link.Node)
		}
		return placed
	}
	for _, who := range edgeReaders {
		want, err := main2847aebbClosure(t, ctx, database.Pool, who, "ACME-1", closureOrigins)
		if err != nil {
			t.Fatalf("main's read for %s: %v", edgeReaderName(who), err)
		}
		got, err := Closure(ctx, database.Pool, who, "ACME-1", closureOrigins)
		if err != nil {
			t.Fatalf("the read for %s: %v", edgeReaderName(who), err)
		}
		mains, ours := placements(want), placements(got)
		for _, row := range rows {
			if _, found := mains[row]; !found {
				t.Fatalf("main's read for %s answers no %s %s, so the comparison reads none of its loader's rows", edgeReaderName(who), row[0], row[1])
			}
		}
		if pinned := mains[rows[0]]; pinned.parentKind != graphstore.KindArtifact || pinned.version != 2 {
			t.Fatalf("main's read for %s places the lens at %+v; the seed means its retired document at version 2", edgeReaderName(who), pinned)
		}
		for _, row := range rows {
			if ours[row] != mains[row] {
				t.Errorf("%s %s for %s is placed at %+v; main 2847aebb places it at %+v", row[0], row[1], edgeReaderName(who), ours[row], mains[row])
			}
		}
	}
}
