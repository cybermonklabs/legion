package store

// historyEveryType is the when list of the triggers of issues_history, projects_history and
// artifacts_history (20261214100101, 20261214100105 and 20261214100112): every type of
// contracts.DispatchEventTypes when those migrations were written. It is a list of its own, not
// contracts.DispatchEventTypes, because the fill selects exactly what the trigger in force
// selects, and a type added to contracts later gets a row only once a migration replaces those
// triggers (README.md, typed history).
const historyEveryType = `
    'access_group.changed',
    'architecture.sync_failed', 'architecture.synced', 'artifact.approved',
    'artifact.changes_requested', 'artifact.created', 'artifact.human_edited', 'artifact.removed',
    'artifact.renamed', 'artifact.restored', 'artifact.version', 'ask.anchor_refreshed',
    'ask.answered', 'ask.asked_of', 'ask.edited', 'ask.follower_added', 'ask.follower_removed',
    'ask.handed_back', 'ask.opened', 'ask.resolved', 'ask.rewrite_failed', 'ask.rewriting',
    'block.invalid', 'block.repaired', 'check.state_changed', 'child.added', 'child.removed',
    'child.status',
    'comment.anchor_refreshed', 'comment.answered', 'comment.created', 'comment.deleted',
    'comment.delivery', 'comment.edited', 'comment.reopened', 'comment.resolved', 'decision.kept',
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
    'user_agent_state.updated', 'user_state.updated', 'user_thread_state.updated'`

