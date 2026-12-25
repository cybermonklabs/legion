-- The merge bot reads a Legion pull request's design readiness from Dispatch's own record of its
-- issue's approval (mergebotstore.Store.IssueApproved): the documents the project's gated steps
-- name on a root issue, each approved at its latest version, not removed and not retired. A
-- change of that record is a change Dispatch made that can change a verdict, so it journals an
-- `approval` row for each open pull request of the issue (merge_window_dispatch_rows), whose
-- insert wakes the window's evaluator:
--
--   an event of the issue that reviews, versions, removes, restores or retires one of its gate
--   documents, with the event's id and time; and
--   a change of a project's gated steps, for each root issue of the project that holds an open
--   pull request, with the project's key and Dispatch's time.
--
-- A gate document is the issue's primary document where the project gates the spec, and its
-- Verification document where it gates the criteria, as inboxsql.GateArtifactsTerms selects them
-- for a root issue. The Verification predicate leaves out the retirement test of
-- inboxsql.DocumentRolePredicate, so the retirement of a document that played the role still
-- counts. The trigger of design_gate_changes stays: deployed daemons still write publications.
--
-- Rollout: a release before this one reads no `approval` row and journals none; the window's
-- evaluator of either release judges the rows it reads. The way back is the down file.
--
-- The create trigger statement locks projects; half a second makes the migration give up first
-- rather than hold its writes (pgmigrate.LockTimeoutAttempts runs it again).
set local lock_timeout = '500ms';

create function merge_window_gate_document(p_issue text, p_artifact text) returns boolean
language sql stable as $$
    select exists (
        select 1
        from issues i
        join projects p on p.key = i.project_key
        join artifacts a on a.issue_key = i.key
        where i.key = p_issue and a.id::text = p_artifact
          and (i.parent_key is null or split_part(i.parent_key, '-', 1) <> i.project_key)
          and ((a.is_primary and ('spec' = any(p.gated_steps) or p.gated_steps = array['decisions']::text[]))
            or ((a.role = 'verification' or (a.role is null and a.slug = 'verification-md'))
              and 'criteria' = any(p.gated_steps)))
    )
$$;

create or replace function merge_window_event_rows() returns trigger language plpgsql as $$
declare
    moved jsonb := coalesce(new.payload -> 'changed', '[]'::jsonb);
begin
    if new.issue_key is null then
        return null;
    end if;
    case new.type
    when 'issue.updated' then
        if moved ?| array['rank', 'priority', 'resolved_priority', 'priority_from', 'parent'] then
            perform merge_window_dispatch_rows(array[new.issue_key], 'rank', new.id::text, new.created_at);
        end if;
        if moved ? 'external_links' then
            perform merge_window_dispatch_rows(array[new.issue_key], 'issue_link', new.id::text, new.created_at);
        end if;
    when 'issue.pull_request_attribution_changed' then
        if new.payload ->> 'repo' <> '' and new.payload ->> 'number' ~ '^[0-9]{1,9}$' then
            insert into merge_window_dispatch_changes (repo, number, kind, source_id, changed_at)
            select new.payload ->> 'repo', (new.payload ->> 'number')::integer, 'issue_link', new.id::text, new.created_at
            where exists (select from merge_window_repositories);
        end if;
    when 'result.recorded', 'result.retracted' then
        perform merge_window_dispatch_rows(array[new.issue_key, new.payload ->> 'issue'], 'result', new.id::text, new.created_at);
    when 'artifact.approved', 'artifact.changes_requested', 'artifact.version', 'document.retired' then
        if merge_window_gate_document(new.issue_key, new.payload ->> 'artifact_id') then
            perform merge_window_dispatch_rows(array[new.issue_key], 'approval', new.id::text, new.created_at);
        end if;
    when 'artifact.removed', 'artifact.restored' then
        if merge_window_gate_document(new.issue_key, new.payload -> 'artifact' ->> 'id') then
            perform merge_window_dispatch_rows(array[new.issue_key], 'approval', new.id::text, new.created_at);
        end if;
    else
        null;
    end case;
    return null;
end $$;

create function merge_window_gated_steps_rows() returns trigger language plpgsql as $$
begin
    perform merge_window_dispatch_rows(array(
        select i.key from issues i
        where i.project_key = new.key
          and (i.parent_key is null or split_part(i.parent_key, '-', 1) <> i.project_key)
          and (exists (select 1 from pull_request_heads h where h.issue_key = i.key and h.state = 'open')
            or exists (select 1 from issue_external_links l where l.issue_key = i.key
              and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$'))
    ), 'approval', new.key, clock_timestamp());
    return null;
end $$;

create trigger merge_window_gated_steps_rows after update of gated_steps on projects
    for each row when (old.gated_steps is distinct from new.gated_steps)
    execute function merge_window_gated_steps_rows();
