-- 20261214100201_issues_history_fill.up.sql
--
-- Fills 20261214100001's issues_history with the row of each event stored before
-- 20261214100101's trigger, by that trigger's selection rule and with its columns, which are the
-- issues shadow's. `on conflict (event_id) do nothing` keeps each row the trigger has written since
-- its migration committed. The statement only reads events, so it locks no table but the history
-- (pgmigrate.TouchedTables), and it runs under the runner's five-minute statement bound
-- (pgmigrate.MigrationStatementTimeout).
insert into public.issues_history (event_id, event_seq, created_at, kind, issue_key, title, status, labels, parent_key, route,
                                   updated_at, closed_at, rank, priority, assignee, claimed_by, claimed_at, repo, due_date)
select e.id, e.seq, e.created_at, e.type, e.issue_key,
       p.state->>'title', p.state->>'status',
       case when p.state is not null then array(select jsonb_array_elements_text(
         case jsonb_typeof(p.state->'labels') when 'array' then p.state->'labels' else '[]'::jsonb end)) end,
       p.state->>'parent', p.state->>'route',
       (case when pg_input_is_valid(p.state->>'updated_at', 'timestamptz')
                  and (p.state->>'updated_at') !~* '(now|today|tomorrow|yesterday)' then p.state->>'updated_at' end)::timestamptz,
       (case when pg_input_is_valid(p.state->>'closed_at', 'timestamptz')
                  and (p.state->>'closed_at') !~* '(now|today|tomorrow|yesterday)' then p.state->>'closed_at' end)::timestamptz,
       p.state->>'rank',
       (case when pg_input_is_valid(p.state->>'priority', 'smallint') then p.state->>'priority' end)::smallint,
       p.state->>'assignee', p.claim->'actor',
       (case when pg_input_is_valid(p.claim->>'at', 'timestamptz')
                  and (p.claim->>'at') !~* '(now|today|tomorrow|yesterday)' then p.claim->>'at' end)::timestamptz,
       p.state->>'repo',
       (case when pg_input_is_valid(p.state->>'due_date', 'date')
                  and (p.state->>'due_date') !~* '(now|today|tomorrow|yesterday)' then p.state->>'due_date' end)::date
from public.events e
cross join lateral (
  select case when e.type in ('issue.created', 'issue.updated', 'issue.closed') then e.payload end as state,
         case when e.type in ('issue.created', 'issue.updated', 'issue.closed', 'issue.claimed', 'issue.released')
              then e.payload->'claim' end as claim) p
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
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing;