// historyFillWrites is each history fill's write statement, by entity: the rows of the events
// whose id is between $1 and $2, selected by the entity's trigger's when list and owner predicate
// and typed as that trigger types them, which are the entity's payload shadow's columns. Each
// casts a payload value as the trigger casts it, a CASE that yields the text only where
// pg_input_is_valid passes and the text names no time relative to the clock, so no stored payload
// makes the statement raise. `on conflict (event_id) do nothing` keeps each row the trigger has
// written since its migration committed.
var historyFillWrites = map[string]string{
	"issues": `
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
where e.id between $1 and $2
  and e.type in (` + historyEveryType + `)
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing`,

	"issue_links": `
insert into public.issue_links_history (event_id, event_seq, created_at, kind, issue_key, target_keys)
select e.id, e.seq, e.created_at, e.type, e.issue_key,
       array(select b.target_key from jsonb_array_elements_text(
         case jsonb_typeof(e.payload->'blocked_by') when 'array' then e.payload->'blocked_by' else '[]'::jsonb end)
         with ordinality as b(target_key, position) order by b.position)
from public.events e
where e.id between $1 and $2
  and e.type in ('issue.created', 'issue.updated', 'issue.closed')
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing`,

	"issue_external_links": `
insert into public.issue_external_links_history (event_id, event_seq, created_at, kind, issue_key, urls, kinds)
select e.id, e.seq, e.created_at, e.type, e.issue_key,
       array(select x.link->>'url' from jsonb_array_elements(
         case jsonb_typeof(e.payload->'external_links') when 'array' then e.payload->'external_links' else '[]'::jsonb end)
         with ordinality as x(link, position) order by x.position),
       array(select x.link->>'kind' from jsonb_array_elements(
         case jsonb_typeof(e.payload->'external_links') when 'array' then e.payload->'external_links' else '[]'::jsonb end)
         with ordinality as x(link, position) order by x.position)
from public.events e
where e.id between $1 and $2
  and e.type in ('issue.created', 'issue.updated', 'issue.closed')
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing`,

	"issue_components": `
insert into public.issue_components_history (event_id, event_seq, created_at, kind, issue_key, mode, reason, inherited_from)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.payload->'components'->>'mode',
       e.payload->'components'->>'reason', e.payload->'components'->>'inherited_from'
from public.events e
where e.id between $1 and $2
  and e.type in ('issue.created', 'issue.updated', 'issue.closed')
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing`,

	"projects": `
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
where e.id between $1 and $2
  and e.type in (` + historyEveryType + `)
  and (e.project_key is not null or (e.type = 'issue.created' and e.payload->>'project' is not null)) is true
on conflict (event_id) do nothing`,

	"asks": `
insert into public.asks_history (event_id, event_seq, created_at, kind, item_id, question, options, multiple, urgency, anchor,
                                 state, answer, resolution, edited_at, approval, block_id, block_artifact_id, asked_of,
                                 asked_of_by, asked_of_at)
select e.id, e.seq, e.created_at, e.type, e.payload->>'id', s.payload->>'question', s.payload->'options',
       (case when pg_input_is_valid(s.payload->>'multiple', 'boolean') then s.payload->>'multiple' end)::boolean,
       s.payload->>'urgency', s.payload->'anchor', s.payload->>'state', s.payload->'answer', s.payload->'resolution',
       (case when pg_input_is_valid(s.payload->>'edited_at', 'timestamptz')
                  and s.payload->>'edited_at' !~* '(now|today|tomorrow|yesterday)'
             then s.payload->>'edited_at' end)::timestamptz,
       s.payload->'approval', s.payload->>'block_id',
       (case when pg_input_is_valid(s.payload->'block_artifact'->>'id', 'uuid') then s.payload->'block_artifact'->>'id' end)::uuid,
       s.payload->>'asked_of', s.payload->>'asked_of_by',
       (case when pg_input_is_valid(s.payload->>'asked_of_at', 'timestamptz')
                  and s.payload->>'asked_of_at' !~* '(now|today|tomorrow|yesterday)'
             then s.payload->>'asked_of_at' end)::timestamptz
from public.events e
cross join lateral (select case when e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back',
                                                'ask.asked_of', 'ask.anchor_refreshed')
                               then e.payload end as payload) s
where e.id between $1 and $2
  and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of',
                 'ask.anchor_refreshed', 'comment.created', 'comment.answered')
  and (e.payload->>'id' is not null) is true
on conflict (event_id) do nothing`,

	"ask_followers": `
insert into public.ask_followers_history (event_id, event_seq, created_at, kind, item_id, author_kind, author_id, ask_id, session_id)
select e.id, e.seq, e.created_at, e.type,
       case when e.type not in ('ask.follower_added', 'ask.follower_removed') then e.payload->>'id' end,
       case when e.type not in ('ask.follower_added', 'ask.follower_removed') then e.payload->'author'->>'kind' end,
       case when e.type not in ('ask.follower_added', 'ask.follower_removed') then e.payload->'author'->>'id' end,
       case when e.type in ('ask.follower_added', 'ask.follower_removed') then e.payload->>'ask_id' end,
       case when e.type in ('ask.follower_added', 'ask.follower_removed') then e.payload->>'session_id' end
from public.events e
where e.id between $1 and $2
  and e.type in ('ask.opened', 'ask.follower_added', 'ask.follower_removed', 'comment.created', 'comment.answered')
  and (e.payload->>'id' is not null or e.payload->>'ask_id' is not null) is true
on conflict (event_id) do nothing`,

	// body is taken where the comments shadow takes the body an event left: the comment's row where
	// no edit or delete follows the event, else the post_body_history row the next one kept, else
	// the payload's body, '' where the payload holds only its first part (reason T). The replaced
	// columns copy each post_body_history row of a comment once, onto one of its edits and deletes,
	// paired from the newest: the n-th newest row onto the n-th newest edit or delete, as the
	// trigger copies the newest row onto each, so the trigger's copies and the fill's never take one
	// row twice. Edits made before post_body_history began kept no row and are the oldest, so they
	// take none. The shadow reads the copies in their own (edited_at, id) order, so the pairing
	// decides no answer. The later edits and deletes are read over every event, not the range's
	// alone. The comment's id is a uuid only where it is a uuid's own lower-case text, as the
	// shadow's text comparison matched it.
	"comments": `
insert into public.comments_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, comment_id, anchor, resolved,
    suggestion, resolved_by, resolved_at, edited_at, body_truncated, payload_body, body, replaced_body, replaced_edited_at, replaced_id)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.artifact_id, post.id, e.payload->'anchor',
       (case when pg_input_is_valid(e.payload->>'resolved', 'boolean') then e.payload->>'resolved' end)::boolean,
       e.payload->'suggestion', e.payload->'resolved_by',
       (case when pg_input_is_valid(e.payload->>'resolved_at', 'timestamptz')
                  and e.payload->>'resolved_at' !~* '(now|today|tomorrow|yesterday)'
             then e.payload->>'resolved_at' end)::timestamptz,
       (case when pg_input_is_valid(e.payload->>'edited_at', 'timestamptz')
                  and e.payload->>'edited_at' !~* '(now|today|tomorrow|yesterday)'
             then e.payload->>'edited_at' end)::timestamptz,
       post.truncated, e.payload->>'body',
       coalesce(case when later.id is null then (select c.body from public.comments c where c.id = post.id)
                     else (select h.body from public.post_body_history h where h.comment_id = post.id
                           order by h.edited_at desc, h.id desc offset later.after limit 1) end,
                case when post.truncated then '' else coalesce(e.payload->>'body', '') end),
       replaced.body, replaced.edited_at, replaced.id
from public.events e
cross join lateral (
  select (case when e.payload->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
               then e.payload->>'id' end)::uuid as id,
         coalesce((case when pg_input_is_valid(e.payload->>'body_truncated', 'boolean')
                        then e.payload->>'body_truncated' end)::boolean, false) as truncated
) post
left join lateral (
  select n.id, (select count(*) from public.events x
                where x.payload->>'id' = e.payload->>'id' and x.type in ('comment.edited', 'comment.deleted') and x.id > n.id) as after
  from public.events n
  where n.payload->>'id' = e.payload->>'id' and n.type in ('comment.edited', 'comment.deleted') and n.id > e.id
  order by n.id limit 1
) later on true
left join lateral (
  select h.id, h.body, h.edited_at from public.post_body_history h
  where h.comment_id = post.id and e.type in ('comment.edited', 'comment.deleted')
  order by h.edited_at desc, h.id desc
  offset (select count(*) from public.events x
          where x.payload->>'id' = e.payload->>'id' and x.type in ('comment.edited', 'comment.deleted') and x.id > e.id)
  limit 1
) replaced on true
where e.id between $1 and $2
  and e.type in (
    'comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
    'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
  and (e.payload->>'id' is not null) is true
on conflict (event_id) do nothing`,

	// The messages' body and replaced columns are taken as the comments' are, from the message's
	// row and its post_body_history rows.
	"messages": `
insert into public.messages_history (event_id, event_seq, created_at, kind, issue_key, message_id, edited_at, body_truncated,
    payload_body, body, replaced_body, replaced_edited_at, replaced_id)
select e.id, e.seq, e.created_at, e.type, e.issue_key, post.id,
       (case when pg_input_is_valid(e.payload->>'edited_at', 'timestamptz')
                  and e.payload->>'edited_at' !~* '(now|today|tomorrow|yesterday)'
             then e.payload->>'edited_at' end)::timestamptz,
       post.truncated, e.payload->>'body',
       coalesce(case when later.id is null then (select m.body from public.messages m where m.id = post.id)
                     else (select h.body from public.post_body_history h where h.message_id = post.id
                           order by h.edited_at desc, h.id desc offset later.after limit 1) end,
                case when post.truncated then '' else coalesce(e.payload->>'body', '') end),
       replaced.body, replaced.edited_at, replaced.id
from public.events e
cross join lateral (
  select (case when e.payload->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
               then e.payload->>'id' end)::uuid as id,
         coalesce((case when pg_input_is_valid(e.payload->>'body_truncated', 'boolean')
                        then e.payload->>'body_truncated' end)::boolean, false) as truncated
) post
left join lateral (
  select n.id, (select count(*) from public.events x
                where x.payload->>'id' = e.payload->>'id' and x.type in ('message.edited', 'message.deleted') and x.id > n.id) as after
  from public.events n
  where n.payload->>'id' = e.payload->>'id' and n.type in ('message.edited', 'message.deleted') and n.id > e.id
  order by n.id limit 1
) later on true
left join lateral (
  select h.id, h.body, h.edited_at from public.post_body_history h
  where h.message_id = post.id and e.type in ('message.edited', 'message.deleted')
  order by h.edited_at desc, h.id desc
  offset (select count(*) from public.events x
          where x.payload->>'id' = e.payload->>'id' and x.type in ('message.edited', 'message.deleted') and x.id > e.id)
  limit 1
) replaced on true
where e.id between $1 and $2
  and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
  and (e.payload->>'id' is not null) is true
on conflict (event_id) do nothing`,

	// The comment's id and the attempt are a uuid and an integer only where each is that type's
	// own text, as the shadow's text comparison matched them.
	"comment_deliveries": `
insert into public.comment_deliveries_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, comment_id, target,
    attempt, delivery, session_id, state, error, reply_id, duplicate)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.artifact_id,
       (case when named.comment ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then named.comment end)::uuid,
       named.receipt->>'target',
       (case when named.receipt->>'attempt' ~ '^(0|-?[1-9][0-9]*)$' and pg_input_is_valid(named.receipt->>'attempt', 'integer')
             then named.receipt->>'attempt' end)::integer,
       named.receipt->>'delivery', named.receipt->>'session_id', named.receipt->>'state', named.receipt->>'error',
       (case when pg_input_is_valid(named.receipt->>'reply_id', 'uuid') then named.receipt->>'reply_id' end)::uuid,
       (case when pg_input_is_valid(named.receipt->>'duplicate', 'boolean') then named.receipt->>'duplicate' end)::boolean
from public.events e
cross join lateral (
  select case when e.type = 'comment.delivery' then e.payload->>'comment_id' else e.payload->>'id' end as comment,
         case when e.type = 'comment.delivery' then e.payload end as receipt
) named
where e.id between $1 and $2
  and e.type in ('comment.delivery', 'comment.created', 'comment.answered')
  and (e.issue_key is not null or e.artifact_id is not null or e.payload->>'id' is not null) is true
on conflict (event_id) do nothing`,

	// The message's id and the attempt are typed as the comment deliveries' are.
	"message_deliveries": `
insert into public.message_deliveries_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, project_key, message_id,
    attempt, delivery, session_id, state, error, duplicate)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.artifact_id, e.project_key,
       (case when e.payload->>'message_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
             then e.payload->>'message_id' end)::uuid,
       (case when e.payload->>'attempt' ~ '^(0|-?[1-9][0-9]*)$' and pg_input_is_valid(e.payload->>'attempt', 'integer')
             then e.payload->>'attempt' end)::integer,
       e.payload->>'delivery', e.payload->>'session_id', e.payload->>'state', e.payload->>'error',
       (case when pg_input_is_valid(e.payload->>'duplicate', 'boolean') then e.payload->>'duplicate' end)::boolean
from public.events e
where e.id between $1 and $2
  and e.type in ('message.delivery')
  and (e.issue_key is not null or (e.issue_key is null and e.seq = 0 and e.artifact_id is null and e.project_key is null)) is true
on conflict (event_id) do nothing`,

	// A document id that is not a uuid's own lower-case text is null, as the trigger writes it, so
	// an id the shadow's text comparison matched with no document names none.
	"artifacts": `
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
where e.id between $1 and $2
  and e.type in (` + historyEveryType + `)
  and (e.artifact_id is not null or e.type = 'artifact.renamed' or (e.issue_key is not null and e.type = 'document.retired')) is true
on conflict (event_id) do nothing`,
}
