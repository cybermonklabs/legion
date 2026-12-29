package refs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ClosureRelation is one list of an issue's links that ClosurePage reads a page of: the nodes the
// issue's own content links to (RelationLinks), those of them that are documents
// (RelationMembers), or the nodes that link to the issue or to its own content
// (RelationLinkedFrom).
type ClosureRelation uint8

const (
	RelationLinks ClosureRelation = iota
	RelationMembers
	RelationLinkedFrom
)

// ClosurePage is the page of limit links at offset of relation's list of issueKey's links, as
// ClosureLinks lists them and the API's whole read answers them, and the number of links the list
// holds. It decides which links the list holds, and which node each one is, before it loads any
// node, so the total does not depend on the page and an offset at or past it answers no link. Only
// the page's nodes are then loaded and named: a node that fails to load fails the page that holds
// it and no other. A reader that does not see every row is answered no node that names no project,
// as the whole read withholds one. A node the page holds that no longer loads as the list admitted
// it fails the page, so a caller reads the list and its page in one snapshot.
func ClosurePage(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, relation ClosureRelation, offset, limit int, origins text.Origins) ([]model.ReferenceLink, int, error) {
	direction := LinksOut
	switch relation {
	case RelationLinks, RelationMembers:
	case RelationLinkedFrom:
		direction = LinksIn
	default:
		return nil, 0, fmt.Errorf("refs: no list of an issue's links is the relation %d", relation)
	}
	tagged := taggedQueryer{q}
	out, in, err := readDirectionRows(ctx, tagged, who, issueKey, direction, closureStatements)
	if err != nil {
		return nil, 0, err
	}
	links, err := admitLinks(ctx, tagged, who, slices.Concat(out, in))
	if err != nil {
		return nil, 0, err
	}
	if !access.SeesEveryRow(*who.Viewer) {
		links = slices.DeleteFunc(links, func(link admittedLink) bool { return link.project == "" })
	}
	if relation == RelationMembers {
		links = admittedDocuments(links)
	}
	return loadAdmittedPage(ctx, tagged, who, links, offset, limit, origins)
}

type admittedLink struct {
	kind, id, project string
	kinds             []string
	via               model.ReferenceVia
	rows              []linkRow
}

type admittedIdentity struct {
	kind, id, project string
}

type admission struct {
	nodeKind  string
	statement func(who model.Actor, kind string, ids []string) (string, []any, error)
}

var closureAdmissions = map[string]admission{
	graphstore.KindIssue:       {statement: issueAdmission},
	graphstore.KindArtifact:    {statement: artifactAdmission},
	BlockNodeKind:              {statement: blockAdmission},
	string(ItemAsk):            {statement: itemAdmission(ItemAsk)},
	string(ItemComment):        {statement: itemAdmission(ItemComment)},
	string(ItemMessage):        {statement: itemAdmission(ItemMessage)},
	ItemAsk.BlockKind():        {nodeKind: BlockNodeKind, statement: itemBlockAdmission(ItemAsk)},
	ItemComment.BlockKind():    {nodeKind: BlockNodeKind, statement: itemBlockAdmission(ItemComment)},
	ItemMessage.BlockKind():    {nodeKind: BlockNodeKind, statement: itemBlockAdmission(ItemMessage)},
	"component":                {statement: componentAdmission},
	graphstore.KindPerson:      {statement: storeNodeAdmission},
	graphstore.KindSession:     {statement: storeNodeAdmission},
	graphstore.KindRole:        {statement: storeNodeAdmission},
	graphstore.KindPage:        {statement: storeNodeAdmission},
	graphstore.KindLensKind:    {statement: heldNodeAdmission},
	graphstore.KindConstraint:  {statement: heldNodeAdmission},
	graphstore.KindInteraction: {statement: heldNodeAdmission},
	graphstore.KindLens:        {statement: heldNodeAdmission},
	graphstore.KindLensBlock:   {statement: heldNodeAdmission},
	graphstore.KindRisk:        {statement: heldNodeAdmission},
}

