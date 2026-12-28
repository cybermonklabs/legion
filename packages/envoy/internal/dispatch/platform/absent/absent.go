// Package absent holds the one as-of fact that a route's policy names: a member that a past-time
// answer can leave out. It imports nothing, so the policy names it without reaching asof's store
// reads, and asof keeps its lists of fields as values of this type.
package absent

import _ "github.com/sjawhar/envoy/internal/dispatch/store"

// Field is one member that a past-time answer of a route can leave out, because the records at
// the cut cannot give it. Pointer is an RFC 6901 JSON Pointer into the answer, in which a segment
// * stands for every member of an array. Reason says why the records cannot give the member.
type Field struct {
	Pointer string
	Reason  string
}
