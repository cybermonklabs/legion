-- The merge window's decision journal: one row for each event that can change a pull request's
-- verdict (spec R12), with the event's own time and, once a pass of the window has judged a
-- snapshot that holds the event, when that pass decided and what it decided.
--
--   merge_window_events            one row per event and pull request. source is github for
--                                  an event GitHub sent (delivery's RecordWindowEvents writes
--                                  it, with GitHub's own time as event_at and GitHub's own
--                                  identity as source_id where the payload carries one) and
--                                  dispatch for a change Dispatch made, with Dispatch's clock as
--                                  event_at and, as source_id, the id of the event, of the
--                                  design-gate change, of the written workflow node (a plan or
--                                  an acceptance run, kind result) or of the staging: a
--                                  staging's trigger below writes its rows, and each pass of the
--                                  window's evaluator writes the others from
--                                  merge_window_dispatch_changes.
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
--   merge_window_dispatch_changes  each change Dispatch made of an issue (issue) or of one pull
--                                  request's issue link (repo, number) that the journal holds a
--                                  row of for each open pull request it touches: its kind,
--                                  source_id and Dispatch's time. The trigger of the change's own
--                                  write inserts it, and reads only whether the window has read
--                                  any repository (merge_window_repositories), so that write does
--                                  not depend on the window's other tables, and a Dispatch whose
--                                  window never ran, which runs no evaluator to take the rows,
--                                  records none; each pass of the evaluator turns the rows into
--                                  journal rows and deletes them before it reads the journal.
--                                  This migration's merge_window_journal_dispatch_changes did
--                                  that; since 20261221220000 the pass calls that migration's
--                                  merge_window_journal_claimed_dispatch_changes, and the older
--                                  function only calls it. Each insert wakes the evaluator.
--
-- Rollout: new tables, and triggers that write only them, which no released build reads; a
-- release before this one keeps posting as it does. Such a release, after a rollback, neither
-- journals nor prunes, so while it runs a window's Dispatch changes stay in
-- merge_window_dispatch_changes; this release's next pass journals them, and its prune
-- (mergewindow.RunJournalPrune) deletes those older than a day.
--
-- The create trigger statements lock events, design_gate_changes, workflow_nodes and
-- merge_bot_stagings in that order, each held to the commit while the next is waited for, so
-- every write of a locked table waits behind this migration. Half a second makes the migration
-- give up first (55P03, nothing applied) rather than hold those writes or close a deadlock with a
-- writer of two of them; the runner applies it again within the run's retry budget
-- (pgmigrate.RetryLockTimeouts, pgmigrate.LockTimeoutRetryBudget), as
-- 20261101182522_search_term_queue_triggers.up.sql explains.
-- replaces: 20261217165232_merge_window_events.up.sql sha256:b9cd9453a971b1a258dd7ebdbc7692053c05e074fadf127f33273df8e7177990
set local lock_timeout = '500ms';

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
-- The prune of rows past the journal's life, of every repository (mergewindow.PruneJournal).
create index merge_window_events_age on merge_window_events (event_at);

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

create trigger merge_window_events_notify after insert on merge_window_events
    referencing new table as changed for each statement execute function merge_window_notify();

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

create table merge_window_dispatch_changes (
    id bigint generated always as identity primary key,
    issue text,
    repo text,
    -- squawk-ignore prefer-bigint-over-int
    number integer,
    kind text not null,
    source_id text not null,
    changed_at timestamptz not null
);

create trigger merge_window_dispatch_changes_notify after insert on merge_window_dispatch_changes
    referencing new table as changed for each statement execute function merge_window_notify();

-- merge_window_dispatch_rows records one Dispatch change of kind, of the issues p_issues, with
-- p_source_id and Dispatch's time p_at, for the evaluator's next pass to journal, where the window
-- has read a repository.
create function merge_window_dispatch_rows(p_issues text[], p_kind text, p_source_id text, p_at timestamptz)
returns void language sql as $$
    insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at)
    select distinct i.issue, p_kind, p_source_id, p_at
    from unnest(p_issues) as i (issue)
    where i.issue is not null and exists (select from merge_window_repositories)
$$;

-- merge_window_journal_dispatch_changes journals each recorded Dispatch change for each open pull
-- request it touches, at that pull request's head: an issue's for each pull request the issue
-- holds (merge_window_issue_pulls), and a pull request's link for that pull request. It deletes
-- the changes it journals; a change committed after its statement began waits for the next call.
create function merge_window_journal_dispatch_changes() returns void language sql as $$
    with taken as (
        delete from merge_window_dispatch_changes returning issue, repo, number, kind, source_id, changed_at)
    insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
    select distinct p.repo, p.number, p.head, t.kind, 'dispatch', t.source_id, t.changed_at
    from taken t cross join lateral merge_window_issue_pulls(t.issue) p
    where t.issue is not null
    union
    select w.repo, h.number, h.head_sha, t.kind, 'dispatch', t.source_id, t.changed_at
    from taken t
    join pull_request_heads h on lower(h.repo) = lower(t.repo) and h.number = t.number and h.state = 'open'
    join merge_window_repositories w on lower(w.repo) = lower(h.repo)
    where t.issue is null
    on conflict do nothing
$$;

-- An event of an issue records a change of rank (its board rank, its priority, the priority it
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
        if new.payload ->> 'repo' <> '' and new.payload ->> 'number' ~ '^[0-9]{1,9}$' then
            insert into merge_window_dispatch_changes (repo, number, kind, source_id, changed_at)
            select new.payload ->> 'repo', (new.payload ->> 'number')::integer, 'issue_link', new.id::text, new.created_at
            where exists (select from merge_window_repositories);
        end if;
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

-- A write of an issue's plan, or of a run of one of its acceptance steps, records a change of
-- result, with the node's id: the merge bot reads an issue's acceptance:owner runs of its newest
-- plan as a readiness fact (api.GateReader.ResultsAt), and neither write appends an event
-- (workflowstore.NoEvent). Each write that sets an attribute updates the node's attributes, which
-- hold its issue and its role.
create function merge_window_workflow_rows() returns trigger language plpgsql as $$
begin
    if new.kind = 'plan' or new.kind = 'step' and new.attributes ->> 'role' = 'acceptance' then
        perform merge_window_dispatch_rows(array[new.attributes ->> 'issue'], 'result', new.id, clock_timestamp());
    end if;
    return null;
end $$;

create trigger merge_window_workflow_rows after update of attributes on workflow_nodes
    for each row execute function merge_window_workflow_rows();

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
