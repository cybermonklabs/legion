package refs

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	listedTexts = `(select $1::text[])::text[]`
	listedUUIDs = `(select $1::uuid[])::uuid[]`
)

func withQueries(queries ...string) string {
	queries = slices.DeleteFunc(queries, func(query string) bool { return query == "" })
	if len(queries) == 0 {
		return ""
	}
	return `with ` + strings.Join(queries, `,
		`) + `
		`
}

func itemIDs(ids []string) []string {
	for at, id := range ids {
		if spelled, ok := canonicalUUID(id); ok && spelled == id {
			continue
		}
		canonical := append(make([]string, 0, len(ids)-1), ids[:at]...)
		for _, rest := range ids[at+1:] {
			if spelled, ok := canonicalUUID(rest); ok && spelled == rest {
				canonical = append(canonical, rest)
			}
		}
		return canonical
	}
	return ids
}

var _ = declareNodeKind(graphstore.KindPerson, resolvedKind(loadStoreNodes).withAccess(personSourceReadable))
var _ = declareNodeKind(graphstore.KindSession, resolvedKind(loadStoreNodes).withAccess(sessionSourceReadable))
var _ = declareNodeKind(graphstore.KindRole, resolvedKind(loadStoreNodes).withAccess(roleSourceReadable))
var _ = declareNodeKind(graphstore.KindPage, resolvedKind(loadStoreNodes).withAccess(pageSourceReadable))

