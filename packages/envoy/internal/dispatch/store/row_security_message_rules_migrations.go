//go:build testhooks

package store

import (
	"maps"
	"slices"
)

const messageRulesHead = `-- 20270102060000_comments_keep_message_rules.up.sql: a comment that replaces a message keeps the rule of that message.
-- - The comment of a notice that Dispatch writes itself, and a reply that quotes one, is for readers of every project. The
--   rows below such a comment take the mark from it.
-- - The event of an answer in a conversation with an agent also takes the keys of the post that it answers, and of the first
--   post of the thread: it names both, and the person who began the thread.
-- Replacing a function locks no table. The trigger of comments waits 500 ms at most for the writes of that table.
-- The key fill changes only if an earlier release stored a row that lacks keys by these rules:
-- - The comment of a notice. Then these steps begin again where they have begun: the walk over the comments, the walk over each
--   table that copied the keys of one, and the last step of the direct posts, which finds the events of a comment.
-- - The event of an answer, also to a post that has no keys yet. Then that last step alone begins again.
-- The key fill then waits until somebody lets it go on, also if it has not come to such a step: a server of the release before
-- passes by the row, because its keys look whole, and ends the step. A fill that is paused already keeps its pause as it is.
-- Both are asked behind the lock of the trigger, so no transaction that wrote a comment is still open.
-- Each is asked by the ids of a few comments, so neither reads a table whole: the limit keeps PostgreSQL at one id after another.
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
	classes := RowSecurityClasses
	return messageRulesHead + changed + `
do $$
declare
  ids uuid[];
  replies text[];
  steps text[];
begin
  perform set_config('enable_seqscan', 'off', true);
  select array_agg(id) into ids from comments where uuid_extract_version(id) is distinct from 4;
  select array_agg(id::text) into replies from comments where direct_session_id is not null and coalesce(answers, reply_to) is not null;
  if exists (select from comments t where t.id = any (ids) and ` + classes.noticeComment("t") + ` and ('` + EveryProjectTarget + `' = any (t.target_project_keys)) is not true) then
    steps := array[` + QuoteLiterals(classes.stepsOfMessageRules()) + `];
  elsif exists (
    select from unnest(replies) reply (id) cross join lateral (
      select from events t where t.type in ` + eventsWithAComment + ` and t.payload ->> 'id' = reply.id and (` + classes.lacksAnsweredCommentSQL(true) + `) limit 1
    ) found
  ) then
    steps := array[` + QuoteLiteral(directPostsStep) + `];
  else
    return;
  end if;
  update key_fills set next_block = 0, stale = 0, done_at = null where started_at is not null and table_name = any (steps);
  update key_fill_control set paused = true where not paused;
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
