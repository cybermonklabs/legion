-- 20261214100212_artifacts_history_fill.up.sql
--
-- Fills 20261214100012's artifacts_history with the row of each event stored before
-- 20261214100112's trigger, by that trigger's selection rule and with its columns, which are the
-- artifacts shadow's (dispatch://INFRA-7377, R4). `on conflict (event_id) do nothing` keeps each row
-- the trigger has written since its migration committed. The statement only reads events, so it
-- locks no table but the history (pgmigrate.TouchedTables), and it runs under the runner's
-- five-minute statement bound (pgmigrate.MigrationStatementTimeout). A document id that is not a
-- uuid's own lower-case text is null, as the trigger writes it, so no stored payload fails the fill
-- and an id the shadow's text comparison matched with no document names none.
insert into public.artifacts_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, document_id, previous_name, role)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.artifact_id,
       case e.type
         when 'artifact.renamed' then (case when e.payload->'artifact'->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                            then e.payload->'artifact'->>'id' end)::uuid
         when 'document.retired' then (case when e.payload->>'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                            then e.payload->>'artifact_id' end)::uuid
       end,
       case when e.type = 'artifact.renamed' then e.payload->>'previous_name' end,
       case when e.type = 'document.retired' then e.payload->>'role' end
from public.events e
where e.type in (
    'architecture.sync_failed', 'architecture.synced', 'artifact.approved',
    'artifact.changes_requested', 'artifact.created', 'artifact.human_edited', 'artifact.removed',
    'artifact.renamed', 'artifact.restored', 'artifact.version', 'ask.anchor_refreshed',
    'ask.answered', 'ask.asked_of', 'ask.edited', 'ask.follower_added', 'ask.follower_removed',
    'ask.handed_back', 'ask.opened', 'ask.resolved', 'ask.rewrite_failed', 'ask.rewriting',
    'block.invalid', 'block.repaired', 'check.state_changed', 'child.added', 'child.removed',
    'child.status',
    'comment.anchor_refreshed', 'comment.answered', 'comment.created', 'comment.deleted',
    'comment.delivery', 'comment.edited', 'comment.reopened', 'comment.resolved', 'decision.kept',
    'deploy.recorded', 'document.retired', 'github_repository.invalidated', 'handoff.recorded',
    'issue.claimed', 'issue.closed',
    'issue.created', 'issue.deployed', 'issue.pull_request_attribution_changed',
    'issue.pull_request_closed', 'issue.released', 'issue.role_holders_changed', 'issue.updated',
    'message.accepted', 'message.answered', 'message.created', 'message.deleted',
    'message.delivery', 'message.edited', 'message.withdrawn', 'priority.updated',
    'project.access_changed', 'project.controller_changed', 'project.created', 'project.updated',
    'references.published', 'result.recorded', 'result.retracted', 'role.undelivered',
    'settings.architecture_source.updated', 'settings.project_default_assignee.updated',
    'settings.repo_project.updated', 'settings.spec_source.updated',
    'subscription.remove_requested', 'subscription.removed', 'suggestion.accepted',
    'suggestion.rejected', 'thread.follower_added', 'thread.follower_removed',
    'user_agent_state.updated', 'user_state.updated', 'user_thread_state.updated')
  and (e.artifact_id is not null or e.type = 'artifact.renamed' or (e.issue_key is not null and e.type = 'document.retired')) is true
on conflict (event_id) do nothing;