// loadStoreNodes resolves the kinds the node and tuple store holds itself: a person, a session,
// a role and a role's or a session's page (graphstore). Each is read from graph_nodes, and one
// the store has no row for, or holds gone, is absent from the answer, as every other loader leaves
// out a node that does not exist: a session Dispatch has recorded nothing of is no node of the
// graph, and the edges at it are omitted until a write records it. A node at any other state is
// present, and answers the state and the visibility its own row holds. None of the four carries a
// dispatch:// address or belongs to a node here: what a session is part of is a tuple, which the
// reads that show one follow for themselves.
func loadStoreNodes(read *nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	args := []any{kind, ids, graphstore.StateGone, VisibilityArg(read.who)}
	readable, err := heldAccess(&args, read.who, kind, "graph_nodes.id", false)
	if err != nil {
		return err
	}
	load := read.queue(kind, `
		select id, made_by, made_at, state, visibility from graph_nodes
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleRow("graph_nodes", "$4")+readable, args, func(row pgx.CollectableRow) error {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		if err := row.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility); err != nil {
			return fmt.Errorf("scan %s node: %w", kind, err)
		}
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{kind, node.ID}] = resolvedNode{GraphNode: node}
		return nil
	})
	load.identity = rowIdentity{columns: `node_id`, node: `node_id, '` + kind + `', node_id, ''`}
	return nil
}

var _ = declareNodeKind("issue", resolvedKind(loadIssueNodes).withAccess(issueSourceReadable).withCountTest(referencedByIssueTest))

// IssueNodesTag follows the select that opens the statement loadIssueNodes sends, as EdgesTag
// follows readEdgeRows' select, so that the query text pg_stat_statements and pg_stat_activity
// show, and a trace of a request's statements, name the load of an issue's node apart from every
// other read of the issues table, a read of an issue's row alone (ReferencedByIssueReadable) among
// them.
const IssueNodesTag = "/* refs.IssueNodes */"

// loadIssueNodes resolves issue nodes. An issue is made by its creator; its last change is the
// latest event that wrote its own fields (issue.created, issue.updated, issue.closed: a claim, a
// deploy notice or a comment is no change of it), by that event's actor. It belongs to its parent
// issue, which has no versions. Its status is read in the same statement, for TargetNames.
func loadIssueNodes(read *nodeRead, _ string, _ bool, keys []string, nodes map[[2]string]resolvedNode) error {
	storedWith, storedJoin, storedColumns, seen := visibleStoredRows("issue", "i.key", "$1::text[]", "$2")
	args := []any{keys, VisibilityArg(read.who)}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	statement := withQueries(storedWith) + issueNodesSQL(`select `+IssueNodesTag, storedJoin, storedColumns, `i.key = any(`+listedTexts+`) and `+seen, viewer)
	load := read.queue("issue", statement, args, func(row pgx.CollectableRow) error {
		var issue issueNodeRow
		if err := row.Scan(issue.targets()...); err != nil {
			return fmt.Errorf("scan issue node: %w", err)
		}
		node, err := issue.node()
		if err != nil {
			return err
		}
		nodes[[2]string{"issue", node.ID}] = node
		return nil
	})
	load.identity = rowIs("issue", `node_id, node_project`)
	return nil
}

func issueNodesSQL(selecting, storedJoin, storedColumns, where string, viewer func() string) string {
	readable, parent := "", "i.parent_key"
	if viewer != nil {
		readable = ` and ` + access.ProjectClause("i.project_key", viewer())
		parent = `case when ` + access.ProjectClause(access.KeyProjectSQL("i.parent_key"), viewer()) + ` then i.parent_key end`
	}
	return `
		` + selecting + ` i.key, i.project_key, i.title, i.status, i.created_by, i.created_at, ` + parent + `, change.actor, change.created_at,
		       ` + storedColumns + `
		from issues i
		left join lateral (
			select e.actor, e.created_at from events e
			where e.issue_key = i.key and e.type = any('{issue.created,issue.updated,issue.closed}')
			order by e.seq desc limit 1
		) change on true
		` + storedJoin + `
		where ` + where + readable
}

type issueNodeRow struct {
	key, project, title, status, parentKey *string
	createdBy, changedBy                   []byte
	createdAt, changedAt                   *time.Time
	stored                                 StoredNode
}

func (r *issueNodeRow) targets() []any {
	return []any{&r.key, &r.project, &r.title, &r.status, &r.createdBy, &r.createdAt, &r.parentKey, &r.changedBy, &r.changedAt, &r.stored.State, &r.stored.Visibility}
}

func (r *issueNodeRow) node() (resolvedNode, error) {
	node := model.GraphNode{Kind: "issue", ID: *r.key, IssueKey: r.key, Project: *r.project, Ref: "dispatch://" + *r.key, Parent: issueParent(r.parentKey)}
	if err := setMadeAndChanged(&node, r.createdBy, *r.createdAt, r.changedBy, r.changedAt, storedActor); err != nil {
		return resolvedNode{}, err
	}
	setStored(&node, r.stored)
	return resolvedNode{GraphNode: node, text: *r.title, status: *r.status}, nil
}

var _ = declareNodeKind("artifact", resolvedKind(loadArtifactNodes).withAccess(artifactSourceReadable).withCountTest(referencedByArtifactTest))

// loadArtifactNodes resolves artifact nodes. An artifact is made by its creator; its last change
// is its latest version, by that version's authors. It belongs to its issue, else to the session
// whose conversation owns it, else (a project document) to no node. A document its delete marked
// still resolves, as a deleted post does, carrying the row's mark (DeletedAt, DeletedBy): every
// reference to it and from it stays, and the mark is what tells a reader why its text is not
// shown. Its name is still the words it is named by, which the delete keeps.
//
// The address of a retired document of an issue (artifact_retirements, docs.RetireDocument),
// `dispatch://KEY/artifact/<slug>` read by its ref_key, resolves to the issue KEY, whose node it
// answers in the document's place, while the document is not deleted: the document plays no part
// in its issue any more, and a citation of it stays valid and reaches what took its place, the
// issue and its reads. Until its restore, a deleted retired document keeps its own address and
// its deleted mark.
// The document read by its uuid is the document still, so its versions, its blocks
// and its own edges stay readable. Whether a document is retired, and its deleted mark, are each
// read through a lateral join that its limit keeps the planner from flattening, so that each
// document probes artifact_retirements and artifact_deletions by their primary keys, where an
// exists in the select list, like a flattened join, is hashed over the whole table once the
// planner expects enough documents.
//
// One artifact is bound as itself, as one block is (blockNodesAddressed): that is what every read
// of one node asks for - the document a block's address names, read before the block - and an
// equality on an index each of whose values is one row's (artifacts_ref_key_key for a ref_key,
// artifacts_id_text for a uuid) is a plan Postgres builds the same whether or not it knows the
// value, so it keeps one plan for the statement. Bound as an array of one, the plan made for the
// value in hand, which reads one element, was costed below the generic plan, which reads an array
// of unknown length as one of ten, so the read of one document was planned again on every
// execution: 0.5 to 1.0 ms of planning against 0.2 ms to run, over the read-cost corpus (check
// c-read-cost).
func loadArtifactNodes(read *nodeRead, _ string, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error {
	column := `a.id::text`
	if byRefKey {
		column = `a.ref_key`
	}
	predicate, listed, addressed := column+` = any(`+listedTexts+`)`, `$1::text[]`, any(ids)
	if len(ids) == 1 {
		predicate, listed, addressed = column+` = $1`, `array[$1::text]`, ids[0]
	}
	if !byRefKey {
		listed = `array(select a.ref_key from artifacts a where ` + predicate + `)`
	}
	storedWith, storedJoin, storedColumns, seen := visibleStoredRows("artifact", "a.ref_key", listed, "$2")
	args := []any{addressed, VisibilityArg(read.who)}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := documentAccess("a", viewer)
	retiredColumns, retiredJoin := "", ""
	if byRefKey {
		retiredKeys := `array(select a.issue_key from artifacts a where ` + predicate + ` and exists (select 1 from artifact_retirements r where r.artifact_id = a.id offset 0))`
		issueWith, issueJoin, issueColumns, issueSeen := visibleStoredRows("issue", "i.key", retiredKeys, "$2")
		retiredColumns = `, retired_issue.*`
		retiredJoin = `
		left join lateral (` + withQueries(issueWith) +
			issueNodesSQL(`select`, issueJoin, issueColumns, `i.key = a.issue_key and retirement.retired and deletion.deleted_at is null and `+issueSeen, viewer) + `
			limit 1
		) retired_issue on true`
	}
	load := read.queue("artifact", withQueries(storedWith)+`
		select a.id::text, a.ref_key, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.name, a.kind, a.is_primary,
		       a.created_by, a.created_at, latest.authors, latest.created_at, deletion.deleted_at, deletion.deleted_by, `+storedColumns+`, retirement.retired is not null`+retiredColumns+`
		from artifacts a
		left join lateral (
			select v.authors, v.created_at from artifact_versions v
			where v.artifact_id = a.id order by v.number desc limit 1
		) latest on true
		left join lateral (
			select true as retired from artifact_retirements r where r.artifact_id = a.id limit 1
		) retirement on true
		left join lateral (
			select d.deleted_at, d.deleted_by from artifact_deletions d where d.artifact_id = a.id limit 1
		) deletion on true`+retiredJoin+`
		`+storedJoin+`
		where `+predicate+` and `+seen+readable, args, func(row pgx.CollectableRow) error {
		var id, refKey, project, slug, name, kind string
		var issueKey, session *string
		var primary, retired bool
		var createdBy, authors, deletedBy []byte
		var createdAt time.Time
		var versionAt, deletedAt *time.Time
		var stored StoredNode
		var issue issueNodeRow
		targets := []any{&id, &refKey, &issueKey, &project, &session, &slug, &name, &kind, &primary, &createdBy, &createdAt, &authors, &versionAt, &deletedAt, &deletedBy, &stored.State, &stored.Visibility, &retired}
		if byRefKey {
			targets = append(targets, issue.targets()...)
		}
		if err := row.Scan(targets...); err != nil {
			return fmt.Errorf("scan artifact node: %w", err)
		}
		lookup := id
		if byRefKey {
			lookup = refKey
		}
		if byRefKey && retired && deletedAt == nil && issueKey != nil {
			if issue.key == nil {
				return nil
			}
			node, err := issue.node()
			if err != nil {
				return err
			}
			nodes[[2]string{"artifact", lookup}] = node
			return nil
		}
		node := model.GraphNode{Kind: "artifact", ID: id, IssueKey: issueKey, Project: project, Ref: ArtifactRef(issueKey, project, session, slug, kind, primary),
			NamedDocument: documentParentNamed(id)}
		if err := setMadeAndChanged(&node, createdBy, createdAt, authors, versionAt, storedActors); err != nil {
			return err
		}
		var err error
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("decode the deleted mark of document %s: %w", id, err)
		}
		setStored(&node, stored)
		switch {
		case issueKey != nil:
			node.Parent = issueParent(issueKey)
		case session != nil:
			node.Parent = &model.NodeParent{Kind: "session", ID: *session, NamedDocument: noParentDocument()}
		}
		nodes[[2]string{"artifact", lookup}] = resolvedNode{GraphNode: node, text: name, refKey: refKey}
		return nil
	})
	if byRefKey {
		load.identity = artifactRowIdentity
	}
	return nil
}

var artifactRowIdentity = func() rowIdentity {
	const retired = `case when retired and deleted_at is null and issue_key is not null then `
	return rowIdentity{
		columns: `artifact_id, ref_key, issue_key, node_project, _, _, _, _, _, _, _, _, _, deleted_at, _, _, _, retired, retired_issue, retired_project`,
		node: `ref_key, ` + retired + `'issue' else 'artifact' end, ` + retired + `retired_issue else artifact_id end, ` +
			retired + `coalesce(retired_project, '') else node_project end`,
	}
}()

var _ = declareNodeKind("block", resolvedKind(loadBlockNodes).withAccess(blockSourceReadable).withCountTest(referencedByBlockTest))

// loadBlockNodes resolves block nodes, addressed '<document ref_key>#<block id>', from the
// current blocks of their documents' latest indexed versions. A block no current version holds
// has no row and resolves to nothing, so every edge at it is omitted until a version holds its
// id again; so does every block of a document an earlier build's delete marked, whose block rows
// stay. A block is made by the authors of the version
// that first held it, when Dispatch knows that version (blockFirstVersion); its last change is its
// changed version, by that version's authors. It belongs to its document at its changed version.
// Its text_sha256 is read with its stored excerpt, which its document's index wrote beside it
// (resolvedNode.textSum).
//
// Its predicate and its stored state and visibility are read in one probe of its `graph_nodes`
// row rather than two (visibleStoredKind), since a read of a document's every block, or of the
// 5,000 blocks a list of links points from, answers thousands of them at once.
//
// A block is no row where its document is one who may not read (nodeKind.access), tested on the
// document's row the lateral join reads anyway.
//
// Its joins to artifacts and artifact_versions are lateral probes by key (nodeLoader).
func loadBlockNodes(read *nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	held, args, ownPlan := blockNodesAddressed(ids, read.who)
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := documentAccess("a", viewer)
	storedJoin, storedColumns, seen := visibleStoredKind("block", "d.node_id", "$2")
	load := read.queue("block", `
		select d.node_id, d.block_id, d.excerpt, d.text_sha256, d.changed_version, d.changed_at, changed.authors,
		       `+documentColumns("a")+`, `+blockFirstColumns("first")+`, `+storedColumns+`
		from document_blocks d
		cross join lateral (
			select a.id, a.issue_key, a.project_key, a.session_id, a.slug, a.kind, a.is_primary
			from artifacts a where a.id = d.artifact_id`+readable+`
				and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = a.id and deletion.deleted_at is not null)
			limit 1
		) a
		left join lateral (
			select changed.authors from artifact_versions changed
			where changed.artifact_id = d.artifact_id and changed.number = d.changed_version limit 1
		) changed on true
		`+blockFirstVersion("first", "d.artifact_id", "d.block_id")+`
		`+storedJoin+`
		where `+held+` and `+seen, args, func(row pgx.CollectableRow) error {
		var nodeID, blockID, excerpt, textSum string
		var changedVersion int
		var changedAt time.Time
		var changedBy []byte
		var document documentParent
		var first blockFirst
		var stored StoredNode
		targets := append([]any{&nodeID, &blockID, &excerpt, &textSum, &changedVersion, &changedAt, &changedBy}, document.targets()...)
		if err := row.Scan(append(append(targets, first.targets()...), &stored.State, &stored.Visibility)...); err != nil {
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
		return nil
	})
	load.ownPlan = ownPlan
	load.identity = rowIs("block", `node_id, _, _, _, _, _, _, _, _, node_project`)
	return nil
}

// blockNodesAddressed is how loadBlockNodes names the blocks it reads, and the arguments that
// go with it: the node ids bound as $1, the acting credential as $2, and for two or more ids the
// documents they name as $3; and whether the read is planned for its values each time
// (nodeLoad.ownPlan).
//
// One block is bound as itself. That is what every read of one node asks for - the node a
// `dispatch://...#b-...` address names, and the far end of a chain step's one edge - and a
// single equality on the hash index over document_blocks.node_id is a plan the planner builds
// the same way whether or not it knows the value, so Postgres keeps one plan for the statement
// and the read stops paying to plan it again: measured on this pod over the read-cost corpus,
// 2.5 ms a call against 0.2 ms once the plan is the connection's.
//
// More than blockNodesKeptPlan arrive as an array, in a statement planned with its values each
// time. An array tells a generic plan nothing about its length,
// so that plan reads it as an unknown-length scalar-array operation rather than a constant it can
// hash: measured on this pod over a document of 8,001 blocks, 460 ms against 90 ms with the
// values in hand. They are also held to the documents they name (blockDocuments), which every
// one of them is a block of: PlanBlocks writes a row's node_id as the ref_key of the row's own
// document, '#' and its block id (blockNodeAddress), nothing rewrites it, and no ref_key changes
// once written. That narrows nothing, and it is there for the plan: it lets Postgres read a
// document's own rows by the primary key, which it does where the ids are thousands of blocks of
// a few documents, and keep the node_id index where they are few. Held to node_id alone, the
// 5,001 blocks of a list of links were read by scanning the whole table rather than its index,
// once the block predicate no longer sat on that scan to deter it (loadBlockNodes): 98 ms
// against 75 ms over the read-cost corpus (check c-read-cost). The documents are an array the
// read computes once (`artifact_id = any(array(...))`), and not a semi-join, whose selectivity the
// planner multiplies into the ids' own as if the two were unrelated: it then reckoned 36 of 640
// blocks of two documents, and scanned the whole table for them where the node_id index reads
// them. Measured on a copy of a dispatch:local database grown to the read-cost corpus (63,560
// blocks), 640 blocks of two documents read in 32 to 39 ms under the semi-join and 14 to 15 ms
// under the array, as the base build's read of node_id alone reads them (14 to 17 ms), and 5,000
// blocks of one document still read by the primary key under either.
//
// Two to blockNodesKeptPlan arrive as the same two arrays, each compared as a value Postgres reads
// once, before the read - `(select $1::text[])::text[]`, the cast making it the array itself
// rather than a subquery whose rows `any` would read - so the plan made for the ids in hand is the
// plan made for any of them, Postgres keeps it from the sixth execution on, and the read stops
// paying to plan it again. That plan reads the ids through the node_id index, as the plan made with
// the values does for so few: the far ends of the edges into one node, the 7 blocks citing a node
// of the read-cost corpus, are read in 0.4 ms against 2.3 ms planned each time.
func blockNodesAddressed(ids []string, who model.Actor) (held string, args []any, ownPlan bool) {
	switch {
	case len(ids) == 1:
		return `d.node_id = $1`, []any{ids[0], VisibilityArg(who)}, false
	case len(ids) <= blockNodesKeptPlan:
		return blockNodesKeptPlanPredicate, []any{ids, VisibilityArg(who), blockDocuments(ids)}, false
	}
	return blockNodesDescribedPredicate, []any{ids, VisibilityArg(who), blockDocuments(ids)}, true
}

// blockNodesByIDs is the predicate of a read of two or more blocks: the ids, $1, held to the
// documents they name, $3 (blockDocuments), as one array of their uuids the read computes once.
// blockNodesKeptPlanPredicate reads each array as a value Postgres reads once, before the read;
// blockNodesDescribedPredicate binds them as they are.
const blockNodesByIDs = `d.node_id = any(%[1]s) and d.artifact_id = any(array(select named.id from artifacts named where named.ref_key = any(%[2]s)))`

var (
	blockNodesKeptPlanPredicate  = fmt.Sprintf(blockNodesByIDs, `(select $1::text[])::text[]`, `(select $3::text[])::text[]`)
	blockNodesDescribedPredicate = fmt.Sprintf(blockNodesByIDs, `$1`, `$3`)
)

// blockNodesKeptPlan is the most blocks loadBlockNodes reads under one plan Postgres keeps rather
// than one it makes for the values in hand (blockNodesAddressed). Measured on this pod over the
// read-cost corpus, the kept plan read 2, 20 and 50 blocks in 0.3, 0.7 and 2.4 ms against 1.7, 4.6
// and 6.0 ms planned each time, and the two met at 100: 5.9 ms against 5.6.
const blockNodesKeptPlan = 100

// blockDocuments is the ref_key of the document each block node id of ids names, each once: the
// part of the id before its first '#', since a ref_key holds none.
func blockDocuments(ids []string) []string {
	held := make(map[string]struct{}, 2)
	documents := make([]string, 0, 2)
	for _, id := range ids {
		document, _, _ := strings.Cut(id, "#")
		if _, named := held[document]; named {
			continue
		}
		held[document] = struct{}{}
		documents = append(documents, document)
	}
	return documents
}

// anchorVersion is the version an item's anchor (alias.anchor) names, null when it names none a
// version number can be: the anchor is written by the server, and the read never fails on it.
func anchorVersion(alias string) string {
	return `case when ` + alias + `.anchor->>'version' ~ '^[1-9][0-9]{0,8}$' then (` + alias + `.anchor->>'version')::int end`
}

var _ = declareNodeKind("ask", resolvedKind(loadAskNodes).withAccess(itemSourceReadable(ItemAsk)).withCountTest(referencedByItemTest(ItemAsk)))

// loadAskNodes resolves ask nodes. An ask is made by its author. Its last change is its own edit
// (edited_at: its wording, a block ask's settlement, an approval request's version move), by the
// editor the latest ask.edited event names; an answer or a resolution is no change of it. It
// belongs to the document it is written on: the one its anchor names, when the anchor's
// artifact_id casts to a uuid, at the anchored version; a block ask's document, at the version
// that first held its block when Dispatch knows it (blockFirstVersion); an approval request's
// document, at the version it named when it opened (written_version); the document that owns it,
// at the version current when it was written (written_version). An ask written on no document
// belongs to its issue.
//
// An artifact_id that casts to no uuid names no document, so such an anchor falls through to the
// branch below - the ask's block document, at that branch's version - exactly as an anchor
// carrying no artifact_id at all does, and as both search arms link the same ask. The version and
// the document therefore always come from one branch.
//
// The edit lookup repeats events_ask_payload_id's type list (migration 0030), so the planner can
// prove the partial index serves it.
//
// An ask a project document owns carries that document's name beside its node
// (projectDocumentName), read from the row that gives its reference the document's slug.
//
// Its joins to issues and artifacts are lateral probes by key (nodeLoader).
func loadAskNodes(read *nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	anchorArtifact := store.CastableUUID(`k.anchor->>'artifact_id'`)
	storedWith, storedJoin, storedColumns, seen := visibleStoredRows("ask", "k.id::text", "$1::uuid[]::text[]", "$2")
	args := []any{itemIDs(ids), VisibilityArg(read.who)}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := itemAccess(ItemAsk, "k", viewer)
	load := read.queue("ask", withQueries(storedWith)+`
		select k.id::text, k.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), k.question,
		       k.author, k.created_at, k.edited_at, edit.edited_by, `+documentColumns("doc")+`,
		       case
		         when `+anchorArtifact+` is not null then `+anchorVersion("k")+`
		         when k.block_artifact_id is not null then case when first.known then first.version end
		         else k.written_version
		       end,
		       `+read.scopes.column(askNodeScope)+`, `+storedColumns+`, coalesce(`+graphstore.ItemMovedToSQL(`'`+graphstore.KindAsk+`'`, "k.id::text")+`, '')
		from asks k
		left join lateral (select i.project_key from issues i where i.key = k.issue_key limit 1) i on true
		left join lateral (select a.project_key, a.slug, a.name from artifacts a where a.id = k.artifact_id limit 1) a on true
		left join lateral (
			select doc.id, doc.issue_key, doc.project_key, doc.session_id, doc.slug, doc.kind, doc.is_primary
			from artifacts doc where doc.id = case
			  when `+anchorArtifact+` is not null then `+anchorArtifact+`
			  when k.block_artifact_id is not null then k.block_artifact_id
			  when k.kind = 'approval' then (k.approval->>'artifact_id')::uuid
			  else k.artifact_id
			end
			limit 1
		) doc on true
		left join lateral (
			select e.payload->'edited_by' as edited_by from events e
			where e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and e.type = 'ask.edited'
			  and e.payload->>'id' = k.id::text
			order by e.id desc limit 1
		) edit on k.edited_at is not null
		`+blockFirstVersion("first", "k.block_artifact_id", "k.block_id")+`
		`+storedJoin+`
		where k.id = any(`+listedUUIDs+`) and `+seen+readable, args, func(row pgx.CollectableRow) error {
		var id, project, slug, name, question, movedTo string
		var issueKey, scope *string
		var author, editedBy []byte
		var createdAt time.Time
		var editedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &question, &author, &createdAt, &editedAt, &editedBy}, document.targets()...)
		if err := row.Scan(append(targets, &version, &scope, &stored.State, &stored.Visibility, &movedTo)...); err != nil {
			return fmt.Errorf("scan ask node: %w", err)
		}
		node := model.GraphNode{Kind: "ask", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("ask", issueKey, project, slug, id), MovedTo: movedTo}
		if err := setMadeAndChanged(&node, author, createdAt, editedBy, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		node.NamedDocument = read.scopes.named(scope)
		node.Parent = issueParent(issueKey)
		if parent := document.parent(); parent != nil {
			node.Parent, node.ParentVersion = parent, version
		}
		nodes[[2]string{"ask", id}] = resolvedNode{GraphNode: node, text: question, documentName: projectDocumentName(issueKey, project, slug, name)}
		return nil
	})
	load.identity = rowIs("ask", `node_id, _, node_project`)
	return nil
}

func listedCommentScopes(scopes nodeScopes) (with, node, parent string) {
	if scopes == noScopes {
		return "", `null::text`, `null::text`
	}
	const columns = `c.id, c.issue_key, c.artifact_id, c.anchor, c.ask_id, c.reply_to, c.replies_to_block`
	with = `scope_sources as materialized (
			with listed as materialized (select ` + columns + ` from comments c where c.id = any(` + listedUUIDs + `))
			select * from listed
			union all
			select ` + columns + ` from comments c where c.id = any(array(
				select l.reply_to from listed l
				where l.reply_to is not null and l.replies_to_block is null
				  and not exists (select 1 from listed held where held.id = l.reply_to)))
		),
		comment_scopes as materialized (
			select jsonb_object_agg(s.id, jsonb_build_array(s.body_scope, s.block_scope)) as rows
			from ` + CommentScopesForRows(`select * from scope_sources`, `array(select r.ask_id from scope_sources r where r.ask_id is not null)`, "$2") + ` s
		)`
	scopesOf := func(id string) string {
		return `((select comment_scopes.rows from comment_scopes) -> ` + id + `::text)`
	}
	return with, scopesOf(`c.id`) + ` ->> 0`, `case
		         when c.replies_to_block is not null then ` + scopesOf(`c.id`) + ` ->> 1
		         when c.reply_to is not null then ` + scopesOf(`c.reply_to`) + ` ->> 0
		         when c.ask_id is not null then ` + ScopeColumn("ask", "c.ask_id", "$2") + `
		       end`
}

var _ = declareNodeKind("comment", resolvedKind(loadCommentNodes).withAccess(itemSourceReadable(ItemComment)).withCountTest(referencedByItemTest(ItemComment)))

func loadCommentNodes(read *nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	storedWith, storedJoin, storedColumns, seen := visibleStoredRows("comment", "c.id::text", "$1::uuid[]::text[]", "$2")
	scopesWith, nodeScope, parentScope := listedCommentScopes(read.scopes)
	args := []any{itemIDs(ids), VisibilityArg(read.who)}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := itemAccess(ItemComment, "c", viewer)
	body := "c.body"
	if viewer != nil {
		body = StatusCommentBodySQL("c.body", "c.author", viewer())
	}
	load := read.queue("comment", withQueries(storedWith, scopesWith)+`
		select c.id::text, c.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), `+itemExcerptWindowSQL(body)+`,
		       c.author, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.reply_to::text, c.replies_to_block, c.ask_id::text, `+documentColumns("doc")+`,
		       case when c.anchor->>'artifact_id' is not null then `+anchorVersion("c")+` else c.written_version end,
		       `+nodeScope+`, `+parentScope+`,
		       `+storedColumns+`, coalesce(`+graphstore.ItemMovedToSQL(`'`+graphstore.KindComment+`'`, "c.id::text")+`, '')
		from comments c
		left join lateral (select i.project_key from issues i where i.key = c.issue_key limit 1) i on true
		left join lateral (select a.project_key, a.slug, a.name from artifacts a where a.id = c.artifact_id limit 1) a on true
		left join lateral (
			select doc.id, doc.issue_key, doc.project_key, doc.session_id, doc.slug, doc.kind, doc.is_primary
			from artifacts doc where doc.id = coalesce((c.anchor->>'artifact_id')::uuid, c.artifact_id) limit 1
		) doc on true
		`+storedJoin+`
		where c.id = any(`+listedUUIDs+`) and `+seen+ItemComment.andOwned("c")+readable, args, func(row pgx.CollectableRow) error {
		var id, project, slug, name, body, movedTo string
		var issueKey, replyTo, replyBlock, askID, scope, scopeOfParent *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &replyTo, &replyBlock, &askID}, document.targets()...)
		if err := row.Scan(append(targets, &version, &scope, &scopeOfParent, &stored.State, &stored.Visibility, &movedTo)...); err != nil {
			return fmt.Errorf("scan comment node: %w", err)
		}
		node := model.GraphNode{Kind: "comment", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("comment", issueKey, project, slug, id), EditedAt: editedAt, MovedTo: movedTo}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		var err error
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("comment node %s: %w", id, err)
		}
		node.NamedDocument = read.scopes.named(scope)
		parentNamed := read.scopes.named(scopeOfParent)
		switch parent := document.parent(); {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, slug, *replyBlock, parentNamed)
		case replyTo != nil:
			node.Parent = itemParentNamed("comment", issueKey, project, slug, *replyTo, parentNamed)
		case askID != nil:
			node.Parent = itemParentNamed("ask", issueKey, project, slug, *askID, parentNamed)
		case parent != nil:
			node.Parent, node.ParentVersion = parent, version
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"comment", id}] = resolvedNode{GraphNode: node, text: body, documentName: projectDocumentName(issueKey, project, slug, name)}
		return nil
	})
	load.identity = rowIs("comment", `node_id, _, node_project`)
	return nil
}

