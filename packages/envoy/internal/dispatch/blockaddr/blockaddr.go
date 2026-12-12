// Package blockaddr writes block addresses without reading Markdown or linking its engine.
package blockaddr

import (
	"strconv"
	"strings"
)

// MaxBlockIDBytes bounds a block id, decoded, in UTF-8 bytes. The reference graph keys a block by
// it in B-tree keys - document_blocks', document_block_texts' and block_refs' primary keys, and a
// reference's refs.to_id - and a Postgres B-tree key holds at most 2704 bytes, so an unbounded id
// fails every write that indexes it. A block whose id is longer is still written and rendered,
// but the reference graph indexes no node for it. Its twin is MAX_BLOCK_ID_BYTES in
// @legion/contracts.
const MaxBlockIDBytes = 256

// EncodeBlockID writes a block id as a reference's #b- fragment carries it: every UTF-8 byte
// percent-encoded in upper-case hex except ASCII letters, digits and -, so no character a
// reference ends at or the grammar trims, and no @ a pin could be read from, is written bare.
// Its twin is encodeBlockId in @legion/contracts; both are tested against
// text/testdata/dispatch-block-id-encodings.json.
func EncodeBlockID(id string) string {
	const digits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(id))
	for i := range len(id) {
		c := id[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(digits[c>>4])
		b.WriteByte(digits[c&15])
	}
	return b.String()
}

// Format writes a document block's canonical address: an issue's primary document as
// dispatch://<ISSUE>/spec, every other document as dispatch://<ISSUE or PROJECT>/artifact/<slug>,
// then #b- and the encoded block id, and @v<pin> when pin is positive. A document must have one
// owner (an issue or a project) and a nonempty name. As the reference formatter does, this writes
// the fields it is given rather than parsing them or imposing the reference index's bounds.
func Format(issueKey, project, document, block string, pin int) (string, bool) {
	if document == "" || (issueKey == "") == (project == "") {
		return "", false
	}
	var address string
	switch {
	case issueKey != "" && document == "spec":
		address = issueKey + "/spec"
	case issueKey != "":
		address = issueKey + "/artifact/" + document
	default:
		address = project + "/artifact/" + document
	}
	written := "dispatch://" + address + "#b-" + EncodeBlockID(block)
	if pin > 0 {
		written += "@v" + strconv.Itoa(pin)
	}
	return written, true
}
