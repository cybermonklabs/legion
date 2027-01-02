//go:build testhooks

package store

import "slices"

const messageRulesHead = `-- 20270102025800_comments_keep_message_rules.up.sql: a comment that takes the place of a message keeps the rule of that message.
-- - The comment of a notice that Dispatch writes itself, and a reply that quotes one, is for readers of every project. The
--   rows below such a comment take the mark from it.
-- - The event of an answer in a conversation with an agent also takes the keys of the post that it answers, and of the first
--   post of the thread: it names both, and the person who began the thread.
-- No server has written such a comment yet: a notice and a post to an agent are messages. So each one gets its keys at its
-- first write, no stored row changes, and the key fill has nothing to do again.
-- Replacing a function locks no table. The trigger of comments waits 500 ms at most for the writes of that table.
set local lock_timeout = '500ms';
`

func beforeMessageRules(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	comments, events := classes["comments"], classes["events"]
	comments.EveryProjectWhen = ""
	events.Targets = slices.DeleteFunc(events.Targets, isAnsweredComment)
	classes["comments"], classes["events"] = comments, events
	return classes
}

func contentBeforeMessageRules() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeMessageRules(RowSecurityClasses))))
}

// RowSecurityMessageRulesSQL renders the stamps that keep the rule of a message for its comment and its events.
func RowSecurityMessageRulesSQL() (string, error) {
	changed, err := changedStatements(contentBeforeMessageRules(), contentNewestRegistry())
	if err != nil {
		return "", err
	}
	return messageRulesHead + changed, nil
}