var _ = declareNodeKind("message", resolvedKind(loadMessageNodes).withAccess(itemSourceReadable(ItemMessage)).withCountTest(referencedByItemTest(ItemMessage)))

func loadMessageNodes(read *nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	storedWith, storedJoin, storedColumns, seen := visibleStoredRows("message", "m.id::text", "$1::uuid[]::text[]", "$2")
	args := []any{itemIDs(ids), VisibilityArg(read.who)}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := itemAccess(ItemMessage, "m", viewer)
	load := read.queue("message", withQueries(storedWith)+`
		select m.id::text, m.issue_key, coalesce(i.project_key, ''), `+itemExcerptWindowSQL("m.body")+`, m.author, m.created_at, m.edited_at,
		       m.deleted_at, m.deleted_by, m.in_reply_to::text, m.replies_to_block,
		       `+read.scopes.column(messageNodeScope)+`, `+read.scopes.column(messageParentScope)+`, `+storedColumns+`
		from messages m
		left join lateral (select i.project_key from issues i where i.key = m.issue_key limit 1) i on true
		`+storedJoin+`
		where m.id = any(`+listedUUIDs+`) and `+seen+readable, args, func(row pgx.CollectableRow) error {
		var id, project, body string
		var issueKey, inReplyTo, replyBlock, scope, parentScope *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var stored StoredNode
		if err := row.Scan(&id, &issueKey, &project, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &inReplyTo, &replyBlock,
			&scope, &parentScope, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan message node: %w", err)
		}
		node := model.GraphNode{Kind: "message", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("message", issueKey, project, "", id), EditedAt: editedAt}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		var err error
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("message node %s: %w", id, err)
		}
		node.NamedDocument = read.scopes.named(scope)
		parentNamed := read.scopes.named(parentScope)
		switch {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, "", *replyBlock, parentNamed)
		case inReplyTo != nil:
			node.Parent = itemParentNamed("message", issueKey, project, "", *inReplyTo, parentNamed)
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"message", id}] = resolvedNode{GraphNode: node, text: body}
		return nil
	})
	load.identity = rowIs("message", `node_id, _, node_project`)
	return nil
}

