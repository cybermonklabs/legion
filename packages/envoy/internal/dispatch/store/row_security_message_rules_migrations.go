//go:build testhooks

package store

import (
	"maps"
	"slices"
)

const messageRulesHead = `-- 20270101231500_comments_keep_message_rules.up.sql: a comment that replaces a message keeps the rule of that message.
-- - The comment of a notice that Dispatch writes itself, and a reply that quotes one, is for readers of every project. The
--   rows below such a comment take the mark from it.
-- - The event of an answer in a conversation with an agent also takes the keys of the post that it answers, and of the first
--   post of the thread: it names both, and the person who began the thread.
-- Replacing a function locks no table. The trigger of comments waits 500 ms at most for the writes of that table. No row is
-- read or written here. These steps of the key fill begin again where they have begun: the walk over the comments, the walk over
-- each table that copied the keys of one, and the last step of the direct posts, which finds the events of a comment. The key
-- fill then waits until somebody lets it go on: a server of the release before could otherwise end such a step under the stamp
-- that it knows. Where no such step has begun, this changes nothing of the key fill.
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

// RowSecurityMessageRulesSQL renders the stamps that keep the rule of a message for its comment and its events, and begins
// the steps of the key fill again that find those from before.
func RowSecurityMessageRulesSQL() (string, error) {
	changed, err := changedStatements(contentBeforeMessageRules(), contentNewestRegistry())
	if err != nil {
		return "", err
	}
	return messageRulesHead + changed + `
do $$
begin
  update key_fills set next_block = 0, stale = 0, done_at = null
  where started_at is not null and table_name in (` + QuoteLiterals(RowSecurityClasses.stepsOfMessageRules()) + `);
  if found then
    update key_fill_control set paused = true;
  end if;
end
$$;
`, nil
}

// stepsOfMessageRules are the steps that give a row from before the rule of a message.
func (l RowSecurityList) stepsOfMessageRules() []string {
	steps := append(slices.Collect(maps.Keys(l.copiesThatLackAMark())), "comments", directPostsStep)
	slices.Sort(steps)
	return steps
}