func admitLinks(ctx context.Context, q store.Queryer, who model.Actor, rows []linkRow) ([]admittedLink, error) {
	if _, err := readerAccess(who); err != nil {
		return nil, err
	}
	byKind := make(map[string][]string)
	held := make(map[[2]string]bool, len(rows))
	for _, row := range rows {
		key := [2]string{row.kind, row.id}
		if held[key] {
			continue
		}
		held[key] = true
		byKind[row.kind] = append(byKind[row.kind], row.id)
	}
	identities := make(map[[2]string]admittedIdentity, len(held))
	retired := make(map[string]string)
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		if kind == graphstore.KindIssue {
			continue
		}
		admit, admits, err := closureAdmission(ctx, kind)
		if err != nil {
			return nil, err
		}
		if !admits {
			continue
		}
		admitted, err := readAdmitted(ctx, q, who, kind, admit, byKind[kind])
		if err != nil {
			return nil, err
		}
		nodeKind := cmp.Or(admit.nodeKind, kind)
		for _, node := range admitted {
			if node.issue != nil {
				retired[node.lookup] = *node.issue
				continue
			}
			identities[[2]string{kind, node.lookup}] = admittedIdentity{kind: nodeKind, id: node.id, project: node.project}
		}
	}
	if err := admitIssues(ctx, q, who, byKind[graphstore.KindIssue], retired, identities); err != nil {
		return nil, err
	}
	return mergedLinks(rows, identities), nil
}

func closureAdmission(ctx context.Context, kind string) (admission, bool, error) {
	if nodeRegistry[kind].load == nil || (kind == ResultNodeKind && !allowsResultNodes(ctx)) {
		return admission{}, false, nil
	}
	admit, covered := closureAdmissions[kind]
	if !covered {
		return admission{}, false, fmt.Errorf("refs: the references read cannot admit a node of the kind %s before it loads one", kind)
	}
	return admit, true, nil
}

func admitIssues(ctx context.Context, q store.Queryer, who model.Actor, candidates []string, retired map[string]string, identities map[[2]string]admittedIdentity) error {
	keys := slices.Clone(candidates)
	listed := make(map[string]bool, len(candidates)+len(retired))
	for _, key := range candidates {
		listed[key] = true
	}
	for _, key := range slices.Sorted(maps.Values(retired)) {
		if !listed[key] {
			listed[key] = true
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	admitted, err := readAdmitted(ctx, q, who, graphstore.KindIssue, closureAdmissions[graphstore.KindIssue], keys)
	if err != nil {
		return err
	}
	projects := make(map[string]string, len(admitted))
	for _, node := range admitted {
		projects[node.id] = node.project
	}
	for _, key := range candidates {
		if project, seen := projects[key]; seen {
			identities[[2]string{graphstore.KindIssue, key}] = admittedIdentity{kind: graphstore.KindIssue, id: key, project: project}
		}
	}
	for lookup, key := range retired {
		if project, seen := projects[key]; seen {
			identities[[2]string{graphstore.KindArtifact, lookup}] = admittedIdentity{kind: graphstore.KindIssue, id: key, project: project}
		}
	}
	return nil
}

type admittedNode struct {
	lookup, id, project string
	issue               *string
}

func readAdmitted(ctx context.Context, q store.Queryer, who model.Actor, kind string, admit admission, ids []string) ([]admittedNode, error) {
	statement, args, err := admit.statement(who, kind, ids)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("admit the %s nodes of the references read: %w", kind, err)
	}
	admitted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (admittedNode, error) {
		var node admittedNode
		err := row.Scan(&node.lookup, &node.id, &node.project, &node.issue)
		return node, err
	})
	if err != nil {
		return nil, fmt.Errorf("admit the %s nodes of the references read: %w", kind, err)
	}
	return admitted, nil
}

func mergedLinks(rows []linkRow, identities map[[2]string]admittedIdentity) []admittedLink {
	links := make([]admittedLink, 0, len(identities))
	listed := make(map[[2]string]int, len(identities))
	for _, row := range rows {
		node, admitted := identities[[2]string{row.kind, row.id}]
		if !admitted {
			continue
		}
		key := [2]string{node.kind, node.id}
		if at, seen := listed[key]; seen {
			link := &links[at]
			kinds := slices.Concat(link.kinds, row.kinds)
			slices.Sort(kinds)
			link.kinds = slices.Compact(kinds)
			if cmp.Or(strings.Compare(row.via.Kind, link.via.Kind), strings.Compare(row.via.ID, link.via.ID)) < 0 {
				link.via = row.via
			}
			link.rows = append(link.rows, row)
			continue
		}
		listed[key] = len(links)
		links = append(links, admittedLink{kind: node.kind, id: node.id, project: node.project, kinds: row.kinds, via: row.via, rows: []linkRow{row}})
	}
	slices.SortFunc(links, func(left, right admittedLink) int {
		return cmp.Or(strings.Compare(left.kind, right.kind), strings.Compare(left.id, right.id))
	})
	return links
}

