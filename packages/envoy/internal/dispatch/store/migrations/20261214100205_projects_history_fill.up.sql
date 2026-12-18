-- 20261214100205_projects_history_fill.up.sql
--
-- Fills 20261214100005's projects_history with the row of each event stored before
-- 20261214100105's trigger, by that trigger's selection rule and with its columns, which are the
-- projects shadow's (dispatch://INFRA-7377, R4). `on conflict (event_id) do nothing` keeps each row
-- the trigger has written since its migration committed. The statement only reads events, so it
-- locks no table but the history (pgmigrate.TouchedTables), and it runs under the runner's
-- five-minute statement bound (pgmigrate.MigrationStatementTimeout).
insert into public.projects_history (event_id, event_seq, created_at, kind, project_key, numbered_project_key, assignee, gated_steps, default_repo, proven_sessions)
select e.id, e.seq, e.created_at, e.type, e.project_key,
       case when e.type = 'issue.created' then e.payload->>'project' end,
       case when e.type = 'settings.project_default_assignee.updated' then e.payload->>'assignee' end,
       case when e.type in ('project.created', 'project.updated') then array(select jsonb_array_elements_text(
         case jsonb_typeof(e.payload->'gated_steps') when 'array' then e.payload->'gated_steps' else '[]'::jsonb end)) end,
       case when e.type in ('project.created', 'project.updated') then e.payload->>'default_repo' end,
       (case when e.type in ('project.created', 'project.updated') and pg_input_is_valid(e.payload->>'proven_sessions', 'boolean')
         then e.payload->>'proven_sessions' end)::boolean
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
  and (e.project_key is not null or (e.type = 'issue.created' and e.payload->>'project' is not null)) is true
on conflict (event_id) do nothing;
