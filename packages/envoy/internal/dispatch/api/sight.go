package api

// sight.go is the gate every route of the table stands behind for what its caller sees: each route
// states a sight class (routeDecl.Sight, a routeRow's Sight), register refuses a table holding a
// route that states none or one its facts contradict (sightClassRefusals), and the mount wraps
// every route in the class it states (holdToSight). The rule of who sees a project and a
// conversation is the access package's, written once in SQL (access.ProjectClause and the clauses
// over thread rows); this file decides which of those rules a route meets before its handler runs.
//
// The viewer, what the request's caller sees (access.Resolve), is resolved once a request and
// carried on its context (viewerFrom), so the prefix layer, the gate and the handlers behind it
// (actingViewer, viewerOf) read one viewer.
//
// Main's own arm of every clause holds here too (access.SessionClause's R9): an open viewer of a
// deployment that holds no private project sees every row, so the gate reads no row for it, and a
// deployment that holds no private project and no restricted member answers every request as it
// did before the gate.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sightClass is what a caller that does not see a row a route reads or writes reaches, as the
// route's declaration states it.
type sightClass int

const (
	// sightUnset is a route that states no class, which register refuses to mount.
	sightUnset sightClass = iota
	// sightPath is a route whose path names one row (ProjectOf): a caller that does not see that
	// row is answered as for a row nobody holds, and every other caller reaches the handler, which
	// answers its own 404 for a row that does not exist (sightOf).
	sightPath
	// sightFiltered is a route whose handler's statements bind the caller's viewer themselves
	// (access.ProjectClause and the clauses over thread rows): search, the search records, the
	// search coverage and the answerer.
	sightFiltered
	// sightUntilPrivate is a route whose rows no statement holds to the caller's viewer yet: the
	// gate admits every full member, whatever is private, and refuses a restricted member 403
	// RESTRICTED_MEMBER. So the class refuses no caller production serves today, which is every
	// caller it has; only a restricted member, whom production has none of, is refused beyond
	// main. The gate's admission is not the whole answer: a route of this class whose own reads
	// hold a row to its caller keeps those holds (the prefix layer's document clause, for one),
	// and a later slice holds each row of these routes to what its caller sees, which is what the
	// collaborator needs and this class does not give.
	sightUntilPrivate
	// sightOpenOnly is a route refused to a restricted member, 403 RESTRICTED_MEMBER, and served
	// to every other caller: the merge bot, the forward-merge read, GitHub's reads, the credential
	// decisions, the deployment's own writes, and the creates whose path names no row (an issue,
	// whose handler holds the project its body names to the caller's viewer, and a project).
	sightOpenOnly
	// sightOwn is a route that reads or writes the caller's own rows alone: who it is, its tokens,
	// its sign-ins and its definitions.
	sightOwn
	// sightDeployment is a route that reads or writes no row of a project or of a conversation:
	// the route indexes, the OpenAPI document, the block schema, the dashboard's builds and the
	// test hooks.
	sightDeployment
)

// String is the class as a route's declaration names it, for a refusal of the table and a test's
// message.
func (class sightClass) String() string {
	switch class {
	case sightPath:
		return "sightPath"
	case sightFiltered:
		return "sightFiltered"
	case sightUntilPrivate:
		return "sightUntilPrivate"
	case sightOpenOnly:
		return "sightOpenOnly"
	case sightOwn:
		return "sightOwn"
	case sightDeployment:
		return "sightDeployment"
	}
	return "sightUnset"
}

// viewerKey carries the viewer of a request's caller on its context (viewerFrom).
type viewerKey struct{}

// viewerCellKey carries the promise of that viewer, which the gate of a row viewerOnFirstRead names
// makes and the first reader keeps (viewerCell).
type viewerCellKey struct{}

// viewerCell is the viewer of a request's caller, resolved at the first read of it and not before.
// The gate of a row viewerOnFirstRead names carries one in place of a resolved viewer
// (holdToSight): such a row's handler judges every row it answers itself and the gate refuses
// nothing, so a request the handler answers without reading what its caller sees - a 304 of a
// validator the request sent, which is most polls of the question map - then reads no row for a
// viewer nobody asks for. Every other row resolves eagerly: a class whose refusal stands ahead of
// the handler may not depend on whether a handler reads a viewer, and any other sightFiltered
// handler may first read its viewer inside a transaction or under an open cursor, where a resolve
// would ask the pool for a second connection, which the pool refuses (store.ErrNestedAcquire).
//
// Its answer is one request's: resolved once under the Once, and the same for every reader after.
// A resolve that fails leaves the empty viewer, which sees nothing, so a reader of it that reads
// no error holds its answer to nothing rather than answer rows unheld; the error stands for every
// reader that answers it - requestViewer, which the gate and the answer hold write
// (answer_hold.go), and viewerFromErr, which the reads held to the caller answer through
// (viewerOf, graph_reader.go).
type viewerCell struct {
	once    sync.Once
	resolve func() (model.Viewer, bool, error)

	viewer   model.Viewer
	resolved bool
	err      error
}

// read is the cell's viewer, whether its caller resolved one, and the error of a resolve that
// failed. It resolves at most once, whatever the number of readers.
func (cell *viewerCell) read() (model.Viewer, bool, error) {
	cell.once.Do(func() {
		cell.viewer, cell.resolved, cell.err = cell.resolve()
		if cell.err != nil {
			cell.viewer, cell.resolved = model.Viewer{}, true
		}
	})
	return cell.viewer, cell.resolved, cell.err
}