func admittedDocuments(links []admittedLink) []admittedLink {
	documents := make([]admittedLink, 0, len(links))
	for _, link := range links {
		if link.kind == graphstore.KindArtifact {
			documents = append(documents, link)
		}
	}
	return documents
}

func loadAdmittedPage(ctx context.Context, q store.Queryer, who model.Actor, links []admittedLink, offset, limit int, origins text.Origins) ([]model.ReferenceLink, int, error) {
	total := len(links)
	start := min(offset, total)
	page := links[start : start+min(limit, total-start)]
	list := make([]model.ReferenceLink, len(page))
	if len(page) == 0 {
		return list, total, nil
	}
	var lookups []edgeRow
	for _, link := range page {
		for _, row := range link.rows {
			lookups = append(lookups, edgeRow{otherKind: row.kind, otherID: row.id})
		}
	}
	nodes, err := resolveNodes(ctx, q, who, true, allScopes, lookups)
	if err != nil {
		return nil, 0, err
	}
	for index, link := range page {
		for _, row := range link.rows {
			node, found := nodes[[2]string{row.kind, row.id}]
			if !found {
				return nil, 0, fmt.Errorf("refs: the %s %s the references read admitted to its page loads as no node", row.kind, row.id)
			}
			if node.Kind != link.kind || node.ID != link.id {
				return nil, 0, fmt.Errorf("refs: the %s %s the references read admitted to its page as the %s %s loads as the %s %s",
					row.kind, row.id, link.kind, link.id, node.Kind, node.ID)
			}
		}
		node := nodes[[2]string{link.rows[0].kind, link.rows[0].id}]
		list[index] = model.ReferenceLink{Node: node.GraphNode, Name: node.name(origins), Kinds: link.kinds, Via: link.via}
	}
	return list, total, nil
}

func issueAdmission(who model.Actor, _ string, keys []string) (string, []any, error) {
	storedWith, storedJoin, _, seen := visibleStoredRows(graphstore.KindIssue, "i.key", "$1::text[]", "$2")
	args := []any{keys, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return "", nil, err
	}
	readable := ""
	if viewer != nil {
		readable = ` and ` + access.ProjectClause("i.project_key", viewer())
	}
	return withQueries(storedWith) + `
		select i.key, i.key, i.project_key, null::text
		from issues i
		` + storedJoin + `
		where i.key = any(` + listedTexts + `) and ` + seen + readable, args, nil
}

func artifactAdmission(who model.Actor, _ string, refKeys []string) (string, []any, error) {
	predicate, listed, addressed := `a.ref_key = any(`+listedTexts+`)`, `$1::text[]`, any(refKeys)
	if len(refKeys) == 1 {
		predicate, listed, addressed = `a.ref_key = $1`, `array[$1::text]`, refKeys[0]
	}
	storedWith, storedJoin, _, seen := visibleStoredRows(graphstore.KindArtifact, "a.ref_key", listed, "$2")
	args := []any{addressed, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return "", nil, err
	}
	return withQueries(storedWith) + `
		select a.ref_key, a.id::text, coalesce(a.project_key, ''),
		       case when retirement.retired is not null and deletion.deleted_at is null then a.issue_key end
		from artifacts a
		left join lateral (
			select true as retired from artifact_retirements r where r.artifact_id = a.id limit 1
		) retirement on true
		left join lateral (
			select d.deleted_at from artifact_deletions d where d.artifact_id = a.id limit 1
		) deletion on true
		` + storedJoin + `
		where ` + predicate + ` and ` + seen + documentAccess("a", viewer), args, nil
}

func blockAdmission(who model.Actor, _ string, ids []string) (string, []any, error) {
	held, args := blockNodesAddressed(ids, who)
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return "", nil, err
	}
	storedJoin, _, seen := visibleStoredKind(BlockNodeKind, "d.node_id", "$2")
	return `
		select d.node_id, d.node_id, coalesce(a.project_key, ''), null::text
		from document_blocks d
		cross join lateral (
			select a.id, a.project_key from artifacts a where a.id = d.artifact_id` + documentAccess("a", viewer) + `
				and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = a.id and deletion.deleted_at is not null)
			limit 1
		) a
		` + storedJoin + `
		where ` + held + ` and ` + seen, args, nil
}

