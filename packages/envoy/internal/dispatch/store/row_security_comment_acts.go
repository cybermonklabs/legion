package store

// commentActTypes are the events of a session that took a post, or gave it back. Each names one comment and one delivery of
// it, as comment.delivery does.
var commentActTypes = []string{"comment.accepted", "comment.withdrawn"}

// commentActTables hold what became of one comment: that somebody took it, the key that it was sent under, and who put its
// thread away. They name nothing else.
var commentActTables = []string{"comment_acceptances", "comment_send_request_keys", "user_agent_comment_thread_dismissed"}

// placeCommentActs gives commentActTables the keys of their comment.
func placeCommentActs(classes RowSecurityList) {
	for _, name := range commentActTables {
		table := RowSecurityTable{Class: RowSecurityLink, Parents: from{commentOf("comment_id")}, EachTarget: true, KeysOfParent: true, Surface: "content", Activated: true}
		if name == "user_agent_comment_thread_dismissed" {
			table.MeetsInOneRow = "the statement takes one person's threads, and a comment gives its keys to one row of each person"
		}
		table.giveTargets(name, secondProjectsOf(table.Parents))
		classes[name] = table
	}
}