// viewerFromErr is the viewer ctx carries, whether it carries one, and the error of a promise
// whose resolve failed (viewerCell): the read that answers the caller carries that error out as
// the server's error, since the empty viewer the promise is left holding sees nothing and would
// answer a read of every row as a read of none. Every reader that answers rows rather than a
// refusal reads the viewer through this.
func viewerFromErr(ctx context.Context) (model.Viewer, bool, error) {
	if viewer, held := ctx.Value(viewerKey{}).(model.Viewer); held {
		return viewer, true, nil
	}
	cell, promised := ctx.Value(viewerCellKey{}).(*viewerCell)
	if !promised {
		return model.Viewer{}, false, nil
	}
	return cell.read()
}

// viewerFrom is the viewer ctx carries, and false where it carries none: a request the gate did not
// resolve one for, a caller that did not authenticate, or a context made apart from a request. A
// context carrying a promise of its caller's viewer (viewerCell) resolves it here, at this first
// read; a resolve that failed answers the empty viewer, which sees nothing, so every reader of a
// sight it could not read holds its answer to nothing. A reader that answers that failure as the
// server's error reads viewerFromErr instead.
func viewerFrom(ctx context.Context) (model.Viewer, bool) {
	viewer, held, _ := viewerFromErr(ctx)
	return viewer, held
}

// viewerSeesEveryRow reports whether viewer sees every row without a statement reading one: the
// server's own viewer, and an open viewer of a deployment that holds no private project (R9).
func viewerSeesEveryRow(viewer model.Viewer) bool {
	return viewer.All || viewer.Open && !viewer.AnyPrivate
}

// viewerHidesRows reports whether ctx carries the viewer of a caller that does not see every row,
// whose writes hold each row their body names to what it sees (foreignDependencyTargets).
func viewerHidesRows(ctx context.Context) bool {
	viewer, held := viewerFrom(ctx)
	return held && !viewerSeesEveryRow(viewer)
}

// projectSeen is the test of whether ctx's viewer sees a project: every project for a request
// that carries no viewer or a viewer that sees every row, and otherwise the projects it sees. A
// row of no project ("") passes, as its own rule (a conversation's) is not a project's.
func projectSeen(ctx context.Context) func(project string) bool {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return func(string) bool { return true }
	}
	return func(project string) bool { return project == "" || slices.Contains(viewer.Sees, project) }
}

// nodeSeenBy reports whether ctx's viewer sees node's project (projectSeen).
func nodeSeenBy(ctx context.Context, node model.GraphNode) bool {
	return projectSeen(ctx)(node.Project)
}

// issueKeyHiddenSQL is whether the issue key keyExpr names what the viewer bound at viewerParam
// may not read: an issue the database holds in a project that viewer does not see
// (access.IssueProjectClause), or, where no issue holds the key, a project the database holds and
// that viewer does not see that the key's prefix names, the text before its last `-` as an issue
// key reads it (access.ProjectClause), since the key names that project. Any other key no issue
// holds, the empty key of a project's own observation among them, is hidden from no viewer.
func issueKeyHiddenSQL(keyExpr, viewerParam string) string {
	return issueKeyHiddenSQLIn("", keyExpr, viewerParam)
}

// issueKeyHiddenSQLIn is issueKeyHiddenSQL over the issues and projects tables of schema ("" for
// the search path's own, else a qualifier such as "public."), for a statement that runs at a cut
// but must read the current tables. With a schema the issue's project is read from schema's issues
// under access.ProjectClause, since access.IssueProjectClause names issues unqualified.
func issueKeyHiddenSQLIn(schema, keyExpr, viewerParam string) string {
	issueHidden := access.IssueProjectClause(keyExpr, viewerParam)
	if schema != "" {
		issueHidden = access.ProjectClause(`(select held_project.project_key from `+schema+`issues held_project where held_project.key = `+keyExpr+`)`, viewerParam)
	}
	return `(case when exists (select 1 from ` + schema + `issues held_issue where held_issue.key = ` + keyExpr + `)
		then not ` + issueHidden + `
		else exists (select 1 from ` + schema + `projects named
			where named.key = substring(` + keyExpr + ` from '^(.*)-[^-]*$') and not ` + access.ProjectClause("named.key", viewerParam) + `) end)`
}

// seenIssueKeys is keys, in their order, without each key ctx's viewer may not read
// (issueKeyHiddenSQL), and keys as they stand for a viewer that sees every row.
func seenIssueKeys(ctx context.Context, q store.Queryer, keys []string) ([]string, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) || len(keys) == 0 {
		return keys, nil
	}
	rows, err := q.Query(ctx, `select k.key from unnest($1::text[]) with ordinality k(key, ordinality)
		where not `+issueKeyHiddenSQL("k.key", "$2")+`
		order by k.ordinality`, keys, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which issues the caller sees: %w", err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which issues the caller sees: %w", err)
	}
	if seen == nil {
		seen = []string{}
	}
	return seen, nil
}

