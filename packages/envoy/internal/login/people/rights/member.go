// Package rights says how far a session's rights reach by the kind of its person. It knows no token
// encoding, clock, database or connection.
package rights

// Member is a person's kind. A full member may use every public project, and a limited one only the
// projects that they are named in. MemberUnknown is no kind: Dispatch gave no answer or one that the
// broker does not know, or the session has no person.
type Member string

const (
	MemberUnknown Member = ""
	MemberFull    Member = "full"
	MemberLimited Member = "limited"
)
