// Package absent holds the as-of facts that a route's policy names: the members that a past-time
// answer can leave out, with those of a document and of a block as lists. It imports nothing, so a
// policy names them without reaching asof's store reads, and asof's own lists are values of Field.
package absent

// Field is one member that a past-time answer of a route can leave out, because the records at
// the cut cannot give it. Pointer is an RFC 6901 JSON Pointer into the answer, in which a segment
// * stands for every member of an array. Reason says why the records cannot give the member.
// StillRequired, where it is set, says why the /api/v2 document requires the member all the same: a
// client of ours reads it as always there, and the document would break that client's types.
type Field struct {
	Pointer       string
	Reason        string
	StillRequired string
}