// askSeen reports whether ctx's viewer sees the ask id names, by its issue or its document
// (access.ItemOwnerClause); false for an id no ask has, and true for a viewer that sees every row.
func askSeen(ctx context.Context, q store.Queryer, id string) (bool, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return true, nil
	}
	var sees bool
	err := q.QueryRow(ctx, `select `+access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2")+` from asks a where a.id::text = $1`,
		id, access.VisibilityArgument(viewer)).Scan(&sees)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the caller sees the ask %s: %w", id, err)
	}
	return sees, nil
}

// specFormAnswerFor holds one spec form answer to what ctx's viewer sees. The judgment itself is
// every reader's (approvedSpecTexts), so two readers meet one rule, and each is told only what it
// may read: the root is named only to a caller that may read it; the list keeps a term, and an
// approved version Dispatch could not read, only where the caller may read the issue that holds
// it, the root's own terms.md among them; a finding whose other issue (specform.Finding.Issue) the
// caller may not read loses the words that name that issue's document, its name too where the
// finding is that document's (specform.Finding.Withheld), and keeps any text of the caller's own,
// so its author still learns which text breaks the form and why; and
// a finding is kept only where its document is the one read or one the caller sees
// (access.DocumentClause). Each issue is judged by seenIssueKeys. A viewer that sees every row is
// answered the root, the list and every finding as they are.
func specFormAnswerFor(ctx context.Context, q store.Queryer, read string, root *string, findings []specFormFinding, list specFormList) (*string, []specFormFinding, specFormList, error) {
	return specFormHeldFrom(ctx, q, read, root, findings, list, "you")
}

// specFormHeldFrom is specFormAnswerFor with the withheld words told to reader
// (specform.Finding.WithheldFrom): "you" for an answer its caller reads, or words for every
// reader of a stored text (askReaders).
func specFormHeldFrom(ctx context.Context, q store.Queryer, read string, root *string, findings []specFormFinding, list specFormList, reader string) (*string, []specFormFinding, specFormList, error) {
	if !viewerHidesRows(ctx) {
		return root, findings, list, nil
	}
	var named []string
	if root != nil && *root != "" {
		named = append(named, *root)
	}
	for _, term := range list.Terms {
		named = append(named, term.Issue)
	}
	for _, unread := range list.Unread {
		named = append(named, unread.Issue)
	}
	for _, finding := range findings {
		if finding.Issue != "" {
			named = append(named, finding.Issue)
		}
	}
	hidden, err := hiddenIssueKeys(ctx, q, named)
	if err != nil {
		return nil, nil, specFormList{}, err
	}
	if root != nil && hidden[*root] {
		root = nil
	}
	if list.Terms != nil {
		list.Terms = slices.DeleteFunc(slices.Clone(list.Terms), func(term specFormTerm) bool { return hidden[term.Issue] })
	}
	if list.Unread != nil {
		list.Unread = slices.DeleteFunc(slices.Clone(list.Unread), func(unread specFormUnread) bool { return hidden[unread.Issue] })
	}
	findings = slices.Clone(findings)
	for index, finding := range findings {
		if hidden[finding.Issue] {
			findings[index].Finding = finding.WithheldFrom(reader)
		}
	}
	var ids []string
	for _, finding := range findings {
		if finding.ArtifactID != read && !slices.Contains(ids, finding.ArtifactID) {
			ids = append(ids, finding.ArtifactID)
		}
	}
	if len(ids) == 0 {
		return root, findings, list, nil
	}
	viewer, _ := viewerFrom(ctx)
	rows, err := q.Query(ctx, `select a.id::text from artifacts a where a.id::text = any($1) and `+access.DocumentClause("a", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, specFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, specFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	return root, slices.DeleteFunc(findings, func(finding specFormFinding) bool {
		return finding.ArtifactID != read && !slices.Contains(visible, finding.ArtifactID)
	}), list, nil
}

// hiddenIssueKeys is each of keys ctx's viewer may not read (issueKeyHiddenSQL, read through
// seenIssueKeys), as a set; empty for a viewer that sees every row.
func hiddenIssueKeys(ctx context.Context, q store.Queryer, keys []string) (map[string]bool, error) {
	slices.Sort(keys)
	keys = slices.Compact(keys)
	seen, err := seenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	hidden := make(map[string]bool, len(keys)-len(seen))
	for _, key := range keys {
		if !slices.Contains(seen, key) {
			hidden[key] = true
		}
	}
	return hidden, nil
}

// seenDescendants is descendants, the issues below root as refs.IssueDescendants read them, in
// their order, without each issue of a project ctx's viewer does not see and each issue below one,
// since such an issue is not reached through a hidden one (access.IssueProjectClause on every step
// of the walk, which refs.IssueDepthCap bounds as IssueDescendants is bounded); descendants as they
// stand for a viewer that sees every row.
func seenDescendants(ctx context.Context, q store.Queryer, root string, descendants []string) ([]string, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) || len(descendants) == 0 {
		return descendants, nil
	}
	rows, err := q.Query(ctx, `
		with recursive seen as (
			select c.key, 1 as depth from issues c where c.parent_key = $1 and `+access.IssueProjectClause("c.key", "$3")+`
			union
			select c.key, s.depth + 1 from issues c join seen s on c.parent_key = s.key
			where s.depth < $4 and `+access.IssueProjectClause("c.key", "$3")+`
		)
		select key from seen where key = any($2)`, root, descendants, access.VisibilityArgument(viewer), refs.IssueDepthCap)
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	reached, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	seen := make(map[string]bool, len(reached))
	for _, key := range reached {
		seen[key] = true
	}
	return slices.DeleteFunc(slices.Clone(descendants), func(key string) bool { return !seen[key] }), nil
}

// farEndUnseen reports whether a block a write's body names, of kind at address
// (`<ref_key>#<block id>`), stands on a document that ctx's viewer does not see or that nobody
// holds, read by access.DocumentClause before any read that answers for the document itself, as an
// owed block index does (pointerEnd). Any other kind, and a viewer that sees every row, is false.
func farEndUnseen(ctx context.Context, q store.Queryer, kind, address string) (bool, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) || kind != refs.BlockNodeKind {
		return false, nil
	}
	refKey, _, _ := strings.Cut(address, "#")
	var sees bool
	err := q.QueryRow(ctx, `select `+access.DocumentClause("a", "$2")+` from artifacts a where a.ref_key = $1`,
		refKey, access.VisibilityArgument(viewer)).Scan(&sees)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the caller sees the document of %s: %w", address, err)
	}
	return !sees, nil
}

