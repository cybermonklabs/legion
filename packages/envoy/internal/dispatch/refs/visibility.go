package refs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type nodeLoader func(ctx context.Context, q store.Queryer, who model.Actor, kind string, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error

type nodeKind struct {
	load       nodeLoader
	visibility nodeVisibility
	authorOnly bool
	stated     bool
}

func resolvedKind(load nodeLoader) nodeKind {
	return nodeKind{load: load, stated: true}
}

func unresolvedKind() nodeKind {
	return nodeKind{stated: true}
}

func authoredKind(load nodeLoader) nodeKind {
	return nodeKind{load: load, visibility: nodeVisibility{compares: comparesAuthor}, authorOnly: true, stated: true}
}

func credentialAuthoredKind(load nodeLoader) nodeKind {
	return nodeKind{load: load, visibility: nodeVisibility{compares: comparesCredential}, authorOnly: true, stated: true}
}

var nodeRegistry map[string]nodeKind

var nodeKinds []string

var credentialComparedKinds []string

var registrySQL struct {
	kinds              string
	credentialCompared string
	storedRewrites     string
}

func init() {
	nodeRegistry = map[string]nodeKind{
		"issue":                    resolvedKind(loadIssueNodes),
		"artifact":                 resolvedKind(loadArtifactNodes),
		"ask":                      resolvedKind(loadAskNodes),
		"comment":                  resolvedKind(loadCommentNodes),
		"message":                  resolvedKind(loadMessageNodes),
		"component":                resolvedKind(loadComponentNodes),
		"block":                    resolvedKind(loadBlockNodes),
		"ask_block":                resolvedKind(loadAskBlockNodes),
		"comment_block":            resolvedKind(loadCommentBlockNodes),
		"message_block":            resolvedKind(loadMessageBlockNodes),
		ResultNodeKind:             resolvedKind(loadResultNodes),
		graphstore.KindPerson:      resolvedKind(loadStoreNodes),
		graphstore.KindSession:     resolvedKind(loadStoreNodes),
		graphstore.KindRole:        resolvedKind(loadStoreNodes),
		graphstore.KindPage:        resolvedKind(loadStoreNodes),
		graphstore.KindLensKind:    resolvedKind(loadLensKindNodes),
		graphstore.KindConstraint:  authoredKind(loadConstraintNodes),
		graphstore.KindLens:        authoredKind(loadReasoningNodes),
		graphstore.KindLensBlock:   authoredKind(loadReasoningNodes).storedAsBlock(),
		graphstore.KindRisk:        authoredKind(loadReasoningNodes),
		graphstore.KindInteraction: credentialAuthoredKind(loadInteractionNodes),
		"supertag":                 unresolvedKind(),
		"attribute":                unresolvedKind(),
	}
	for _, kind := range slices.Sorted(maps.Keys(nodeRegistry)) {
		if !nodeRegistry[kind].stated {
			panic("refs: the node kind " + kind + " is registered with no visibility predicate: " +
				"every entry of nodeRegistry is made by one of its constructors, each of which states one")
		}
	}
	deriveRegistryLists()
	graphstore.AdmitAuthorOnly(authorOnlyKinds()...)
}

func deriveRegistryLists() {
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

func authorOnlyKinds() []string {
	return registryKinds(func(entry nodeKind) bool { return entry.authorOnly })
}

func registryKinds(keep func(nodeKind) bool) []string {
	var kinds []string
	for _, kind := range VisibilityKinds() {
		if keep(nodeRegistry[kind]) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

type comparison uint8

const (
	comparesAuthor comparison = iota
	comparesCredential
)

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

type nodeVisibility struct {
	storedKind string
	compares   comparison
}

func (k nodeKind) storedAsBlock() nodeKind {
	k.visibility.storedKind = BlockNodeKind
	return k
}

func StoredKindOf(kind string) string {
	if stored := nodeRegistry[kind].visibility.storedKind; stored != "" {
		return stored
	}
	return kind
}

func storedKindSQL(kindExpr string) string {
	if registrySQL.storedRewrites == "" {
		return kindExpr
	}
	return `(case ` + kindExpr + registrySQL.storedRewrites + ` else ` + kindExpr + ` end)`
}

func artifactStoreAddress(expr string) string {
	return `(select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = ` + expr + `)`
}

const VisibilityMarker = "/* visibility predicate: "

func VisibilityKinds() []string {
	return slices.Sorted(maps.Keys(nodeRegistry))
}

func ResolvesNodeKind(kind string) bool {
	return nodeRegistry[kind].load != nil
}

func ResolvableKinds() []string { return slices.Clone(nodeKinds) }

func VisibilityArg(who model.Actor) any {
	return graphstore.ActingCredential(who)
}

func VisibleKind(kind, address, param string) string {
	entry, held := nodeRegistry[kind]
	if !held {
		return "false"
	}
	return VisibilityMarker + kind + ` */(` +
		visibleWhere(`'`+StoredKindOf(kind)+`'`, address, entry.visibility.compares.authorIs(`visible_node`, param)) +
		` and ` + notStaleOfLiteralKind(kind, address) + `)`
}

const StoredNodeMarker = "/* the node's stored state and visibility */"

const storedNodeAlias = "stored_row"

const StoredState = storedNodeAlias + ".stored_state"

func storedNode(kind, address string) (join, columns string) {
	return StoredNodeJoin(`'`+StoredKindOf(kind)+`'`, address)
}

func visibleStoredKind(kind, address, param string) (join, columns, predicate string) {
	if _, held := nodeRegistry[kind]; !held {
		return "", "null::text, null::text", "false"
	}
	const alias, row = "stored_visible", "stored_visible_node"
	join = `left join lateral (
			select ` + StoredRowOf(row) + `, ` + VisibleKindRow(kind, row, param) + ` as seen
			from graph_nodes ` + row + `
			where ` + row + `.kind = '` + StoredKindOf(kind) + `' and ` + row + `.id = ` + address + `
			offset 0
		) ` + alias + ` on true`
	return join, StoredColumnsOf(alias), `coalesce(` + alias + `.seen, true)`
}

func StoredNodeJoin(kindExpr, address string) (join, columns string) {
	return `left join lateral (select ` + StoredRowOf(`stored_node`) + ` from graph_nodes stored_node
		where stored_node.kind = ` + kindExpr + ` and stored_node.id = ` + address + `
		offset 0) ` + storedNodeAlias + ` on true`, StoredColumnsOf(storedNodeAlias)
}

func StoredRowOf(alias string) string {
	return alias + `.state as stored_state, ` + StoredNodeMarker + alias + `.visibility as stored_visibility`
}

func StoredColumnsOf(alias string) string {
	return alias + `.stored_state, ` + alias + `.stored_visibility`
}

type StoredNode struct{ State, Visibility *string }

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

func setStored(node *model.GraphNode, stored StoredNode) {
	node.State, node.Visibility = StoredStateAndVisibility(stored)
}

type NodeKinds struct {
	kinds []string
	any   bool
}

var AnyKind = NodeKinds{any: true}

func KindsOf(kinds ...string) NodeKinds {
	return NodeKinds{kinds: slices.Clone(kinds)}
}

func (k NodeKinds) mayBeStanding() bool {
	return k.any || slices.ContainsFunc(k.kinds, func(kind string) bool { return slices.Contains(standingKinds, kind) })
}

func VisibleEnd(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string) string {
	return visibleEnd(kinds, kindExpr, idExpr, byRefKey, param, false)
}

func visibleEnd(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string, gated bool) string {
	address := idExpr
	if !byRefKey {
		address = `case ` + kindExpr + ` when 'artifact' then ` + artifactStoreAddress(idExpr) + ` else ` + idExpr + ` end`
	}
	stale := ""
	if kinds.mayBeStanding() {
		stale = ` and not ` + staleOfKindSQL(kindExpr, idExpr)
	}
	visible := visibleWhere(storedKindSQL(kindExpr), address, authorIsOfRow(`visible_node`, param))
	if gated {
		visible = authorOnlyGate(kindExpr, idExpr, visible)
	}
	return VisibilityMarker + `every kind */(` + visible + stale + `)`
}

func gatedEnd(kindExpr, idExpr string, byRefKey bool, param string) string {
	return visibleEnd(AnyKind, kindExpr, idExpr, byRefKey, param, true)
}

func VisibleNode(kindExpr, idExpr, param string) string {
	return VisibilityMarker + `the row's own kind */(` + graphstore.AddressKindSQL(kindExpr, idExpr) + ` in (` +
		registrySQL.kinds + `) and ` + visibleWhere(storedKindSQL(kindExpr), idExpr, authorIsOfRow(`visible_node`, param)) +
		` and not ` + staleOfKindSQL(kindExpr, idExpr) + `)`
}

func VisibleRow(alias, param string) string {
	return VisibilityMarker + `the row's own kind */(` + visibleHeldRow(alias, authorIsOfRow(alias, param)) +
		` and not ` + staleOfKindSQL(alias+`.kind`, alias+`.id`) + `)`
}

func VisibleGoneRow(alias, param string) string {
	return GoneOrStaleRow(alias) + ` and ` +
		VisibilityMarker + `the row's own kind */` + visibleHeldRow(alias, authorIsOfRow(alias, param))
}

func VisibleKindRow(kind, alias, param string) string {
	entry, held := nodeRegistry[kind]
	if !held {
		return "false"
	}
	return VisibilityMarker + kind + ` */(` + visibleHeldRow(alias, entry.visibility.compares.authorIs(alias, param)) +
		` and ` + notStaleOfLiteralKind(kind, alias+`.id`) + `)`
}

func rowAloneRefuses(kind string) bool {
	_, held := nodeRegistry[kind]
	return held && !slices.Contains(standingKinds, kind)
}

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
	const alias = "hidden_node"
	return `not exists (select 1 from graph_nodes ` + alias + ` where ` + alias + `.kind = '` + StoredKindOf(kind) + `' and ` +
		alias + `.id = ` + address + ` and ` + MayBeRefusedRow(kind, alias) + ` and not ` + VisibleKindRow(kind, alias, param) + `)`
}

func visibleHeldRow(alias, authorIs string) string {
	return `(` + alias + `.visibility <> '` + graphstore.VisibilityAuthor + `' or ` + authorIs + `)`
}

func visibleWhere(kindExpr, address, authorIs string) string {
	return `coalesce((select visible_node.visibility <> '` + graphstore.VisibilityAuthor + `' or ` + authorIs + `
		from graph_nodes visible_node where visible_node.kind = ` + kindExpr + ` and visible_node.id = ` + address + `), true)`
}

func authorIsOfRow(alias, param string) string {
	proved := graphstore.AuthorIsSQL(alias+`.made_by`, param)
	if len(credentialComparedKinds) == 0 {
		return proved
	}
	return `(case when ` + graphstore.AddressKindSQL(alias+`.kind`, alias+`.id`) + ` in (` + registrySQL.credentialCompared + `) then ` +
		comparesCredential.authorIs(alias, param) + ` else ` + proved + ` end)`
}

var storeAdmitsAuthor = sync.OnceValues(func() ([]string, string) {
	kinds := graphstore.AuthorOnlyKinds()
	return kinds, store.QuoteLiterals(kinds)
})

func authorOnlyGate(kindExpr, idExpr, visible string) string {
	_, admitted := storeAdmitsAuthor()
	return `(` + graphstore.AddressKindSQL(kindExpr, idExpr) + ` not in (` + admitted + `) or ` + visible + `)`
}

func gateKeeps(kind string) bool {
	if !rowAloneRefuses(kind) {
		return true
	}
	stored := StoredKindOf(kind)
	admitted, _ := storeAdmitsAuthor()
	return slices.ContainsFunc(admitted, func(other string) bool { return StoredKindOf(other) == stored })
}

func gatedKind(kind, address, param string) string {
	if !gateKeeps(kind) {
		return "true"
	}
	return VisibleKind(kind, address, param)
}
