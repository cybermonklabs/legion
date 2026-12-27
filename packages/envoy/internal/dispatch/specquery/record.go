package specquery

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

const Definition = "spec-query/1"

// Record covers the ordered settled set. A proposal can change where a
// shared check first appears on screen without changing the approved order.
func Record(q Query) []byte {
	settled := func(nodes []Node) []Node {
		selected := make([]Node, 0, len(nodes))
		for _, n := range nodes {
			if n.State == graphstore.StateSettled {
				selected = append(selected, n)
			}
		}
		return selected
	}
	requirements, checks := settled(q.Requirements), settled(q.Checks)
	orderChecks(requirements, checks)
	out := []byte{}
	field := func(s string) {
		out = strconv.AppendInt(out, int64(len(s)), 10)
		out = append(out, ' ')
		out = append(out, s...)
	}
	for _, nodes := range [][]Node{requirements, checks} {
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
				field(graphstore.TupleServes)
				field(id)
			}
		}
	}
	return out
}

func Digest(record []byte) string {
	sum := sha256.Sum256(record)
	return hex.EncodeToString(sum[:])
}
