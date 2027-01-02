package text

import "github.com/sjawhar/envoy/internal/dispatchref"

// EncodeBlockID writes a block id as a reference's `#b-` fragment carries it
// (dispatchref.EncodeBlockID). Its twin is encodeBlockId in @legion/contracts; both are tested
// against `testdata/dispatch-block-id-encodings.json`.
func EncodeBlockID(id string) string { return dispatchref.EncodeBlockID(id) }

// FormatBlockRef writes a block of a document as every writer writes one
// (dispatchref.FormatBlockRef). Its twin is formatBlockReference in @legion/contracts.
func FormatBlockRef(ref Ref) (string, bool) { return dispatchref.FormatBlockRef(ref) }

// CanonicalBlockRef reads value as one block of a document written exactly as FormatBlockRef
// writes it - the one way a typed block's `block[]` attribute holds a pointer: value is the one
// reference text would cite there (ExtractAt with no origins, so a dashboard URL is never one),
// it starts at value's first byte, it is a block, and FormatBlockRef writes it back as value. That
// last check refuses what the reader alone accepts: lower-case or needless percent-encoding, an
// issue's primary document spelled `artifact/spec`, anything trailing the reference, and a block
// of a comment or a message.
func CanonicalBlockRef(value string) (Ref, bool) {
	located := ExtractAt(value, Origins{})
	if len(located) != 1 || located[0].Offset != 0 || located[0].Kind != "block" {
		return Ref{}, false
	}
	if written, ok := FormatBlockRef(located[0].Ref); !ok || written != value {
		return Ref{}, false
	}
	return located[0].Ref, true
}