// seenReferences is a references read without what ctx's viewer does not see: each member whose
// document it does not see (access.DocumentClause), each link and backlink whose node is of a
// project it does not see, and each whose node is of no project and whose own kind's rule refuses
// it (seenNodes). A viewer that sees every row keeps every one.
func seenReferences(ctx context.Context, q store.Queryer, read refs.References) (refs.References, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return read, nil
	}
	nodes := make([][2]string, 0, len(read.Links)+len(read.LinkedFrom))
	for _, link := range slices.Concat(read.Links, read.LinkedFrom) {
		if link.Node.Project == "" {
			nodes = append(nodes, [2]string{link.Node.Kind, link.Node.ID})
		}
	}
	seenNode, err := seenNodes(ctx, q, viewer, nodes, false)
	if err != nil {
		return refs.References{}, err
	}
	seen := projectSeen(ctx)
	link := func(link model.ReferenceLink) bool {
		if link.Node.Project == "" {
			return !seenNode[[2]string{link.Node.Kind, link.Node.ID}]
		}
		return !seen(link.Node.Project)
	}
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), link)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), link)
	if len(read.Members) == 0 {
		return read, nil
	}
	refKeys := make([]string, len(read.Members))
	for index, member := range read.Members {
		refKeys[index] = member.RefKey
	}
	rows, err := q.Query(ctx, `select a.ref_key from artifacts a where a.ref_key = any($1) and `+access.DocumentClause("a", "$2"),
		refKeys, access.VisibilityArgument(viewer))
	if err != nil {
		return refs.References{}, fmt.Errorf("read which documents of the references the caller sees: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return refs.References{}, fmt.Errorf("read which documents of the references the caller sees: %w", err)
	}
	read.Members = slices.DeleteFunc(slices.Clone(read.Members), func(member refs.Member) bool {
		return !slices.Contains(visible, member.RefKey)
	})
	return read, nil
}

// seenNodes is which of nodes, each the (kind, id) address its read answers a node by, ctx's
// viewer sees by that node's own kind's rule (refs.SeenNode: a document and its blocks by
// access.DocumentClause, an item by its owner, a message by its parties, a person, a session, a
// role and a page by theirs), in one statement whatever their number and kinds. It is the rule of
// a row that belongs to no project, which the project rule has nothing to judge by: a conversation
// file and what stands on it, a direct message, and a node only the store holds.
//
// byRefKey is how a document among them is addressed, which the read decides and refs.SeenNode
// reads the artifacts row by: a graph node carries its uuid, whatever the read keyed it by
// (refs/graph.go's artifact node is built with ID: id), and a graph edge carries the end's
// ref_key, as graph_edges stores a document's address. A pair addressed the other way matches no
// row, so every reader would be refused the node, the control among them.
func seenNodes(ctx context.Context, q store.Queryer, viewer model.Viewer, nodes [][2]string, byRefKey bool) (map[[2]string]bool, error) {
	seen := map[[2]string]bool{}
	if len(nodes) == 0 {
		return seen, nil
	}
	kinds, ids := make([]string, 0, len(nodes)), make([]string, 0, len(nodes))
	for _, node := range nodes {
		kinds, ids = append(kinds, node[0]), append(ids, node[1])
	}
	rows, err := q.Query(ctx, `select distinct asked.kind, asked.id from unnest($1::text[], $2::text[]) as asked (kind, id) where `+
		refs.SeenNode("asked.kind", "asked.id", byRefKey, "$3"), kinds, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which of the references' rows of no project the caller sees: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var node [2]string
		if err := rows.Scan(&node[0], &node[1]); err != nil {
			return nil, fmt.Errorf("read which of the references' rows of no project the caller sees: %w", err)
		}
		seen[node] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which of the references' rows of no project the caller sees: %w", err)
	}
	return seen, nil
}

