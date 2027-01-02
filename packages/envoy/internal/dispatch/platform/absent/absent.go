// Package absent holds the one as-of fact that a route's policy names: a member that a past-time
// answer can leave out, and the lists of these members. It links no store, so a policy names a list
// without reaching asof's reads.
package absent

// Field is one member that a past-time answer of a route can leave out, because the records at
// the cut cannot give it. Pointer is an RFC 6901 JSON Pointer into the answer, in which a segment
// * stands for every member of an array. Reason says why the records cannot give the member.
// StillRequired, where it is set, says why the /api/v2 document requires the member all the same: a
// client of ours reads it as always there, and the document would break that client's types.
//
// Each route of kind answers states its list on its own declaration (the AbsentFields of package
// api's RouteDecl, or of its routeRow for a /api/v2 row with a read class of its own), from the
// builders and the reasons of this package. The lists hold the plan's list
// "Absent fields, by route", and beside it the members that the list does not name for a field
// the records at the cut do not give (decision 5): the delivery mode and the session of a
// delivery attempt and the text of the block that a reply names (CommentFields, MessageFields),
// whether the mark of a comment's anchor was gone (CommentFields), the block id of an anchor that
// an earlier release wrote with no event (CommentFields, AskFields), the wording of an
// ask that a restore changed with no event, in each answer that gives it (an ask's,
// AskWordingFields; the question of the ask of an agent's answer, and its tree in an answer with
// display trees; the snippet of an ask hit,
// SearchFields), the route's status reason of an ask's reach (RouteReachFields), each reply of an
// ask's thread (CommentFields), the documents of an approval request in the inbox (AskFields), the
// content hash of a document's latest review and its source where the review took the hash after
// its insert with no event (DocumentFields), the place of an anchored block, and of the blocks that
// the text route gives, the anchored counts and the ids of a table's rows and cells, which the
// block routes leave out too (BlockFields), whether a result counts where that depends on the
// current deploy or workflow (not_counted, ReasonResultQualification), the repository that a
// check's issue resolved to (ReasonCheckRepository), and the rewrite of each ask
// (AskFields, ReasonRewrite). The list's snippet tree of a search result is in a search route's
// list for an ask hit alone (SearchFields); the comment beside that list says why. A route
// that the plan lists with no field states an empty list. A past-time answer names a member in
// the Dispatch-As-Of-Absent header only when it leaves that member out, and it names only members
// its route's list holds (asof.WriteHeaders).
//
// The members beside the plan's list include /pull_request for an issue read.
// pull_request_heads keeps only the present state of each pull request (ReasonPullRequest).
type Field struct {
	Pointer       string
	Reason        string
	StillRequired string
}
