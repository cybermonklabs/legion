//go:build testhooks

package graphcensus

import "github.com/sjawhar/envoy/internal/dispatch/refs"

// BlockPlacementsForTest reads where the census places each block of $1.
var BlockPlacementsForTest = `select n.id, ` + placedLinks(kindIn("t.kind", blockPlacementKinds)) + `
	from graph_nodes n where n.kind = '` + refs.BlockNodeKind + `' and n.id = any($1)`
