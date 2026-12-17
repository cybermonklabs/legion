-- The merge window's decision journal: one row for each event that can change a pull request's
-- verdict (spec R12), with the event's own time and, once a pass of the window has judged a
-- snapshot that holds the event, when that pass decided and what it decided.
--
--   merge_window_events            one row per event and pull request. source is github for
--                                  an event GitHub sent (delivery's RecordWindowEvents writes
--                                  it, with GitHub's own time as event_at and GitHub's own
--                                  identity as source_id where the payload carries one) and
--                                  dispatch for a change Dispatch made (the triggers below
--                                  write it, with Dispatch's clock as event_at and the event's,
--                                  the design-gate change's or the staging's id as source_id).
--                                  number is 0 for a push to the default branch, which moves
--                                  every pull request's base. The decision fields stay empty
--                                  until a pass fills them: decided_at, the verdict (held, free
--                                  or unread; '' where the row names no pull request the pass
--                                  judged), changed (the verdict differs from the pull request's
--                                  decision before it, none counting as free), the holders and
--                                  the window's mergeable reading. Each insert wakes the
--                                  window's evaluator (dispatch_merge_window).
--   merge_window_decisions         the verdict of each pull request of the last snapshot a pass
--                                  judged, by repository and number, which the next pass compares
--                                  with (changed) and which a pass whose input did not change
--                                  fills the journal's new rows from.
--   merge_window_decision_inputs   the completed-input fingerprint those decisions are of.
--
-- Rollout: new tables, and triggers that write only them, which no released build reads; a
-- release before this one keeps posting as it does.
create table merge_window_events (
    id bigint generated always as identity primary key,
    repo text not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null check (number >= 0),
    head text not null default '',
    kind text not null check (kind <> ''),
    source text not null check (source in ('github', 'dispatch')),
    source_id text not null default '',
    event_at timestamptz not null,
    recorded_at timestamptz not null default clock_timestamp(),
    decided_at timestamptz,
    verdict text not null default '' check (verdict in ('', 'held', 'free', 'unread')),
    changed boolean not null default false,
    holders jsonb not null default '[]',
    mergeable text not null default ''
);

-- A redelivered event writes no second row.
create unique index merge_window_events_once on merge_window_events (repo, source, kind, number, head, source_id, event_at);
create index merge_window_events_undecided on merge_window_events (repo, id) where decided_at is null;
create index merge_window_events_day on merge_window_events (repo, event_at, id);

create table merge_window_decisions (
    repo text not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    verdict text not null check (verdict in ('held', 'free', 'unread')),
    holders jsonb not null default '[]',
    mergeable text not null default '',
    primary key (repo, number)
);

create table merge_window_decision_inputs (
    repo text primary key,
    input text not null,
    decided_at timestamptz not null
);

create function merge_window_events_notify() returns trigger language plpgsql as $$
begin
    if exists (select from added) then
        perform pg_notify('dispatch_merge_window', '');
    end if;
    return null;
end $$;

create trigger merge_window_events_notify after insert on merge_window_events
    referencing new table as added for each statement execute function merge_window_events_notify();

-- merge_window_issue_pulls(p_issue) is each open pull request of a repository the window reads
-- (merge_window_repositories) that p_issue holds, at its head: one whose head row names the
-- issue, and one whose head row names none and whose URL the issue's external links name, the
-- link the window ranks such a pull request by (delivery's windowIssueKey).
create function merge_window_issue_pulls(p_issue text) returns table (repo text, number integer, head text)
language sql stable as $$
    select w.repo, h.number, h.head_sha
    from pull_request_heads h join merge_window_repositories w on lower(w.repo) = lower(h.repo)
    where h.issue_key = p_issue and h.state = 'open'
    union
    select w.repo, h.number, h.head_sha
    from issue_external_links l
    join pull_request_heads h on h.issue_key is null and h.state = 'open'
        and lower(l.url) = lower('https://github.com/' || h.repo || '/pull/' || h.number)
    join merge_window_repositories w on lower(w.repo) = lower(h.repo)
    where l.issue_key = p_issue
$$;

-- merge_window_dispatch_rows journals one Dispatch change of kind, of the issues p_issues, for
-- each open pull request they hold (merge_window_issue_pulls), with p_source_id and Dispatch's
-- time p_at.
create function merge_window_dispatch_rows(p_issues text[], p_kind text, p_source_id text, p_at timestamptz)
returns void language sql as $$
    insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
    select distinct p.repo, p.number, p.head, p_kind, 'dispatch', p_source_id, p_at
    from unnest(p_issues) as i (issue)
    cross join lateral merge_window_issue_pulls(i.issue) p
    where i.issue is not null
    on conflict do nothing
$$;

-- An event of an issue journals a change of rank (its board rank, its priority, the priority it
-- inherits or its parent), of issue link (its external links, or a pull request's attribution to
-- an issue) or of result (a result recorded or retracted, for the issue whose check it is and the
-- issue that recorded it).
create function merge_window_event_rows() returns trigger language plpgsql as $$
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
        insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
        select w.repo, h.number, h.head_sha, 'issue_link', 'dispatch', new.id::text, new.created_at
        from pull_request_heads h join merge_window_repositories w on lower(w.repo) = lower(h.repo)
        where lower(h.repo) = lower(new.payload ->> 'repo') and h.number::text = new.payload ->> 'number' and h.state = 'open'
        on conflict do nothing;
    when 'result.recorded', 'result.retracted' then
        perform merge_window_dispatch_rows(array[new.issue_key, new.payload ->> 'issue'], 'result', new.id::text, new.created_at);
    else
        null;
    end case;
    return null;
end $$;

create trigger merge_window_event_rows after insert on events
    for each row execute function merge_window_event_rows();

create function merge_window_design_gate_rows() returns trigger language plpgsql as $$
begin
    perform merge_window_dispatch_rows(array[new.issue], 'design_gate', new.id::text, new.changed_at);
    return null;
end $$;

create trigger merge_window_design_gate_rows after insert on design_gate_changes
    for each row execute function merge_window_design_gate_rows();

-- A staging of the merge bot journals group_started for each member when it starts, and
-- group_ended for each member when it ends, with the staging's id.
create function merge_window_group_rows() returns trigger language plpgsql as $$
declare
    kind text := 'group_started';
    at timestamptz := new.started_at;
begin
    if tg_op = 'UPDATE' then
        if old.ended_at is not null or new.ended_at is null then
            return null;
        end if;
        kind := 'group_ended';
        at := new.ended_at;
    end if;
    insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
    select new.repo, (m ->> 'number')::integer, coalesce(m ->> 'head', ''), kind, 'dispatch', new.id::text, at
    from jsonb_array_elements(new.members) m
    on conflict do nothing;
    return null;
end $$;

create trigger merge_window_group_rows after insert or update of ended_at on merge_bot_stagings
    for each row execute function merge_window_group_rows();
