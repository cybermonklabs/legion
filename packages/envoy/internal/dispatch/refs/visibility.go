package refs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type nodeLoader func(ctx context.Context, q store.Queryer, who model.Actor, kind string, byRefKey bool, scopes nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error

// nodeKind is one node kind's entry in the registry below: the loader that reads the kind's
// nodes, and the predicate that decides which of them the acting person may see
// (nodeVisibility). The two are one value because a kind that resolves with no predicate is a
// read that answers a node its author reserved.
//
// Three lines keep a kind from reaching a read unguarded, and each one sees what the others
// cannot:
//
//   - The constructors below state the predicate, each the one its name says: resolvedKind and
//     unresolvedKind the rule most kinds take, the zero value of nodeVisibility, which compares
//     the author a credential proved and keys the store under the kind's own name, and
//     authoredKind and credentialAuthoredKind their own. No constructor makes an entry without a
//     predicate, so this is the line a kind added the way every kind here was added meets.
//   - init refuses an entry no constructor made: a hand-written literal such as
//     {load: loadIssueNodes} compiles, and its predicate is the zero value nobody chose
//     rather than none at all, so the kind would run on a rule no one wrote. The process does
//     not start instead, naming the kind. A compiler cannot tell that literal from a stated
//     predicate; this can. It refuses as well an entry that resolves with no access rule
//     (registryRefusal).
//   - TestEveryNodeKindAnswersAVisibilityPredicate holds the registry's keys to the node kinds
//     the store itself resolves. A kind the store resolves that the registry never heard of is
//     in no literal and in no call, so neither of the other two lines can see it.
type nodeKind struct {
	// load reads the kind's nodes. It is nil for a kind no read of the graph resolves
	// (unresolvedKind), and such a kind is no key of nodeKinds.
	load nodeLoader
	// access is the kind's rule on who may read a node of it by its project, its conversation or its
	// owner (sourceReadable). Every kind that has a loader states one (registryRefusal).
	access sourceAccessRule
	// visibility is the kind's rule: which of its nodes a read answers (VisibleKind).
	visibility nodeVisibility
	authorOnly bool
	// stated is true of an entry one of the constructors made, which is every entry whose
	// predicate someone stated: the zero value of nodeVisibility is a predicate in its own
	// right, the rule most kinds take, so the entry carries whether it was chosen rather than
	// defaulted. init refuses the registry over an entry whose stated is false.
	stated bool
}

// resolvedKind registers a node kind the graph addresses: the loader that reads its nodes, under
// the rule most kinds take (the zero value of nodeVisibility), which every read of the kind binds.
// The kind takes no node reserved for its author.
func resolvedKind(load nodeLoader) nodeKind {
	return nodeKind{load: load, stated: true}
}

// unresolvedKind registers a node kind the store holds rows of that no read of the graph
// resolves into a node. It answers the predicate resolvedKind states, like every other kind, and
// carries no loader.
func unresolvedKind() nodeKind {
	return nodeKind{stated: true}
}

// authoredKind registers a node kind that may hold a node reserved for its author and whose
// predicate compares the author a credential proved (comparesAuthor), the one rule every kind
// cybermonklabs/legion#3178 registers compares too: the loader that reads its nodes, every one of
// which binds that predicate. A lens, a block of a lens's finding (lens_block), a risk and a
// constraint are registered by it (the spec's R19), so a person's cookie, her
// personal token and a session the broker verified as hers read what any of them wrote.
func authoredKind(load nodeLoader) nodeKind {
	return nodeKind{load: load, visibility: nodeVisibility{compares: comparesAuthor}, authorOnly: true, stated: true}
}

// credentialAuthoredKind registers an author-private kind that compares the whole credential.
// Command-bar run interactions compare the person and scope instead.
func credentialAuthoredKind(load nodeLoader) nodeKind {
	return nodeKind{load: load, visibility: nodeVisibility{compares: comparesCredential}, authorOnly: true, stated: true}
}

var declaredNodeKinds = make(map[string]nodeKind)

func declareNodeKind(kind string, entry nodeKind) bool {
	if _, held := declaredNodeKinds[kind]; held {
		panic("refs: the node kind " + kind + " is registered more than once")
	}
	declaredNodeKinds[kind] = entry
	return true
}

var nodeRegistry map[string]nodeKind

// nodeKinds is every node kind nodeRegistry resolves, sorted, as the reads that filter
// graph_edges in SQL bind it. BacklinkCounts binds it on its mention arm alone, the one arm
// whose from_kind is a column; every other arm it reads fixes from_kind as a literal, or a list
// of literals, this list holds, so the filter would drop nothing there. A kind the registry
// carries no loader for is the address of no node a read of the graph answers, so it is none of
// these.
var nodeKinds []string

var registeredKinds []string

// credentialComparedKinds is every node kind of nodeRegistry whose predicate compares the whole
// credential (comparesCredential), sorted: what a predicate over a node whose kind is a column
// reads to pick the comparison of each node's own kind (authorIsOfRow).
var credentialComparedKinds []string

// registrySQL is the SQL the predicates over a node whose kind is a column splice from the
// registry's own lists, rendered once the registry is built (deriveRegistryLists) rather than on
// every call of those predicates, which every read of the graph makes. Every kind this package
// writes into a statement as a literal (store.QuoteLiterals), here and in every other read, is a
// constant of this build, never a value a request carried.
var registrySQL struct {
	// kinds is every kind the registry holds a predicate for, as the literals of an `in` list
	// (VisibleNode).
	kinds string
	// credentialCompared is credentialComparedKinds as the literals of an `in` list
	// (authorIsOfRow).
	credentialCompared string
	// storedRewrites is the `when` arm of storedKindSQL's case for each entry the store keys
	// under another kind, empty where no entry is.
	storedRewrites string
}

var _ = declareNodeKind("supertag", unresolvedKind())
var _ = declareNodeKind("attribute", unresolvedKind())

func init() {
	nodeRegistry = declaredNodeKinds
	if err := registryRefusal(nodeRegistry); err != nil {
		panic(err.Error())
	}
	deriveRegistryLists()
	// The store takes a node reserved for its author of the kinds flagged here and of no other,
	// so this is the one place that decides which kinds those are (graphstore.AdmitAuthorOnly).
	graphstore.AdmitAuthorOnly(authorOnlyKinds()...)
}

// registryRefusal is why init refuses registry, nil where it refuses nothing: an entry written as
// a literal instead of through one of the constructors, which took the zero predicate by default
// (nodeKind.stated), or an entry that resolves with no access rule, whose nodes would reach every
// reader (nodeKind.access).
func registryRefusal(registry map[string]nodeKind) error {
	for _, kind := range slices.Sorted(maps.Keys(registry)) {
		switch entry := registry[kind]; {
		case !entry.stated:
			return errors.New("refs: the node kind " + kind + " is registered with no visibility predicate: " +
				"every entry of nodeRegistry is made by one of its constructors, each of which states one")
		case entry.load != nil && entry.access == nil:
			return errors.New("refs: the node kind " + kind + " resolves with no access rule: " +
				"every entry of nodeRegistry that has a loader names its kind's rule (withAccess)")
		}
	}
	return nil
}

func registeredKind(kind string) string {
	index := slices.Index(registeredKinds, kind)
	if index < 0 {
		return ""
	}
	return registeredKinds[index]
}

func deriveRegistryLists() {
	registeredKinds = VisibilityKinds()
	nodeKinds = registryKinds(func(entry nodeKind) bool { return entry.load != nil })
	credentialComparedKinds = registryKinds(func(entry nodeKind) bool { return entry.visibility.compares == comparesCredential })
	var rewrites strings.Builder
	for _, kind := range VisibilityKinds() {
		if stored := nodeRegistry[kind].visibility.storedKind; stored != "" {
			rewrites.WriteString(` when '` + kind + `' then '` + stored + `'`)
		}
	}
	registrySQL.kinds = store.QuoteLiterals(VisibilityKinds())
	registrySQL.credentialCompared = store.QuoteLiterals(credentialComparedKinds)
	registrySQL.storedRewrites = rewrites.String()
}

// authorOnlyKinds is every kind of nodeRegistry flagged as one that may hold a node reserved for
// its author (nodeKind.authorOnly), sorted.
func authorOnlyKinds() []string {
	return registryKinds(func(entry nodeKind) bool { return entry.authorOnly })
}

// registryKinds is the registry's keys whose entry keep holds of, sorted.
func registryKinds(keep func(nodeKind) bool) []string {
	var kinds []string
	for _, kind := range VisibilityKinds() {
		if keep(nodeRegistry[kind]) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// comparison is what a kind's predicate compares the author of a node reserved for that author
// with (nodeVisibility.compares).
type comparison uint8

const (
	// comparesAuthor compares the author the acting credential proved with the author the node's
	// `made_by` records, the one rule of cybermonklabs/legion#3178 (graphstore.AuthorIsSQL): the
	// person a cookie, a personal token or a session the broker verified proves, else the
	// credential's own id, which counts for a session only where the broker proved that session
	// (model.Actor's Proven), else its workload. It is every kind cybermonklabs/legion#3178 registers,
	// and a lens, a block of a lens's finding, a risk and a constraint (authoredKind).
	comparesAuthor comparison = iota
	// comparesCredential compares the whole acting credential with the one that wrote the node
	// (graphstore.AuthorCredentialIsSQL): an interaction.
	comparesCredential
)

// authorIs compares the author in the row at alias with the credential bound at param.
func (c comparison) authorIs(alias, param string) string {
	column := alias + `.made_by`
	proved := graphstore.AuthorIsSQL(column, param)
	if c != comparesCredential {
		return proved
	}
	return `(case when ` + alias + `.kind = '` + graphstore.KindInteraction + `' and ` +
		alias + `.attributes->>'` + graphstore.AttributeSource + `' = '` + graphstore.InteractionSourceAgentRun + `' then ` +
		proved + ` and coalesce(` + param + `::jsonb @> '{"person_scope":true}'::jsonb, false) else ` +
		graphstore.AuthorCredentialIsSQL(column, param) + ` end)`
}

// nodeVisibility is one node kind's visibility rule, the half of its registry entry that says
// who may see its nodes.
type nodeVisibility struct {
	// storedKind is the kind `graph_nodes` keys the kind's nodes by, and is empty for every kind
	// the store keys under its own name. Only a finding of a lens differs: graph_edges and every
	// reference name it lens_block, at its own id `lens/<uuid>#<block id>`, and the store holds
	// it as a node of kind block at that same id (graphstore.KindLensBlock), so a predicate keyed
	// on lens_block would find no row and answer the finding to everyone (storedAsBlock).
	storedKind string
	// compares is what the predicate compares the author of a node reserved for that author
	// with: the author the acting credential proved, the zero value, which resolvedKind,
	// unresolvedKind and authoredKind state; or the whole acting credential, which
	// credentialAuthoredKind states.
	compares comparison
}

// storedAsBlock is the entry k with its nodes keyed in `graph_nodes` under BlockNodeKind rather
// than under the registry's own key (nodeVisibility.storedKind): a finding of a lens, registered
// as lens_block and stored as a block. Every predicate the registry renders for the entry reads
// the store's row under that kind, at the id the kind is addressed by.
func (k nodeKind) storedAsBlock() nodeKind {
	k.visibility.storedKind = BlockNodeKind
	return k
}

func (k nodeKind) withAccess(rule sourceAccessRule) nodeKind {
	k.access = rule
	return k
}

// StoredKindOf is the kind `graph_nodes` keys the nodes of the registry kind kind by: the entry's
// storedKind where it states one, and kind itself otherwise, a kind the registry does not hold
// among them. A finding of a lens, which every reference names lens_block, is the store's block.
func StoredKindOf(kind string) string {
	if stored := nodeRegistry[kind].visibility.storedKind; stored != "" {
		return stored
	}
	return kind
}

// storedKindSQL is StoredKindOf over a kind that is the SQL kindExpr rather than a literal: the
// kind expression itself where no entry is stored under another kind, and a case over the
// entries that are otherwise (registrySQL.storedRewrites). A node already named by its stored
// kind - a finding as the store's block - passes through it unchanged.
func storedKindSQL(kindExpr string) string {
	if registrySQL.storedRewrites == "" {
		return kindExpr
	}
	return `(case ` + kindExpr + registrySQL.storedRewrites + ` else ` + kindExpr + ` end)`
}

// artifactStoreAddress is the ref_key of the artifact whose uuid expr names: the one rewrite of
// the id the from side of an edge carries into the id `graph_nodes` keys the node by, which every
// other kind spells the same. Only an artifact differs: an edge names it by uuid where it writes
// one and by ref_key where it is written at, and the store holds it under the ref_key its
// `dispatch://` address spells.
func artifactStoreAddress(expr string) string {
	return `(select store_artifact.ref_key from (
		select ` + store.CanonicalUUID("raw.address") + ` as id
		from (select (` + expr + `)::text as address offset 0) raw offset 0
	) artifact_key
		join artifacts store_artifact on store_artifact.id = artifact_key.id)`
}

// VisibilityMarker opens every predicate the registry renders and names the kinds that
// predicate covers. It is what proves a read binds the registry rather than writing its own
// test: a statement whose `graph_nodes` reads are all marked is a statement whose visibility
// rules all came from here (TestEveryNodeKindAnswersAVisibilityPredicate).
const VisibilityMarker = "/* visibility predicate: "

// VisibilityKinds is every node kind the registry holds a predicate for, sorted.
func VisibilityKinds() []string {
	return slices.Sorted(maps.Keys(nodeRegistry))
}

// ResolvesNodeKind is whether a read of the graph answers nodes of kind at all: the registry
// holds a loader for it (nodeKinds). A kind it does not resolve is the address of no node.
func ResolvesNodeKind(kind string) bool {
	return nodeRegistry[kind].load != nil
}

// ResolvableKinds is every node kind a read of the graph answers nodes of (ResolvesNodeKind),
// sorted (nodeKinds): the kinds of VisibilityKinds less those the registry holds a predicate for
// and no loader, the block schema's supertag and attribute. model.GraphNode's kind enum is these.
func ResolvableKinds() []string { return slices.Clone(nodeKinds) }

// VisibilityArg is the one argument every rendered predicate binds: the acting credential, as
// the kinds that compare the whole credential read it, with the author it proved beside it, which
// graphstore's one author rule reads (graphstore.ActingCredential). A read binds it once and names
// its placeholder in each predicate it renders, whatever kinds those are.
func VisibilityArg(who model.Actor) any {
	return graphstore.ActingCredential(who)
}

// VisibleKind is the predicate of one node kind: the SQL that is true of a node of that kind
// the acting person may see. address is the SQL naming the node's id as `graph_nodes` keys it,
// a column of the read's own query, and param the placeholder the acting credential is bound at
// (VisibilityArg). A node reserved for its author is compared with the acting credential as the
// kind's registry entry states (nodeVisibility.compares). The row is read under the kind the
// store keys the kind's nodes by (StoredKindOf): a lens_block's under block.
//
// A kind the registry does not hold answers false, so a read that named one lists nothing
// rather than everything: a node kind a newer build adds is addressable, listed and counted
// only once it has an entry here, exactly as that entry's loader decides whether the kind
// resolves at all.
// TestEveryNodeKindAnswersAVisibilityPredicate is what keeps that branch unreachable.
//
// A node of a standing kind - a lens, a finding, a risk, a constraint - that is stale (StaleSQL)
// is no node the person may see either, as a gone one is none any read answers: the predicate of
// each such kind holds the node to not stale, so no read of these kinds can answer one.
//
// It panics when rendered before init has filled the registry (registered).
func VisibleKind(kind, address, param string) string {
	return kindPredicate(kind, address, param, visibleWhere)
}

// unreservedKind is VisibleKind without its test of the source's own row (unreservedWhere).
func unreservedKind(kind, address, param string) string {
	return kindPredicate(kind, address, param, unreservedWhere)
}

func kindPredicate(kind, address, param string, where func(kindExpr, address, authorIs string) string) string {
	entry, held := registered(kind)
	if !held {
		return "false"
	}
	return VisibilityMarker + kind + ` */(` +
		where(`'`+StoredKindOf(kind)+`'`, address, entry.visibility.compares.authorIs(`visible_node`, param)) +
		` and ` + notStaleOfLiteralKind(kind, address) + `)`
}

// StoredNodeMarker opens the one read of `visibility` that is no test of it: the column a loader
// selects to answer a node's own stored visibility, beside its stored state (StoredRowOf). It
// decides nothing about which nodes a read answers, which the kind's predicate has already
// decided, so the census of the registry (TestEveryNodeKindAnswersAVisibilityPredicate) tells it
// from a predicate by this marker, and still holds every other `visibility` a statement reads to a
// predicate the registry rendered.
const StoredNodeMarker = "/* the node's stored state and visibility */"

// storedNodeAlias is the alias of the lateral join StoredNodeJoin adds to a statement's from list.
const storedNodeAlias = "stored_row"

// StoredState is the stored state StoredNodeJoin's join answers, as a statement beside that join
// names the column: null where the store holds no row of the node.
const StoredState = storedNodeAlias + ".stored_state"

// storedNode is what a loader that answers a handful of nodes of kind adds to its statement (a
// component's, a result's, a removed block's) to answer the stored state and visibility of the
// node whose id address names, as `graph_nodes` keys it - the address that kind's predicate reads
// (VisibleKind): StoredNodeJoin of the kind the store keys kind by.
//
// It is a join that answers the row a read's own filters kept and nothing else: one more probe
// of the `graph_nodes` primary key for each node a read answers, beside the predicate's own probe
// of the same row. The block loader answers thousands - every block of an 8,001-block document,
// the 5,000 blocks a list of links points from - where the second probe cost a read of 5,001
// blocks a fifth of its time (check c-read-cost), so it reads both from one probe
// (visibleStoredKind), as the loaders of an item's and a message's blocks do. The loaders of
// issues, documents, comments, asks and messages read both for their whole list at once, from the
// rows that are not live or not visible to the project (visibleStoredRows).
func storedNode(kind, address string) (join, columns string) {
	return StoredNodeJoin(`'`+StoredKindOf(kind)+`'`, address)
}

// visibleStoredKind is VisibleKind and storedNode of the node of kind whose id address names,
// read in one probe of the node's `graph_nodes` row rather than two, for a loader that answers
// many nodes at once: the block loader (loadBlockNodes), the loader of an item's blocks
// (itemBlockNodes) and the loader of a message's blocks (loadMessageBlockNodes). It answers the
// lateral join over that row the loader adds to its from list, after every relation address
// names; the two columns that answer storedNode's state and visibility from it (StoredRowOf),
// null where the store holds no row; and the predicate over it, VisibleKind's test of the same row
//
// The join ends in `offset 0`, which keeps it a probe of the primary key per row, as VisibleKind's
// scalar sub-plan is (visibleWhere): a lateral subquery Postgres may pull up is a join it may hash
// from a scan of the whole store. A kind the registry does not hold joins nothing and answers
// false, as VisibleKind does.
func visibleStoredKind(kind, address, param string) (join, columns, predicate string) {
	if _, held := nodeRegistry[kind]; !held {
		return "", "null::text, null::text", "false"
	}
	const alias, row = "stored_visible", "stored_visible_node"
	join = `left join lateral (
			select ` + StoredRowOf(row) + `, ` + VisibleKindRow(kind, row, param) + ` as seen
			from (select (` + address + `)::text as id offset 0) stored_visible_key
			join graph_nodes ` + row + ` on ` + row + `.kind = '` + StoredKindOf(kind) + `' and ` + row + `.id = stored_visible_key.id
			offset 0
		) ` + alias + ` on true`
	return join, StoredColumnsOf(alias), `coalesce(` + alias + `.seen, ` + VisibleKind(kind, address, param) + `)`
}

// storedRowsAlias names the read of a list's stored rows that visibleStoredRows adds to a statement.
const storedRowsAlias = "stored_visible"

func visibleStoredRows(kind, address, idsExpr, param string) (with, join, columns, predicate string) {
	if !rowAloneRefuses(kind) || StoredKindOf(kind) == BlockNodeKind {
		join, columns, predicate = visibleStoredKind(kind, address, param)
		return "", join, columns, predicate
	}
	const row = "listed_stored_node"
	with = storedRowsAlias + ` as materialized (
			select jsonb_object_agg(listed.id, jsonb_build_array(listed.stored_state, listed.stored_visibility, listed.seen)) as rows
			from (
				select ` + row + `.id, ` + StoredRowOf(row) + `, ` + VisibleKindRow(kind, row, param) + ` as seen
				from graph_nodes ` + row + `
				where ` + row + `.kind = '` + StoredKindOf(kind) + `' and ` + row + `.id = any(` + idsExpr + `) and ` + unlikeAbsentRow(kind, row) + `
			) listed
		)`
	columns = storedRowListed(address) + ` ->> 0, ` + storedRowListed(address) + ` ->> 1`
	return with, "", columns, visibleListedRow(kind, address, param)
}

func storedRowListed(address string) string {
	return `((select ` + storedRowsAlias + `.rows from ` + storedRowsAlias + `) -> ` + address + `)`
}

// visibleListedRow is the predicate of a node whose id is among the ids of the statement's visibleStoredRows. The rows
// read there lack a node that is live and project-visible, a node with no row, and a node whose row the row policy
// hides. Only VisibleKind tells the last from the others, and it reads the store for each node, so a statement that no
// project is hidden from does not ask it.
func visibleListedRow(kind, address, param string) string {
	return `coalesce((` + storedRowListed(address) + ` ->> 2)::boolean, case when ` + noProjectHidden + ` then true else ` +
		VisibleKind(kind, address, param) + ` end)`
}

func unlikeAbsentRow(kind, alias string) string {
	return `(` + alias + `.state <> '` + graphstore.StateLive + `' or ` +
		VisibilityMarker + kind + ` */` + alias + `.visibility <> '` + graphstore.VisibilityProject + `') and ` +
		alias + `.kind <> '` + BlockNodeKind + `'`
}

// StoredNodeJoin is what a statement adds to answer the stored state and visibility of the node
// whose kind is the SQL kindExpr and whose id the SQL address names, as `graph_nodes` keys it: the
// lateral join to add to its from list, after every relation address names, and the two columns
// to select off it, the state and then the visibility the store holds for the node, each null
// where the store holds no row of it (StoredNode, setStored), the state named StoredState. The
// component and result loaders and the read of one removed block add it for their own kind
// (storedNode), the loaders of blocks read the same two columns with the kind's predicate in one
// probe of the row instead (visibleStoredKind), the issue, artifact, ask, comment and message
// loaders read both once for their list (visibleStoredRows), and a read outside this package that
// answers rows of several kinds - api's person page - adds it with the kind as its own SQL.
// It reads `visibility` once, opened by StoredNodeMarker.
func StoredNodeJoin(kindExpr, address string) (join, columns string) {
	return `left join lateral (select ` + StoredRowOf(`stored_node`) + `
		from (select (` + kindExpr + `)::text as kind, (` + address + `)::text as id offset 0) stored_key
		join graph_nodes stored_node on stored_node.kind = stored_key.kind and stored_node.id = stored_key.id
		offset 0) ` + storedNodeAlias + ` on true`, StoredColumnsOf(storedNodeAlias)
}

// StoredRowOf is the stored state and the stored visibility of the `graph_nodes` row a statement
// holds as alias, as two columns named stored_state and stored_visibility, the visibility opened by
// StoredNodeMarker. A read that joins the node's row anyway selects these (api's lens read, the
// constraints of an issue), and so do the joins storedNode and visibleStoredKind add, so each reads
// that row once.
func StoredRowOf(alias string) string {
	return alias + `.state as stored_state, ` + StoredNodeMarker + alias + `.visibility as stored_visibility`
}

// StoredColumnsOf is the two columns StoredRowOf names, read off the relation alias that selected
// them: the stored state, then the stored visibility.
func StoredColumnsOf(alias string) string {
	return alias + `.stored_state, ` + alias + `.stored_visibility`
}

// StoredNode is the state and the visibility a read selected for one node (StoredRowOf), each
// null where the store holds no row of the node.
type StoredNode struct{ State, Visibility *string }

// StoredStateAndVisibility is the state and the visibility a read selected for a node, and live
// and project where the store holds no row of it, as VisibleKind reads such a node:
// `graph_nodes` is the store's own list, and a node no write has recorded there is as live and as
// project-visible as every node Dispatch wrote before the store existed.
func StoredStateAndVisibility(stored StoredNode) (state, visibility string) {
	state, visibility = graphstore.StateLive, graphstore.VisibilityProject
	if stored.State != nil {
		state = *stored.State
	}
	if stored.Visibility != nil {
		visibility = *stored.Visibility
	}
	return state, visibility
}

// setStored gives node the state and visibility storedNode read for it (StoredStateAndVisibility).
func setStored(node *model.GraphNode, stored StoredNode) {
	node.State, node.Visibility = StoredStateAndVisibility(stored)
}

// NodeKinds is what a read knows of the node an end of an edge names, for the predicate over that
// end (VisibleEnd), whose kind is a column of the read's own query: the kinds, as the graph
// addresses each (graphstore.AddressKind: a document's block is a block, a finding of a lens a
// lens_block), that column can hold (KindsOf), or every kind (AnyKind) where the end can be any
// node - the far end of a tuple. The predicate binds the staleness test (StaleSQL) only where one
// of those kinds is a standing kind, so a read whose ends can be none of a lens, a finding, a risk
// or a constraint carries none of it.
//
// The test is gated on the row's kind (staleOfKindSQL), so over any other kind it reads nothing,
// but the planner costs a predicate by every branch it holds: it charges the test's recursive
// walk, which it reckons at ten steps, to every row the predicate filters, whatever that row's
// kind. Bound over the sources of an issue's references - asks, comments, messages and documents,
// where it never runs - it costed the closure walk over c-read-cost's corpus (64,106 blocks) at
// 985,892 where the same walk without it cost 74,308, past jit_above_cost and the inlining and
// optimisation thresholds, so Postgres compiled the walk's 553 expressions on every read: 11.8 s,
// past the walk's 2 s bound, where the walk itself reads in 0.1 s (cybermonklabs/legion#4193).
type NodeKinds struct {
	kinds []string
	any   bool
}

// AnyKind is an end that can be a node of any kind: the predicate over it tests the node for
// stale wherever its kind is a standing one.
var AnyKind = NodeKinds{any: true}

// KindsOf is an end that can be a node of one of kinds and of no other, each as the graph
// addresses it.
func KindsOf(kinds ...string) NodeKinds {
	return NodeKinds{kinds: slices.Clone(kinds)}
}

// mayBeStanding is whether an end of these kinds can be a node of a standing kind (standingKinds),
// which the predicate over it then tests for stale.
func (k NodeKinds) mayBeStanding() bool {
	return k.any || slices.ContainsFunc(k.kinds, func(kind string) bool { return slices.Contains(standingKinds, kind) })
}

func registered(kind string) (nodeKind, bool) {
	if nodeRegistry == nil {
		panic("refs: a visibility predicate of " + kind + " was rendered before init filled nodeRegistry; " +
			"render the statement at its first use (sync.OnceValue), as linksOutQuery is")
	}
	entry, held := nodeRegistry[kind]
	return entry, held
}

// VisibleEnd is the predicate over an end of an edge, whose node kind is a column rather than a
// literal: one read of `graph_nodes` keyed on that column and on the id beside it, with the
// artifact's address rewrite (artifactStoreAddress) applied where the column says artifact, the
// kind read as the store keys it (storedKindSQL: an edge's lens_block is the store's block), and
// the comparison of the kind of the row it reads (authorIsOfRow). kinds is what the read knows
// the column can hold (NodeKinds): an end that can be a node of a standing kind is held to not
// stale (staleOfKindSQL), as VisibleKind holds one, and any other end is not tested at all.
// byRefKey says the ids are the ones the to side of an edge carries, which are already the ids
// the store keys a node by; the from side carries an artifact's uuid instead, and the rewrite
// translates it.
//
// A kind the registry does not hold passes: such an end resolves to no node and the read drops
// its edge anyway (resolveNodes), and refusing here would refuse the whole read for one row a
// newer build wrote.
func VisibleEnd(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string) string {
	return endPredicate(kinds, kindExpr, idExpr, byRefKey, param, visibleWhere)
}

// edgeTests are what a read of edges asks of an end of each row it reads.
type edgeTests struct {
	end  func(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string) string
	kind func(kind, address, param string) string
}

// edgeTestsAt is what a read under ctx asks. A row policy has admitted each row of a read at the present
// (unreservedWhere). A read at a cut takes its rows from a shadow, which has no policy, so it asks for the end's
// own row too.
func edgeTestsAt(ctx context.Context) edgeTests {
	if _, past := asof.CutFrom(ctx); past {
		return edgeTests{end: VisibleEnd, kind: VisibleKind}
	}
	return edgeTests{end: unreservedEnd, kind: unreservedKind}
}

// linkEnd is t's test of the to end of the link that alias names. The row policy shows a link of
// store.PersonLinkKinds to whoever reads what it starts at, so such a link stands where the person's node is hidden.
func (t edgeTests) linkEnd(alias, param string) string {
	return `(` + store.PersonLinkSQL(alias+`.kind`, alias+`.to_kind`) + ` or ` +
		t.end(AnyKind, alias+`.to_kind`, alias+`.to_id`, true, param) + `)`
}

// unreservedEnd is VisibleEnd without its test of the source's own row (unreservedWhere).
func unreservedEnd(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string) string {
	return endPredicate(kinds, kindExpr, idExpr, byRefKey, param, unreservedWhere)
}

func endPredicate(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string, where func(kindExpr, address, authorIs string) string) string {
	address := idExpr
	if !byRefKey {
		address = `case ` + kindExpr + ` when 'artifact' then ` + artifactStoreAddress(idExpr) + ` else ` + idExpr + ` end`
	}
	stale := ""
	if kinds.mayBeStanding() {
		stale = ` and not ` + staleOfKindSQL(kindExpr, idExpr)
	}
	visible := where(storedKindSQL(kindExpr), address, authorIsOfRow(`visible_node`, param))
	return VisibilityMarker + `every kind */(` + visible + stale + `)`
}

// VisibleNode is the predicate of a node whose kind is a column of the read's own query rather
// than a literal - the far end of a tuple, say: kindExpr and idExpr are its kind and its id, as
// `graph_nodes` holds them or as the graph addresses them, which differ only for a finding of a
// lens (storedKindSQL). It is the predicate of the node's own kind, with that kind's comparison
// (authorIsOfRow), and false for a node whose kind the registry does not hold, as VisibleKind
// refuses one, so a node of a kind a newer build adds counts for nothing here until its entry
// does. A block's kind is read off its id (graphstore.AddressKind): a finding of a lens is a
// lens_block, a block of a document a block.
//
// Only an absent graph projection can use its canonical source as a fallback.
// A recorded projection that stored protection hides remains inaccessible.
func VisibleNode(kindExpr, idExpr, param string) string {
	return VisibilityMarker + `the row's own kind */(` + graphstore.AddressKindSQL(kindExpr, idExpr) + ` in (` +
		registrySQL.kinds + `) and ` + visibleWhere(storedKindSQL(kindExpr), idExpr, authorIsOfRow(`visible_node`, param)) +
		` and not ` + staleOfKindSQL(kindExpr, idExpr) + `)`
}

// VisibleRow is the predicate over a `graph_nodes` row a read already holds, whatever its kind:
// the same test, with the comparison of the row's own kind (authorIsOfRow) and no second read of
// the table to make it. A read that walks the store's own table binds it (loadStoreNodes), and so
// does the count of an arm whose tuples come out of nodes of several kinds (liveVisibleNodeOf). A
// stale row of a standing kind is no row it admits (staleOfKindSQL), as VisibleKind holds one.
func VisibleRow(alias, param string) string {
	return rowPredicate(alias, param, sourceVisibility(alias+`.kind`, alias+`.id`)+` and `)
}

// unreservedRow is VisibleRow without its test of the source's own row (unreservedWhere).
func unreservedRow(alias, param string) string {
	return rowPredicate(alias, param, "")
}

func rowPredicate(alias, param, source string) string {
	return VisibilityMarker + `the row's own kind */(` + source +
		visibleHeldRow(alias, authorIsOfRow(alias, param)) + ` and not ` + staleOfKindSQL(alias+`.kind`, alias+`.id`) + `)`
}

// VisibleGoneRow is the predicate over a `graph_nodes` row a read already holds that every read
// answers as gone (GoneOrStaleRow), for a reader the row's own kind admits but for that: its state
// is gone, or it is a stale node of a standing kind (StaleSQL), and the comparison of its own kind
// (authorIsOfRow) admits the reader as VisibleRow's does. The one read of it is a write's, which
// refuses a write on a node it finds so 409 NODE_GONE (api's findWrittenNode), and answers a node
// the reader may not see, gone or not, with the 404 every read answers it.
func VisibleGoneRow(alias, param string) string {
	return GoneOrStaleRow(alias) + ` and ` +
		VisibilityMarker + `the row's own kind */` + visibleHeldRow(alias, authorIsOfRow(alias, param))
}

// VisibleKindRow is one node kind's predicate over a `graph_nodes` row a read already holds:
// the test VisibleKind makes, over the row a read's own join or `exists` has already found, so
// a read that must read the node's row anyway makes both tests out of one read of it - the
// count's tuple arms, which answer no edge of a node whose state is gone, are that read
// (backlink_counts.go's liveVisibleNode). A kind the registry does not hold answers false,
// exactly as VisibleKind refuses it, so a read over a kind with no predicate counts nothing
// rather than everything.
//
// The rule VisibleKind states for a node the store holds no row for - that its canonical source
// decides it - is the one difference, and it is the caller's to keep: a test over a row is a test
// of a row that is there, and a read binds this only where it answers nothing for a node that has
// none. A stale row of a standing kind is no row it admits, as VisibleKind holds one.
func VisibleKindRow(kind, alias, param string) string {
	return kindRowPredicate(kind, alias, param, sourceVisibility(`'`+StoredKindOf(kind)+`'`, alias+`.id`)+` and `)
}

// unreservedKindRow is VisibleKindRow without its test of the source's own row (unreservedWhere).
func unreservedKindRow(kind, alias, param string) string {
	return kindRowPredicate(kind, alias, param, "")
}

func kindRowPredicate(kind, alias, param, source string) string {
	entry, held := registered(kind)
	if !held {
		return "false"
	}
	return VisibilityMarker + kind + ` */(` + source +
		visibleHeldRow(alias, entry.visibility.compares.authorIs(alias, param)) + ` and ` + notStaleOfLiteralKind(kind, alias+`.id`) + `)`
}

// rowAloneRefuses reports whether a kind's visibility can be decided from its node row alone.
func rowAloneRefuses(kind string) bool {
	_, held := nodeRegistry[kind]
	return held && !slices.Contains(standingKinds, kind)
}

// MayBeRefusedRow is the test that a `graph_nodes` row a read holds is of a node VisibleKindRow
// can refuse at all. For a kind that is not standing it is that the node's visibility is not
// project: VisibleKindRow refuses such a node only where it is reserved for its author
// (visibleHeldRow), so every node it refuses passes this test, and a read that lists the nodes of
// the kind VisibleKindRow refuses may add it and answer the same. Its text is then the predicate
// of the partial index graph_nodes_hidden (migration 20261207023303), so that such a read reads
// that index rather than every node of the kind; it opens with the registry's marker, as every
// test of `visibility` a read makes does. A standing kind's predicate also refuses a stale node
// whatever its visibility (notStaleOfLiteralKind), and a kind the registry does not hold is
// refused whole, so for either it answers true: every node of it may be refused.
func MayBeRefusedRow(kind, alias string) string {
	if !rowAloneRefuses(kind) {
		return "true"
	}
	return VisibilityMarker + kind + ` */` + alias + `.visibility <> '` + graphstore.VisibilityProject + `'`
}

func unhiddenKind(kind, address, param string) string {
	if !rowAloneRefuses(kind) {
		return VisibleKind(kind, address, param)
	}
	return unhiddenWhere(`'`+StoredKindOf(kind)+`'`, address, VisibleKind(kind, address, param),
		VisibleKindRow(kind, "hidden_node", param), "")
}

func unhiddenEnd(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string) string {
	address := idExpr
	if !byRefKey {
		address = `case ` + kindExpr + ` when 'artifact' then ` + artifactStoreAddress(idExpr) + ` else ` + idExpr + ` end`
	}
	stale := ""
	if kinds.mayBeStanding() {
		stale = ` and not ` + staleOfKindSQL(kindExpr, idExpr)
	}
	return unhiddenWhere(storedKindSQL(kindExpr), address, VisibleEnd(kinds, kindExpr, idExpr, byRefKey, param),
		VisibilityMarker+`every kind */`+visibleHeldRow("hidden_node", authorIsOfRow("hidden_node", param)), stale)
}

func unhiddenNode(kindExpr, idExpr, param string) string {
	return unhiddenWhere(storedKindSQL(kindExpr), idExpr, VisibleNode(kindExpr, idExpr, param),
		VisibilityMarker+`the row's own kind */`+visibleHeldRow("hidden_node", authorIsOfRow("hidden_node", param)),
		` and `+graphstore.AddressKindSQL(kindExpr, idExpr)+` in (`+registrySQL.kinds+`) and not `+staleOfKindSQL(kindExpr, idExpr))
}

// addressKey is address as a value that Postgres makes before it searches. Under a row policy Postgres searches no index
// by a cast in the condition itself. A join to a derived key searches one too, but it can also start from a partial index
// that it takes for empty, and then reads that index whole for each address.
func addressKey(address string) string {
	return `(select (` + address + `)::text offset 0)`
}

func unhiddenWhere(kindExpr, address, visible, rowPredicate, extra string) string {
	return `(case when current_user = 'dispatch_app' then ` + visible + `
		else not exists (select 1 from graph_nodes hidden_node
			where hidden_node.kind = ` + kindExpr + ` and hidden_node.id = ` + addressKey(address) + ` and ` +
		VisibilityMarker + `the row's own kind */hidden_node.visibility <> '` + graphstore.VisibilityProject + `' and not ` +
		rowPredicate + `)` + extra + ` end)`
}

// visibleHeldRow is the body both of those render: whether the row is reserved for an author that is not the acting
// person, with no read of the table to find it. authorIs is the comparison of the row's author with the acting
// credential that its kind states. Row security on graph_nodes decides which rows a request holds at all.
func visibleHeldRow(alias, authorIs string) string {
	return `(` + alias + `.visibility <> '` + graphstore.VisibilityAuthor + `' or ` + authorIs + `)`
}

func visibleWhere(kindExpr, address, authorIs string) string {
	return `(` + sourceVisibility(kindExpr, address) + ` and coalesce((select ` + visibleHeldRow("visible_node", authorIs) + `
		from (select (` + kindExpr + `)::text as kind, (` + address + `)::text as id offset 0) visible_key
		join graph_nodes visible_node on visible_node.kind = visible_key.kind and visible_node.id = visible_key.id),
		(current_user <> 'dispatch_app' or ((` + viewerSeesEveryProject + ` or ` + projectionKind(kindExpr) + `)
			and not public.dispatch_graph_node_recorded(` + kindExpr + `, ` + address + `)))))`
}

// unreservedWhere is visibleWhere for an end of a row that a row policy has admitted. A row that links two nodes holds
// the projects of both, so a reader who has the row sees them, and what is left to ask is whether the end's node is
// reserved for an author who is not the acting person. To ask for the end's own row again, as visibleWhere does,
// writes the table and the policy of every kind into each arm of a read, and Postgres then takes far longer to plan the
// read than to run it.
func unreservedWhere(kindExpr, address, authorIs string) string {
	return `coalesce((select ` + visibleHeldRow("visible_node", authorIs) + `
		from (select (` + kindExpr + `)::text as kind, (` + address + `)::text as id offset 0) visible_key
		join graph_nodes visible_node on visible_node.kind = visible_key.kind and visible_node.id = visible_key.id), true)`
}

func visibilityEvidence(kind, address string) string {
	return VisibilityMarker + kind + ` */(select row(visible_node.visibility, visible_node.made_by, (
			select visible_tuple.seq from graph_tuples visible_tuple
			where visible_tuple.from_kind = visible_node.kind and visible_tuple.from_id = visible_node.id
			  and visible_tuple.kind = '` + graphstore.AttributeVisibility + `' and visible_tuple.to_kind = '` + graphstore.KindValue + `'
			order by visible_tuple.seq desc
			limit 1))::text
		from (select (` + address + `)::text as id offset 0) evidence_key
		join graph_nodes visible_node on visible_node.kind = '` + StoredKindOf(kind) + `' and visible_node.id = evidence_key.id)`
}

func reservedNode(kind, address string) string {
	return VisibilityMarker + kind + ` */exists(select 1 from graph_nodes visible_node where visible_node.kind = '` +
		StoredKindOf(kind) + `' and visible_node.id = ` + addressKey(address) + ` and visible_node.visibility = '` + graphstore.VisibilityAuthor + `')`
}

func anyScopeNodeReserved() string {
	kinds := make([]string, len(scopedKinds))
	for index, kind := range scopedKinds {
		kinds[index] = `'` + StoredKindOf(kind) + `'`
	}
	return `(select ` + VisibilityMarker + `the kinds a scope reads */exists(select 1 from graph_nodes hidden_node where hidden_node.kind in (` +
		strings.Join(kinds, ", ") + `) and hidden_node.visibility <> '` + graphstore.VisibilityProject + `'))`
}

// authorIsOfRow is the comparison of the author of the `graph_nodes` row alias names with the
// acting credential bound at param, by the row's own kind: the whole credential for a kind whose
// entry compares that (credentialComparedKinds), with a block's kind read off its id
// (graphstore.AddressKindSQL), and the author the credential proved for every other kind. While
// no kind compares the whole credential it is the one rule's comparison alone, with no test of
// the kind.
func authorIsOfRow(alias, param string) string {
	proved := graphstore.AuthorIsSQL(alias+`.made_by`, param)
	if len(credentialComparedKinds) == 0 {
		return proved
	}
	return `(case when ` + graphstore.AddressKindSQL(alias+`.kind`, alias+`.id`) + ` in (` + registrySQL.credentialCompared + `) then ` +
		comparesCredential.authorIs(alias, param) + ` else ` + proved + ` end)`
}
