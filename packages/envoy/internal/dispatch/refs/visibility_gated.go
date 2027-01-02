package refs

import "slices"

// VisibleKindGated is VisibleKind's predicate of kind, a literal of the build, at address, where the
// gate keeps it (gateKeeps), read off graph_nodes_hidden (unhiddenKind). Where the gate does not keep
// it, every reader may see the node (authorOnlyGate), and it is true and reads nothing.
//
// It names param in both cases, because PostgreSQL refuses a parameter that no clause gives a type.
func VisibleKindGated(kind, address, param string) string {
	if !gateKeeps(kind) {
		return visibleToEveryReader(param)
	}
	return unhiddenKind(kind, address, param)
}

// VisibleEndGated is VisibleEnd for an end whose kinds the read knows, where the gate keeps the
// predicate of one of them (gateKeeps). Where it keeps none it is true and reads nothing, as
// VisibleKindGated is.
func VisibleEndGated(kinds NodeKinds, kindExpr, idExpr string, byRefKey bool, param string) string {
	if !kinds.any && !slices.ContainsFunc(kinds.kinds, gateKeeps) {
		return visibleToEveryReader(param)
	}
	return VisibleEnd(kinds, kindExpr, idExpr, byRefKey, param)
}

// VisibleBlocksGated is VisibleKindGated of every block of owner that the array blocks names: kind is
// the blocks' kind, and owner the address before the `#` of a block's.
func VisibleBlocksGated(kind, blocks, owner, param string) string {
	if !gateKeeps(kind) {
		return visibleToEveryReader(param)
	}
	return `not exists (
           select from unnest(` + blocks + `) covered(block_id)
            where not (` + unhiddenKind(kind, owner+` || '#' || covered.block_id`, param) + `)
         )`
}

func visibleToEveryReader(param string) string { return `(true or ` + param + `::jsonb is null)` }