// seenOutgoing and seenReferencedBy are a document's references without those of a project ctx's
// viewer does not see — a cited document of such a project, and an item of one — and without
// those of no project whose own kind's rule refuses it (seenNodes), the conversation files, the
// items on them and the direct messages among them. An outgoing edge names its end as the graph
// stores it, a document by its ref_key; a backlink names its source as a graph node, a document by
// its uuid (refs/graph.go).
func seenOutgoing(ctx context.Context, q store.Queryer, outgoing []model.OutgoingReference) ([]model.OutgoingReference, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return outgoing, nil
	}
	nodes := make([][2]string, 0, len(outgoing))
	for _, edge := range outgoing {
		if edge.Artifact == nil || edge.Artifact.Project == "" {
			nodes = append(nodes, [2]string{edge.Kind, edge.ToID})
		}
	}
	seenNode, err := seenNodes(ctx, q, viewer, nodes, true)
	if err != nil {
		return nil, err
	}
	seen := projectSeen(ctx)
	return slices.DeleteFunc(outgoing, func(edge model.OutgoingReference) bool {
		if edge.Artifact == nil || edge.Artifact.Project == "" {
			return !seenNode[[2]string{edge.Kind, edge.ToID}]
		}
		return !seen(edge.Artifact.Project)
	}), nil
}

func seenReferencedBy(ctx context.Context, q store.Queryer, referencedBy []model.ReferencedBy) ([]model.ReferencedBy, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return referencedBy, nil
	}
	nodes := make([][2]string, 0, len(referencedBy))
	for _, edge := range referencedBy {
		if edge.Project == "" {
			nodes = append(nodes, [2]string{edge.Kind, edge.ID})
		}
	}
	seenNode, err := seenNodes(ctx, q, viewer, nodes, false)
	if err != nil {
		return nil, err
	}
	seen := projectSeen(ctx)
	return slices.DeleteFunc(referencedBy, func(edge model.ReferencedBy) bool {
		if edge.Project == "" {
			return !seenNode[[2]string{edge.Kind, edge.ID}]
		}
		return !seen(edge.Project)
	}), nil
}

// RestrictedMember reports whether login is a restricted member, for the router's routes beside
// the table, which resolve no viewer of the table's: the GitHub proxy refuses such a member.
func RestrictedMember(ctx context.Context, database *store.Store, login string) (bool, error) {
	kind, err := access.MemberKind(ctx, database.Pool, login)
	return kind == model.MemberRestricted, err
}

// requestViewer is r carrying what its caller sees, and that viewer: the one r carries already,
// the one its promise resolves (viewerCell, which the gate of a row viewerOnFirstRead names
// carries), else access.Resolve over the caller optionalActor resolves (resolveViewer), carried
// beside that caller (resolvedCallerKey) so no layer behind resolves either again. A caller whose
// credential does not resolve, or whose lookup fails (an identity service that cannot answer), is
// that refusal (err): the gate writes it and passes nothing on, so no request reaches a handler
// with a viewer nobody read. A promise whose resolve failed, that refusal among them, answers that
// failure here, as a resolve made here does, so the caller writes it. resolved is false, with no
// error, for a caller access resolves to no viewer (access.ErrUnresolvedActor) and for a server
// with no store, which reads no row at all.
func (s *server) requestViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if viewer, held := r.Context().Value(viewerKey{}).(model.Viewer); held {
		return r, viewer, true, nil
	}
	if cell, promised := r.Context().Value(viewerCellKey{}).(*viewerCell); promised {
		viewer, resolved, err := cell.read()
		return r, viewer, resolved, err
	}
	return s.resolveViewer(r)
}

// resolveViewer is requestViewer's own read of the caller's viewer, for a request carrying
// neither a viewer nor a promise of one, and the body of each promise the gate makes.
func (s *server) resolveViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return r, model.Viewer{}, false, nil
	}
	if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
		r = s.withResolvedCaller(r)
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return r, model.Viewer{}, false, err
	}
	// The memory's sequence before the read, so a viewer a notification crosses is not kept
	// (AnswerNames.rememberViewer): the write it announces may be one this read did not see.
	at := s.deps.AnswerNames.viewerMark()
	viewer, err := access.Resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, actor)
	switch {
	case errors.Is(err, access.ErrUnresolvedActor):
		return r, model.Viewer{}, false, nil
	case err != nil:
		return r, model.Viewer{}, false, err
	}
	// Kept for the reads that need only what this caller sees and would otherwise resolve it
	// again, such as the sight a question-map validator binds (questionMapSightAAD), under the
	// caller as optionalActor answers it, its credential included (callerCredential).
	s.deps.AnswerNames.rememberViewer(callerCredential(actor), viewer, at)
	return r.WithContext(context.WithValue(r.Context(), viewerKey{}, viewer)), viewer, true, nil
}

// heldBySight reports whether the sight gate holds the document a route's path names: a sightPath
// route whose row is the one the document check reads (documentPathOf). There the gate is that
// document's one rule and the document check mounts nothing (withinSeenDocument): the gate answers
// a hidden document and a missing one alike, before any key is claimed or any body decoded.
func heldBySight(route apiRoute) bool {
	of := documentPathOf(route)
	return route.Sight == sightPath && of != projectPathNone && route.ProjectOf == of
}

// promiseViewer is r carrying the promise of its caller's viewer, which the first reader of that
// viewer resolves and every reader after it reads (viewerCell). A request that carries one
// already, or a viewer already resolved, is left as it is.
func (s *server) promiseViewer(r *http.Request) *http.Request {
	if _, held := r.Context().Value(viewerKey{}).(model.Viewer); held {
		return r
	}
	if _, promised := r.Context().Value(viewerCellKey{}).(*viewerCell); promised {
		return r
	}
	promise := r
	cell := &viewerCell{resolve: func() (model.Viewer, bool, error) {
		_, viewer, resolved, err := s.resolveViewer(promise)
		return viewer, resolved, err
	}}
	return r.WithContext(context.WithValue(r.Context(), viewerCellKey{}, cell))
}

