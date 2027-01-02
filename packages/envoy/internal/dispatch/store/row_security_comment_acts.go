package store

import "slices"

// commentActTypes are the events of a session that took a post, or gave it back. Each names one comment and one delivery of
// it, as comment.delivery does.
var commentActTypes = []string{"comment.accepted", "comment.withdrawn"}

// commentActTables hold what became of one comment: that somebody took it, the key that it was sent under, and who put its
// thread away. They name nothing else.
var commentActTables = []string{"comment_acceptances", "comment_send_request_keys", "user_agent_comment_thread_dismissed"}

// judgedWithDeployed is judgedEventTypes as each migration before 20270102011700_events_deployed_not_judged renders it.
func judgedWithDeployed() []string {
	types := slices.Clone(judgedEventTypes)
	return slices.Insert(types, slices.Index(types, "issue.eligibility_changed"), "issue.deployed")
}

func judgedBeforeCommentActs() []string {
	return slices.DeleteFunc(judgedWithDeployed(), func(kind string) bool { return slices.Contains(commentActTypes, kind) })
}

// placeCommentActs gives commentActTables the keys of their comment, and the events commentActTypes those of their comment
// and its delivery. A file older than 20270102002800_comment_act_tables renders contentBeforeCommentActs or an earlier
// registry (beforeCommentActs), which has the tables without a class.
func placeCommentActs(classes RowSecurityList) {
	events := classes["events"]
	events.Targets = slices.Clone(events.Targets)
	for index, target := range events.Targets {
		if target.Table == "comment_deliveries" {
			events.Targets[index].On = commentDeliveryOf("t.type in (" + QuoteLiterals(slices.Concat([]string{"comment.delivery"}, commentActTypes)) + ")").On
		}
	}
	events.EveryProjectWhen = eventsOfEveryProject(judgedEventTypes, slices.Concat(ownerlessEventTypes, directPostEventTypes, commentActTypes))
	classes["events"] = events
	for _, name := range commentActTables {
		table := RowSecurityTable{Class: RowSecurityLink, Parents: from{commentOf("comment_id")}, EachTarget: true, KeysOfParent: true, Surface: "content", Activated: true}
		if name == "user_agent_comment_thread_dismissed" {
			table.MeetsInOneRow = "the statement takes one person's threads, and a comment gives its keys to one row of each person"
		}
		table.giveTargets(name, secondProjectsOf(table.Parents))
		classes[name] = table
	}
}
