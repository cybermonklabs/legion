package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

var unwrittenAttributes = map[string]map[string]bool{
	"heading":      {"id": true},
	"list_item":    {"label": true, "listType": true},
	"table_header": {"colwidth": true},
	"table_cell":   {"colwidth": true},
	"strong":       {"marker": true},
	"emphasis":     {"marker": true},
}

// BlockSum is the SHA-256, in hexadecimal, of what a text shows of block. One block that two writers
// spell in two ways has one sum. It holds the ids of typed blocks and the attributes that the server
// sets. It leaves out the marks of comments and suggestions, the ids of other blocks, and the attributes
// that no writer puts into a text. Two blocks with one sum have one text. Two sums can differ where the
// texts do not, as for a table whose cells span more than one column.
func BlockSum(block *Node) string {
	sum := sha256.New()
	encoder := tokenEncoder{out: sum, shown: true}
	rest, err := encoder.node(nil, asWritten(block))
	if err != nil {
		rest = fmt.Appendf(nil, "%p", block)
	}
	sum.Write(rest)
	return hex.EncodeToString(sum.Sum(nil))
}

func (e *tokenEncoder) keeps(nodeType string, server BlockAttributes, entry attrEntry) bool {
	held := entry.kind != tokenBoxed || entry.value != nil
	if !e.shown {
		return tokenAttrKept(server, entry.name, held)
	}
	return held && entry.name != BlockIDAttr && !unwritten(nodeType, entry)
}

func unwritten(owner string, entry attrEntry) bool {
	if entry.name == "alignment" && (owner == "table_header" || owner == "table_cell") {
		return !writesAlignment(entry.text)
	}
	return unwrittenAttributes[owner][entry.name]
}
