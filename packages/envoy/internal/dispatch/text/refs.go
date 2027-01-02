package text

import "github.com/sjawhar/envoy/internal/dispatchref"

//carry:part refs_extract.go

// IsIssueKey reports whether key is a whole issue key as Dispatch writes one
// (dispatchref.IsIssueKey).
func IsIssueKey(key string) bool { return dispatchref.IsIssueKey(key) }

// IssueKeyPrefix is the length of the issue key that s starts with, or 0
// (dispatchref.IssueKeyPrefix).
func IssueKeyPrefix(s string) int { return dispatchref.IssueKeyPrefix(s) }

// IsProjectKey reports whether key is a whole project key as Dispatch writes one
// (dispatchref.IsProjectKey).
func IsProjectKey(key string) bool { return dispatchref.IsProjectKey(key) }

// ComponentIDPattern is the component id charset (a lowercase slug), the regexp
// IsComponentID matches; the architecture importer quotes it in its file-name error.
const ComponentIDPattern = dispatchref.ComponentIDPattern

// IsPersonLogin reports whether login is a bare canonical Dispatch person login
// (dispatchref.IsPersonLogin).
func IsPersonLogin(login string) bool { return dispatchref.IsPersonLogin(login) }

// IsComponentID reports whether value is a component id (dispatchref.IsComponentID).
func IsComponentID(value string) bool { return dispatchref.IsComponentID(value) }

// IsSessionID reports whether value can own an artifact (dispatchref.IsSessionID): it holds none
// of the characters that end a reference in text (referenceEnd), so every owner the API accepts
// is one a reference can name.
func IsSessionID(value string) bool { return dispatchref.IsSessionID(value) }

// Ref is a parsed Dispatch target, dispatchref.Ref: the server reads a reference by the grammar
// the dispatch command reads one by.
type Ref = dispatchref.Ref

// Located is a parsed reference, the byte offset of its first character in the body it
// was extracted from, whether that body writes it in a code context, and whether it writes it as
// an address.
type Located struct {
	Ref
	Offset int
	// InCode says the reference sits in a code context - a fenced code block, an indented code
	// block or a code span, the three codeRanges reads - where it names nobody: a party
	// reference there is delivered to no one and joins no party set (api.commentPartiesOf), and
	// a reference the text writes bare there is held by no index, since the text shows the key
	// rather than writing the reference (Address, Indexed, which every indexer reads its scan
	// through).
	InCode bool
	// Address distinguishes an explicit address from a bare key or short block ID.
	Address bool
	// PersonMention marks a person's picker link outside code and inline image alt text.
	// ExtractAtWithReferenceImages also excludes links drawn inside reference images.
	PersonMention bool
}

//carry:part refs_extract.go

// ParseRef reads value, the one reference a request names - an API route's `?to=` or `?from=`, or
// a block-links document - by the grammar ExtractAt reads text by, without the bounds: they decide
// only which references text indexes, so a node whatever the length of its name, and a block
// whatever the length of its id, is read by its own reference (a block no index keys is simply
// no node). value names a reference when it starts with one and holds no other, as ExtractAt would
// find it in text; an external URL or a dashboard URL that names no page is none. It answers a
// Ref and never the code fact: a request parameter is no markdown, and the one reference it
// names starts at its first byte, which every code context would have taken for a fence, an
// indent or a backtick.
func ParseRef(value string, origins Origins) (Ref, bool) {
	located := extractAt(value, origins, false)
	if len(located) != 1 || located[0].Offset != 0 || located[0].Kind == "url" {
		return Ref{}, false
	}
	return located[0].Ref, true
}

//carry:part refs_extract.go

//carry:part refs_address.go

// MaxBlockIDBytes bounds a block id, decoded, in UTF-8 bytes (dispatchref.MaxBlockIDBytes).
const MaxBlockIDBytes = dispatchref.MaxBlockIDBytes

// MaxTargetBytes bounds a reference's target id in text, in bytes (dispatchref.MaxTargetBytes).
const MaxTargetBytes = dispatchref.MaxTargetBytes

// TargetID is the durable id the reference graph stores an edge to ref under
// (dispatchref.TargetID).
func TargetID(ref Ref) string { return dispatchref.TargetID(ref) }

// InBound reports whether ref fits the bounds the index keys (dispatchref.InBound). Text that
// cites a reference past them cites nothing.
func InBound(ref Ref) bool { return dispatchref.InBound(ref) }