// viewerOnFirstRead is every sightFiltered row whose gate carries the promise of its caller's
// viewer (viewerCell) rather than resolving it ahead of the handler: the question map, which
// answers most polls 304 from its validator and the viewer this process remembers
// (questionMapSightAAD), and so reads no viewer for them. A row is named here only where its
// handler reads its caller's viewer before it holds any connection of the pool, as the question
// map's does (readsHeldToCaller, ahead of its transaction). A promise first read inside a
// transaction or under an open cursor asks the pool for a second connection, which the pool
// refuses (store.ErrNestedAcquire), and any other failed resolve answers its own error: the
// promise then holds the empty viewer and that error, and the error is what every reader of it
// answers - the handler's own reads (questionMapSightAAD and readsHeldToCaller, each writing the
// server's error), and the answer hold where the scan of the body finds a name
// (answerHoldWriter.heldBody). No read of such a request answers rows as a viewer that sees
// nothing, and a write that answers no body changes nothing.
var viewerOnFirstRead = map[string]bool{
	http.MethodGet + " " + questionMapRoute: true,
}

// holdToSight wraps one route of the table in the hold its sight class states. register mounts
// every route inside it (routeHandler), and refuses a table whose classes it cannot hold
// (sightClassRefusals). A route a test builds by hand states no class, and is returned as it is.
// Every class but sightOwn and sightDeployment reads the caller's viewer (requestViewer), and a
// caller whose viewer it could not read is refused with that failure: no class passes such a
// request on. A row whose gate carries the promise of that viewer instead (promiseViewer) refuses
// a caller whose lookup fails here all the same, and its first reader writes a failed resolve of
// the viewer (viewerCell), so no read of it answers as a viewer that sees nothing.
//
// It runs inside the prefix layer, which has rewritten an id written short into the whole id of a
// row the caller sees (resolveIDPrefixes), so the row it reads is the row the handler reads. On a
// write it runs inside the login, sign-in and session checks, and outside the project check, the
// keyed layer, the body's spool and the route's decoder. So for a caller that does not see every
// row, a sightPath route answers a row the caller does not see and a row nobody holds with one
// answer before any of those reads the request: to a project-scoped credential's write, the
// project check's 403 PROJECT_SCOPE, its answer to a row nobody holds; to every other caller the
// gate's own 404 (sightNotFound). No idempotency key is claimed, the route decodes no body, and no
// header or word of the route's own answer tells the two apart. (The outer drain still reads what
// is left of the body while the answer is written, alike for both.)
func (s *server) holdToSight(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case sightOwn, sightDeployment:
		return next
	case sightFiltered:
		if viewerOnFirstRead[name] {
			// The promise of the viewer alone: such a row's handler judges every row it answers
			// itself, so a request it answers without reading what its caller sees - the 304 of a
			// validator the request sent - resolves no viewer and reads no row. A resolve that
			// fails is answered by the first reader of the viewer, which is the handler or the
			// answer hold, each of which writes it (viewerCell). The caller is looked up here, as
			// every other arm looks it up, and a lookup that fails is refused before the handler:
			// the lookup is the caller a layer outside already decided (resolvedCallerKey), or is
			// decided here for the handler's own lookup to read, so it adds no statement to a 304.
			return func(w http.ResponseWriter, r *http.Request) {
				if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
					r = s.withResolvedCaller(r)
				}
				if _, _, err := s.optionalActor(r); err != nil {
					s.writeAuthenticationError(w, r, err)
					return
				}
				next(w, s.promiseViewer(r))
			}
		}
		// Resolved here, ahead of the handler, which may first read the viewer inside a
		// transaction it holds, where no resolve may take a connection of its own
		// (viewerOnFirstRead).
		return func(w http.ResponseWriter, r *http.Request) {
			r, _, _, err := s.requestViewer(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			next(w, r)
		}
	case sightUntilPrivate:
		return s.holdUntilPrivate(name, s.requestViewer, s.writeAuthenticationError, next)
	case sightOpenOnly:
		return func(w http.ResponseWriter, r *http.Request) {
			r, viewer, resolved, err := s.requestViewer(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			if resolved && viewer.Restricted {
				writeError(w, r, apicode.RestrictedMember, name+" is served to no restricted member")
				return
			}
			next(w, r)
		}
	case sightPath:
		read, addressed := s.sightOf(route.ProjectOf)
		if !addressed {
			// register refuses such a table (sightClassRefusals); a route built by hand is
			// refused here all the same, so nothing reaches a handler unjudged.
			return func(w http.ResponseWriter, r *http.Request) {
				s.writeHandlerError(w, r, fmt.Errorf("%s is classed %s and its path names no row", name, sightPath))
			}
		}
		notFound, noun := sightNotFound(route)
		bearerOnly := route.Auth == authBearer
		projectWrite := route.Method != http.MethodGet && route.Scope == scopeProject
		return func(w http.ResponseWriter, r *http.Request) {
			if presented, _ := s.credentialOf(r); bearerOnly && presented == credentialSignIn {
				// The route refuses a browser whatever row its path names, so the gate answers
				// it no row's sight: a refusal of its own would tell a hidden row from a missing
				// one.
				next(w, r)
				return
			}
			r, viewer, resolved, err := s.requestViewer(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			if !resolved || viewerSeesEveryRow(viewer) {
				next(w, r)
				return
			}
			found, sees, err := read(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r, viewer)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !found || !sees {
				// A row the caller does not see and a row nobody holds, under any spelling of
				// its value the database does not read as a row the caller sees, get one answer:
				// to a project-scoped credential's write, the project check's own refusal of a
				// row nobody holds (withinProjectScope), and to every other caller the 404.
				if projectWrite {
					if covers, scoped := s.callerProject(r); scoped {
						s.writeHandlerError(w, r, outsideProjectScopeError(covers))
						return
					}
				}
				writeError(w, r, notFound, noun+" not found")
				return
			}
			next(w, r)
		}
	}
	return next
}

// holdUntilPrivate admits every caller of a sightUntilPrivate route but a restricted member, whom
// it answers 403 RESTRICTED_MEMBER naming what, the route. A full member is admitted whatever is
// private, since no statement holds these rows to a viewer yet and a gate that refused a full
// member here would refuse a caller production serves. What the route answers once admitted is its
// own: a read of it that holds a row to its caller still holds it. viewerOf reads the caller's
// viewer: requestViewer for a route of the table and the live socket, browserViewer for the
// document socket, which admits its browser credential alone. A caller viewerOf could not read is
// refused with refuse and reaches nothing behind. The two sockets stand behind it (register),
// since what they relay is held to no viewer yet.
func (s *server) holdUntilPrivate(what string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := viewerOf(r)
		if err != nil {
			refuse(w, r, err)
			return
		}
		if resolved && viewer.Restricted {
			writeError(w, r, apicode.RestrictedMember, what+" does not yet hold what it answers to the projects its caller sees, "+
				"so it answers no restricted member")
			return
		}
		next(w, r)
	}
}