var _ = declareNodeKind("component", resolvedKind(loadComponentNodes).withAccess(componentSourceReadable))

// loadComponentNodes resolves component nodes addressed '<project>/<id>' from the current
// model. A component a re-import retired resolves to nothing, so edges at it are omitted like
// any edge whose other end no longer exists. Dispatch does not import who made or changed a
// component; component_facts records when, and a component with no row there, or one whose
// times were never recorded, has none. A component belongs to its parent component while the
// model holds it.
func loadComponentNodes(read *nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	storedJoin, storedColumns := storedNode("component", "c.project_key || '/' || c.id")
	args := []any{ids, VisibilityArg(read.who)}
	readable, err := heldAccess(&args, read.who, "component", "c.project_key || '/' || c.id", false)
	if err != nil {
		return err
	}
	load := read.queue("component", `
		select c.project_key, c.id, c.title, f.made_at, f.changed_at, p.id, `+storedColumns+`
		from components c
		left join component_facts f on f.project_key = c.project_key and f.id = c.id
		left join components p on p.project_key = c.project_key and p.id = c.parent
		`+storedJoin+`
		where c.project_key || '/' || c.id = any($1)
		and `+VisibleKind("component", "c.project_key || '/' || c.id", "$2")+readable, args, func(row pgx.CollectableRow) error {
		var project, id, title string
		var madeAt, changedAt *time.Time
		var parent *string
		var stored StoredNode
		if err := row.Scan(&project, &id, &title, &madeAt, &changedAt, &parent, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan component node: %w", err)
		}
		address := project + "/" + id
		node := model.GraphNode{
			Kind: "component", ID: address, Project: project, Ref: componentRef(project, id),
			MadeBy: []model.Actor{}, MadeAt: madeAt, ChangedBy: []model.Actor{}, ChangedAt: changedAt,
		}
		setStored(&node, stored)
		if parent != nil {
			node.Parent = &model.NodeParent{Kind: "component", ID: project + "/" + *parent, Ref: componentRef(project, *parent), NamedDocument: noParentDocument()}
		}
		nodes[[2]string{"component", address}] = resolvedNode{GraphNode: node, text: title}
		return nil
	})
	const address = `node_project || '/' || component_id`
	load.identity = rowIdentity{columns: `node_project, component_id`, node: address + `, 'component', ` + address + `, node_project`}
	return nil
}

var (
	askNodeScope       = sync.OnceValue(func() string { return ScopeColumn("ask", "k.id", "$2") })
	messageNodeScope   = sync.OnceValue(func() string { return ScopeColumn("message", "m.id", "$2") })
	messageParentScope = sync.OnceValue(func() string {
		return `case when m.in_reply_to is not null then ` + ScopeColumn("message", "m.in_reply_to", "$2") + ` end`
	})
)
