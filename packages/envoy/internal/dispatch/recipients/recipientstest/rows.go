// Package recipientstest lists, for the tests of the write's static recipients, every pair of a
// route and an event type whose recipients the outbox chose by a lookup or a rule, and every case
// of the rules that keep or leave out a session.
package recipientstest

// Row is one entry. Route is the arm's number in the route table (recipients.Arm's Route: "1",
// "2", "3", "4a" … "10"), or "" for a case that tests a rule rather than a pair. Reason is the
// reason the arm's rows carry, or "" for such a case, which names its own recipients.
type Row struct {
	Case, Route, Reason, Type string
}

// Rows is every entry, in the order of the route table, then the cases of the rules.
var Rows = []Row{
	{Case: "route session", Route: "1", Reason: "route", Type: "comment.created"},
	{Case: "route role", Route: "1", Reason: "route", Type: "comment.created"},

	{Case: "claimant ask.opened", Route: "2", Reason: "claimant", Type: "ask.opened"},
	{Case: "claimant ask.answered", Route: "2", Reason: "claimant", Type: "ask.answered"},
	{Case: "claimant ask.handed_back", Route: "2", Reason: "claimant", Type: "ask.handed_back"},
	{Case: "claimant ask.resolved", Route: "2", Reason: "claimant", Type: "ask.resolved"},
	{Case: "claimant comment.created", Route: "2", Reason: "claimant", Type: "comment.created"},
	{Case: "claimant comment.edited", Route: "2", Reason: "claimant", Type: "comment.edited"},
	{Case: "claimant comment.deleted", Route: "2", Reason: "claimant", Type: "comment.deleted"},
	{Case: "claimant comment.resolved", Route: "2", Reason: "claimant", Type: "comment.resolved"},
	{Case: "claimant comment.reopened", Route: "2", Reason: "claimant", Type: "comment.reopened"},
	{Case: "claimant message.created", Route: "2", Reason: "claimant", Type: "message.created"},
	{Case: "claimant message.answered", Route: "2", Reason: "claimant", Type: "message.answered"},
	{Case: "claimant message.edited", Route: "2", Reason: "claimant", Type: "message.edited"},
	{Case: "claimant message.deleted", Route: "2", Reason: "claimant", Type: "message.deleted"},
	{Case: "claimant node.changed", Route: "2", Reason: "claimant", Type: "node.changed"},

	{Case: "primary document credits comment.created", Route: "3", Reason: "credit", Type: "comment.created"},
	{Case: "primary document credits comment.edited", Route: "3", Reason: "credit", Type: "comment.edited"},
	{Case: "primary document credits comment.deleted", Route: "3", Reason: "credit", Type: "comment.deleted"},
	{Case: "primary document credits ask.opened", Route: "3", Reason: "credit", Type: "ask.opened"},
	{Case: "primary document credits node.changed", Route: "3", Reason: "credit", Type: "node.changed"},

	{Case: "thread member comment.created", Route: "4a", Reason: "author", Type: "comment.created"},
	{Case: "thread member comment.edited", Route: "4a", Reason: "author", Type: "comment.edited"},
	{Case: "thread member comment.deleted", Route: "4a", Reason: "author", Type: "comment.deleted"},
	{Case: "thread document credit comment.created", Route: "4a", Reason: "credit", Type: "comment.created"},
	{Case: "thread document credit comment.edited", Route: "4a", Reason: "credit", Type: "comment.edited"},
	{Case: "thread document credit comment.deleted", Route: "4a", Reason: "credit", Type: "comment.deleted"},

	{Case: "document credit comment.created", Route: "4b", Reason: "credit", Type: "comment.created"},
	{Case: "document credit comment.edited", Route: "4b", Reason: "credit", Type: "comment.edited"},
	{Case: "document credit comment.deleted", Route: "4b", Reason: "credit", Type: "comment.deleted"},

	{Case: "root comment author comment.resolved", Route: "4c", Reason: "author", Type: "comment.resolved"},
	{Case: "root comment author comment.reopened", Route: "4c", Reason: "author", Type: "comment.reopened"},

	{Case: "replied message author message.created", Route: "4d", Reason: "author", Type: "message.created"},
	{Case: "replied message author message.answered", Route: "4d", Reason: "author", Type: "message.answered"},
	{Case: "replied message author message.edited", Route: "4d", Reason: "author", Type: "message.edited"},
	{Case: "replied message author message.deleted", Route: "4d", Reason: "author", Type: "message.deleted"},

	{Case: "named session subscription.removed", Route: "4e", Reason: "author", Type: "subscription.removed"},
	{Case: "named session ask.follower_added", Route: "4e", Reason: "author", Type: "ask.follower_added"},
	{Case: "named session ask.follower_removed", Route: "4e", Reason: "author", Type: "ask.follower_removed"},
	{Case: "named session thread.follower_added", Route: "4e", Reason: "author", Type: "thread.follower_added"},
	{Case: "named session thread.follower_removed", Route: "4e", Reason: "author", Type: "thread.follower_removed"},

	{Case: "document author artifact.human_edited", Route: "4f", Reason: "credit", Type: "artifact.human_edited"},

	{Case: "changed node author node.changed", Route: "4g", Reason: "author", Type: "node.changed"},

	{Case: "ask follower ask.edited", Route: "5", Reason: "follower", Type: "ask.edited"},
	{Case: "ask follower ask.resolved", Route: "5", Reason: "follower", Type: "ask.resolved"},
	{Case: "ask follower ask.answered", Route: "5", Reason: "follower", Type: "ask.answered"},
	{Case: "ask follower ask.handed_back", Route: "5", Reason: "follower", Type: "ask.handed_back"},
	{Case: "ask follower ask.opened", Route: "5", Reason: "follower", Type: "ask.opened"},
	{Case: "ask follower comment.created", Route: "5", Reason: "follower", Type: "comment.created"},
	{Case: "ask follower comment.edited", Route: "5", Reason: "follower", Type: "comment.edited"},
	{Case: "ask follower comment.deleted", Route: "5", Reason: "follower", Type: "comment.deleted"},
	{Case: "ask follower comment.resolved", Route: "5", Reason: "follower", Type: "comment.resolved"},
	{Case: "ask follower comment.reopened", Route: "5", Reason: "follower", Type: "comment.reopened"},

	{Case: "answer party ask.answered", Route: "6", Reason: "answer-party", Type: "ask.answered"},
	{Case: "answer party ask.opened", Route: "6", Reason: "answer-party", Type: "ask.opened"},

	{Case: "previous claimant issue.claimed", Route: "7", Reason: "previous-claimant", Type: "issue.claimed"},
	{Case: "previous claimant issue.released", Route: "7", Reason: "previous-claimant", Type: "issue.released"},

	{Case: "project controller controller.feed", Route: "8", Reason: "controller", Type: "controller.feed"},

	{Case: "requested session subscription.remove_requested", Route: "9", Reason: "author", Type: "subscription.remove_requested"},

	{Case: "assigned sessions check_in.changed", Route: "10", Reason: "check-in-change", Type: "check_in.changed"},

	{Case: "a reply mentions a session that left the thread", Type: "comment.created"},
	{Case: "an edit adds a mention of a session that left the thread", Type: "comment.edited"},
	{Case: "a comment on a claimed issue's spec mentions a session only the spec credits", Type: "comment.created"},
	{Case: "an edit on a claimed issue's spec adds a mention of a session only the spec credits", Type: "comment.edited"},
	{Case: "an edit after a failed mention of a session that left the thread", Type: "comment.edited"},
	{Case: "an edit after a mention that reached a session that left the thread", Type: "comment.edited"},
	{Case: "an issue whose route does not parse", Type: "comment.created"},
	{Case: "a route change between the commit and the publish", Type: "comment.created"},
	{Case: "a write that appends two events", Type: "issue.closed"},
	{Case: "a close and its reason in one write", Type: "issue.closed"},
	{Case: "a close that opens and withdraws a question of its unsettled spec", Type: "ask.resolved"},
	{Case: "a program reports that it ended its subscription", Type: "subscription.removed"},
	{Case: "the route session follows the ask and is mentioned", Type: "comment.created"},
	{Case: "a comment mentions a session no static route names", Type: "comment.created"},
	{Case: "an edit adds a mention of a session no static route names", Type: "comment.edited"},
	{Case: "a comment mentions the session that holds the issue's role route", Type: "comment.created"},
	{Case: "an edit adds a mention of the session that holds the issue's role route", Type: "comment.edited"},
	{Case: "a comment mentions the role the issue is routed to", Type: "comment.created"},
	{Case: "an edit adds a mention of the role the issue is routed to", Type: "comment.edited"},
	{Case: "a comment mentions a role the issue is not routed to", Type: "comment.created"},
	{Case: "an edit adds a mention of a role the issue is not routed to", Type: "comment.edited"},
	{Case: "a person changes a node of a routed and claimed issue whose spec a session wrote", Type: "node.changed"},
	{Case: "an agent changes a node of a claimed issue whose spec a session wrote", Type: "node.changed"},
	{Case: "a person's question to the agents of a routed issue whose spec a session wrote", Type: "ask.opened"},
	{Case: "a person's question under a claimed issue that asks a person", Type: "ask.opened"},
	{Case: "a person's question under an issue whose spec a session wrote that asks a person", Type: "ask.opened"},
}