// browserViewer is what the person r's browser credential signs in sees at a browser: the sign-in
// cookie, or the upgrade's IAP assertion, and nothing else r carries, which is the one credential
// the document socket admits (signInStillResolves). A sign-in it cannot read, or that names nobody,
// is a signInFailure, which the document socket refuses as its service refuses a sign-in that does
// not resolve (refuseDocumentSocket). resolved is false for a server with no Identity or no store.
func (s *server) browserViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if s.deps.Identity == nil || s.deps.Store == nil {
		return r, model.Viewer{}, false, nil
	}
	login, err := s.deps.Identity.Login(r)
	if err != nil {
		return r, model.Viewer{}, false, signInFailure{err: err}
	}
	viewer, err := access.Resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, model.BrowserActor(login))
	if err != nil {
		return r, model.Viewer{}, false, err
	}
	return r, viewer, true, nil
}

// signInFailure is browserViewer's failure to read a request's sign-in.
type signInFailure struct{ err error }

func (f signInFailure) Error() string { return f.err.Error() }
func (f signInFailure) Unwrap() error { return f.err }

// refuseDocumentSocket refuses a document socket's request its gate could not read: a sign-in it
// could not read (signInFailure) as the document service refuses a sign-in that does not resolve
// (documentSocket.RefuseSignIn: 401, or 503 where the issuer could not be asked), and any other
// failure as the API refuses it.
func (s *server) refuseDocumentSocket(socket documentSocket) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		if failed := (signInFailure{}); errors.As(err, &failed) {
			socket.RefuseSignIn(w, failed.err)
			return
		}
		s.writeHandlerError(w, r, err)
	}
}

// sightResolver reads the row a request's path names and whether viewer sees it: found is false
// for a row nobody holds and for a path value Postgres reads as no id.
type sightResolver func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (found, sees bool, err error)

// The statements sightOf runs (sightStatements), one for each kind of row a path names: each reads
// the one row its path value ($1) names and answers whether the viewer bound at $2 sees it, by the
// access package's clause of that kind of row. Each is a name of its own so the module's static
// guards read its text (literalText), as they read every statement a keyed path sends.
var (
	// An issue, by its project (IssueProjectClause).
	sightIssueStatement = `select ` + access.IssueProjectClause("i.key", "$2") + ` from issues i where i.key = $1`
	// A project (ProjectClause), its key trimmed as the Legion routes trim the key they read
	// (legionProject), so no spelling a handler reads as a project the caller sees is refused, and
	// none reads a hidden one.
	sightProjectStatement = `select ` + access.ProjectClause("p.key", "$2") + ` from projects p where p.key = btrim($1, E' \t\n\r\f\v')`
	// A document or a conversation's file (DocumentClause).
	sightArtifactStatement = `select ` + access.DocumentClause("a", "$2") + ` from artifacts a where a.id = $1`
	// An ask by its issue or its document, or by the conversation of the file it is on
	// (ItemOwnerClause).
	sightAskStatement = `select ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + ` from asks a where a.id = $1`
	// A comment, as an ask is.
	sightCommentStatement = `select ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + ` from comments c where c.id = $1`
	// A message on an issue by its project, and a direct message by its parties (MessageClause).
	sightMessageStatement = `select ` + access.MessageClause("m", "$2") + ` from messages m where m.id = $1`
	// The session whose conversation the path writes into, by the rule that reads that
	// conversation's files (access.PartyClause over the session, as DocumentClause binds it:
	// SessionClause and the content rule, SessionContentClause), since an upload answers the file
	// it writes over; no row is read, so the answer is the clause's alone, and a session id nobody
	// has used passes no viewer but its own session's.
	sightSessionStatement = `select ` + access.PartyClause(`array['session:' || $1::text]`, "$2")
	// A check result, by its issue's project and by the project of the issue its check belongs
	// to, since a retraction is appended there.
	sightResultStatement = `select ` + access.IssueProjectClause("c.issue_key", "$2") +
		` and (c.check_issue_key is null or ` + access.IssueProjectClause("c.check_issue_key", "$2") + `)
			from check_results c where c.id = $1`
)