func itemAdmission(item ItemKind) func(model.Actor, string, []string) (string, []any, error) {
	tables, _ := item.tables()
	project, owners := itemProject(item, "x")
	return func(who model.Actor, _ string, ids []string) (string, []any, error) {
		storedWith, storedJoin, _, seen := visibleStoredRows(string(item), "x.id::text", "$1::uuid[]::text[]", "$2")
		args := []any{itemIDs(ids), VisibilityArg(who)}
		viewer, err := readerArgument(binder(&args), who)
		if err != nil {
			return "", nil, err
		}
		return withQueries(storedWith) + `
			select x.id::text, x.id::text, ` + project + `, null::text
			from ` + tables.items + ` x
			` + owners + `
			` + storedJoin + `
			where x.id = any(` + listedUUIDs + `) and ` + seen + item.andOwned("x") + itemAccess(item, "x", viewer), args, nil
	}
}

func itemBlockAdmission(item ItemKind) func(model.Actor, string, []string) (string, []any, error) {
	tables, _ := item.tables()
	project, owners := itemProject(item, "t")
	issued := ""
	if item == ItemMessage {
		issued = ` and t.issue_key is not null`
	}
	return func(who model.Actor, kind string, ids []string) (string, []any, error) {
		storedJoin, _, seen := visibleStoredKind(kind, "b.node_id", "$2")
		args := []any{ids, VisibilityArg(who)}
		viewer, err := readerArgument(binder(&args), who)
		if err != nil {
			return "", nil, err
		}
		return `
			select b.node_id, b.node_id, ` + project + `, null::text
			from ` + tables.blocks + ` b
			join ` + tables.items + ` t on t.id = b.` + tables.item + `
			` + owners + `
			` + storedJoin + `
			where b.node_id = any($1) and b.position is not null` + item.andOwned("t") + issued + `
			and ` + seen + itemAccess(item, "t", viewer), plannedWithValues(args), nil
	}
}

func itemProject(item ItemKind, alias string) (project, owners string) {
	owners = `left join lateral (select i.project_key from issues i where i.key = ` + alias + `.issue_key limit 1) owning_issue on true`
	if item == ItemMessage {
		return `coalesce(owning_issue.project_key, '')`, owners
	}
	return `coalesce(owning_issue.project_key, owning_document.project_key, '')`, owners + `
			left join lateral (select a.project_key from artifacts a where a.id = ` + alias + `.artifact_id limit 1) owning_document on true`
}

func componentAdmission(who model.Actor, _ string, ids []string) (string, []any, error) {
	const address = "c.project_key || '/' || c.id"
	args := []any{ids, VisibilityArg(who)}
	readable, err := heldAccess(&args, who, "component", address, false)
	if err != nil {
		return "", nil, err
	}
	return `
		select ` + address + `, ` + address + `, c.project_key, null::text
		from components c
		where ` + address + ` = any($1) and ` + VisibleKind("component", address, "$2") + readable, args, nil
}

func storeNodeAdmission(who model.Actor, kind string, ids []string) (string, []any, error) {
	args := []any{kind, ids, graphstore.StateGone, VisibilityArg(who)}
	readable, err := heldAccess(&args, who, kind, "graph_nodes.id", false)
	if err != nil {
		return "", nil, err
	}
	return `
		select id, id, ''::text, null::text from graph_nodes
		where kind = $1 and id = any($2) and state <> $3 and ` + VisibleRow("graph_nodes", "$4") + readable, args, nil
}

func heldNodeAdmission(who model.Actor, kind string, ids []string) (string, []any, error) {
	args := []any{StoredKindOf(kind), ids, graphstore.StateGone, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return "", nil, err
	}
	project := `coalesce(held.project_key, '')`
	if kind == graphstore.KindLensKind {
		project = `''::text`
	}
	return `
		select held.id, held.id, ` + project + `, null::text from graph_nodes held
		where ` + heldNodesWhere(kind) + heldAccessFor(viewer, kind, "held.id", false), args, nil
}
