-- 20261214100112_artifacts_history_trigger.up.sql
--
-- Writes 20261214100012's artifacts_history row of each event the artifacts shadow reads, in the
-- event's own transaction. A trigger rather than a write in events.Broker.Append, because the
-- release before still serves while this one starts, and it appends the same events through its own
-- Append, which writes no history row. On events rather than on artifacts, because the row is an
-- event's (its id, its seq, its created_at), and most of the events the shadow reads, a comment on
-- a project document or a retirement, write no artifacts row. The events stored before this
-- migration commits are the background fill's (store.RunHistoryFills, its progress row in
-- 20261218191521).
--
-- The selection rule, which the fill writes word for word: the when list is every type of
-- contracts.DispatchEventTypes, because the shadow's last_seq reads each event of a project
-- document whatever its type, so a type added to the log later needs a migration that replaces
-- this trigger and fills that type (asof's TestAHistoryRowCommitsWithItsWrite names it until
-- then). The function's guard selects the events the shadow reads: an event of a project document
-- (last_seq, and such a document's retirement), a rename of any owner (the name), and a retirement
-- on an issue (the role of an issue's document). It reads `is not true`, the negation of the
-- fill's `where` (`is true`), so the two select the same events. The when clause holds the same
-- predicate after its type list, so an event of another owner calls no function. The guard stays
-- the rule the fill writes, and asof's TestAHistoryRowCommitsWithItsWrite holds the when clause's
-- predicate to it. The payload's document id, which the shadow compared as text with the row's
-- (`payload->'artifact'->>'id' = a.id::text`, `payload->>'artifact_id' = a.id::text`), is a uuid
-- only where it is a uuid's own text, lower-case hex in hyphenated groups, so no payload makes the
-- event's write fail, and an id that comparison matched with no document (one that does not
-- parse, or one in upper case or in braces) names none here either. Each cast is of the CASE
-- around the id, so it casts only the text the CASE's pattern test lets through, under a custom
-- plan and the generic plan alike.
--
-- A plain trigger after each insert, not a constraint trigger deferred to the commit as
-- 20261117100015's events_session_title is: that one defers for its row lock on session_titles,
-- which a second write of the same session waits on, and this one inserts the row of a new event's
-- id, which no other writer waits on. At the insert it also reads each event as that event left it.
--
-- The function sets no lock_timeout, which would last for the rest of the writer's transaction.
-- Only a function and a trigger, so the migration holds the lock of events alone: create trigger
-- takes SHARE ROW EXCLUSIVE on events, which waits for the transactions that have inserted an event
-- and holds back new inserts for as long as it waits. The migration gives up that wait after 500 ms,
-- and the runner then tries the whole migration again. A statement that runs past 1 s fails the
-- migration, and the runner does not try it again.
--
-- A rollback to the release before leaves the function and the trigger in place: that release
-- reads no history, and each event it appends that the trigger selects still writes its row, while
-- a fill the rollback cut short waits at its cursor until a release that runs the fill boots again.

set local lock_timeout = '500ms';
set local statement_timeout = '1s';

create or replace function public.artifacts_history_capture() returns trigger language plpgsql as $$
begin
  if (new.artifact_id is not null or new.type = 'artifact.renamed' or (new.issue_key is not null and new.type = 'document.retired')) is not true then return null; end if;
  insert into public.artifacts_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, document_id, previous_name, role)
  values (new.id, new.seq, new.created_at, new.type, new.issue_key, new.artifact_id,
          case new.type
            when 'artifact.renamed' then (case when new.payload->'artifact'->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                               then new.payload->'artifact'->>'id' end)::uuid
            when 'document.retired' then (case when new.payload->>'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                               then new.payload->>'artifact_id' end)::uuid
          end,
          case when new.type = 'artifact.renamed' then new.payload->>'previous_name' end,
          case when new.type = 'document.retired' then new.payload->>'role' end);
  return null;
end;
$$;
create trigger artifacts_history_capture after insert on public.events for each row
  when (new.type in (
    'access_group.changed',
    'architecture.sync_failed', 'architecture.synced', 'artifact.approved',
    'artifact.changes_requested', 'artifact.created', 'artifact.human_edited', 'artifact.removed',
    'artifact.renamed', 'artifact.restored', 'artifact.version', 'ask.anchor_refreshed',
    'ask.answered', 'ask.asked_of', 'ask.edited', 'ask.follower_added', 'ask.follower_removed',
    'ask.handed_back', 'ask.opened', 'ask.resolved', 'ask.rewrite_failed', 'ask.rewriting',
    'block.invalid', 'block.repaired', 'check.state_changed', 'child.added', 'child.removed',
    'child.status',
    'comment.anchor_refreshed', 'comment.answered', 'comment.created', 'comment.deleted',
    'comment.delivery', 'comment.edited', 'comment.reopened', 'comment.resolved', 'controller.feed',
    'decision.kept',
    'deploy.recorded', 'deploy.written', 'document.retired', 'github_repository.invalidated',
    'handoff.recorded',
    'issue.claimed', 'issue.closed',
    'issue.created', 'issue.deployed', 'issue.pull_request_attribution_changed',
    'issue.pull_request_closed', 'issue.released', 'issue.role_holders_changed', 'issue.updated',
    'merge_bot.group_recorded', 'merge_window.stack_lending_changed',
    'message.accepted', 'message.answered', 'message.created', 'message.deleted',
    'message.delivery', 'message.edited', 'message.withdrawn', 'plan.recorded', 'priority.updated',
    'project.access_changed', 'project.controller_changed', 'project.created', 'project.updated',
    'references.published', 'result.recorded', 'result.retracted', 'role.undelivered',
    'settings.architecture_source.updated', 'settings.project_default_assignee.updated',
    'settings.repo_project.updated', 'settings.spec_source.updated', 'step.recorded',
    'subscription.remove_requested', 'subscription.removed', 'suggestion.accepted',
    'suggestion.rejected', 'thread.follower_added', 'thread.follower_removed',
    'user_agent_state.updated', 'user_state.updated', 'user_thread_state.updated',
    'workflow.report.accepted')
    and (new.artifact_id is not null or new.type = 'artifact.renamed' or (new.issue_key is not null and new.type = 'document.retired')))
  execute function public.artifacts_history_capture();