// sightStatements is each kind of row a path names (sightRow), with the statement sightOf runs to
// read it.
var sightStatements = map[projectPath]sightRow{
	projectPathIssue:    {value: "key", code: apicode.IssueNotFound, noun: "issue", statement: sightIssueStatement},
	projectPathProject:  {value: "key", code: apicode.ProjectNotFound, noun: "project", statement: sightProjectStatement},
	projectPathArtifact: {value: "id", kind: "artifact", code: apicode.ArtifactNotFound, noun: "document", statement: sightArtifactStatement},
	projectPathAsk:      {value: "id", kind: "ask", code: apicode.NotFound, noun: "ask", statement: sightAskStatement},
	projectPathComment:  {value: "id", kind: "comment", code: apicode.CommentNotFound, noun: "comment", statement: sightCommentStatement},
	projectPathMessage:  {value: "id", kind: "message", code: apicode.MessageNotFound, noun: "message", statement: sightMessageStatement},
	projectPathSession:  {value: "session_id", code: apicode.NotFound, noun: "session", statement: sightSessionStatement},
	projectPathResult:   {value: "id", code: apicode.ResultNotFound, noun: "result", statement: sightResultStatement},
}

// sightRow is one kind of row a path names: the path value that names it, the kind the prefix
// layer resolves an id of it as (idRoute.Kind; empty for a row addressed by key, or of a kind the
// layer does not resolve), the 404 a route answers for one nobody holds where its ID names none,
// the noun that 404 names it by, and the statement that reads it (sightStatements).
type sightRow struct {
	value, kind string
	code        apicode.Code
	noun        string
	statement   string
}

// sightNotFound is the 404 the gate answers, for a caller that does not see every row, a sightPath
// route's row the caller does not see and a row nobody holds alike, and the noun its message names
// the row by: the code the route's ID states for an {id} it does not hold where its path's row is
// that id's (idRoute.NotFound), and otherwise the code of a missing row of that kind, which is the
// code the route answers for one (TestAHiddenRowAnswersTheCodeOfAMissingOne).
func sightNotFound(route apiRoute) (apicode.Code, string) {
	row, held := sightStatements[route.ProjectOf]
	if !held {
		return apicode.NotFound, "row"
	}
	if ids := route.IDs; ids != nil && row.kind != "" && ids.Kind == row.kind && !ids.NotFound.IsZero() {
		return ids.NotFound, row.noun
	}
	return row.code, row.noun
}

// sightOf is the resolver of the row a route's path names (ProjectOf), and whether that path names
// one at all.
func (s *server) sightOf(of projectPath) (sightResolver, bool) {
	read, held := sightStatements[of]
	if !held {
		return nil, false
	}
	return func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
		var sees bool
		if err := q.QueryRow(ctx, read.statement, r.PathValue(read.value), access.VisibilityArgument(viewer)).Scan(&sees); err != nil {
			if unaddressed(err) {
				return false, false, nil
			}
			return false, false, fmt.Errorf("read whether the caller sees what %s names: %w", r.URL.Path, err)
		}
		return true, sees, nil
	}, true
}

// sightClassRefusals names, in the table's order, every route whose sight class the gate cannot
// hold: a route that states none; a sightPath route whose path names no row; a route that answers
// a caller with no credential (authPublic) stating any class but sightDeployment, since such a
// caller sees no project; a project's write (scopeProject) stating any class but sightPath, the one
// that holds the row its path names to its caller (sightUntilPrivate admits every full member, so
// it holds no row); and a route whose path names a project's row stating sightOwn or
// sightDeployment, which read no such row. register refuses to mount a table this names anything
// for.
func sightClassRefusals(routes []apiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := sightStatements[route.ProjectOf]
		switch {
		case route.Sight == sightUnset:
			refused = append(refused, name+": no sight class (its declaration's Sight)")
		case route.Sight == sightPath && !addressed:
			refused = append(refused, name+": classed sightPath, and its path names no row whose sight is read (ProjectOf)")
		case route.Auth == authPublic && route.Sight != sightDeployment:
			refused = append(refused, name+": a public route answers a caller with no credential, which sees no project's row, and states "+
				route.Sight.String()+", where sightDeployment is the one class it may state")
		case route.Method != http.MethodGet && route.Scope == scopeProject && route.Sight != sightPath:
			refused = append(refused, name+": a project's write states "+route.Sight.String()+
				", which does not hold the row its path names to its caller (sightPath)")
		case addressed && (route.Sight == sightOwn || route.Sight == sightDeployment):
			refused = append(refused, name+": its path names a project's row, which no "+route.Sight.String()+" route reads")
		case addressed && (route.Sight == sightOpenOnly || route.Sight == sightFiltered):
			refused = append(refused, name+": its path names a row, which "+route.Sight.String()+
				" serves without reading whether its caller sees that row (sightPath)")
		}
	}
	return refused
}
