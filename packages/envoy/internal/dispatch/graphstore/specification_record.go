package graphstore

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
)

const SpecDefinition = "spec-query/1"

// SpecRecord covers the ordered settled set. A proposal can change where a
// shared check first appears on screen without changing the approved order.
func SpecRecord(q SpecQuery) []byte {
	settled := func(nodes []SpecNode) []SpecNode {
		selected := make([]SpecNode, 0, len(nodes))
		for _, n := range nodes {
			if n.State == StateSettled {
				selected = append(selected, n)
			}
		}
		return selected
	}
	requirements, checks := settled(q.Requirements), settled(q.Checks)
	orderSpecChecks(requirements, checks)
	out := []byte{}
	field := func(s string) {
		out = strconv.AppendInt(out, int64(len(s)), 10)
		out = append(out, ' ')
		out = append(out, s...)
	}
	for _, nodes := range [][]SpecNode{requirements, checks} {
		for _, n := range nodes {
			field(n.ID)
			field(n.Kind)
			field(n.ParentID)
			field(n.Rank)
			for _, name := range slices.Sorted(maps.Keys(n.Fields)) {
				field(n.Fields[name])
			}
			field(n.Text)
			for _, id := range slices.Sorted(slices.Values(n.Serves)) {
				field(TupleServes)
				field(id)
			}
		}
	}
	return out
}

func SpecDigest(record []byte) string {
	sum := sha256.Sum256(record)
	return hex.EncodeToString(sum[:])
}
