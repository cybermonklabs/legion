-- 20261227215723_issues_handover_facts.up.sql — the three facts of each issue that tell whether a
-- person's legion label still hands the issue over (INFRA-3570).
--
-- status_seq is the seq of the issue's event that last changed its status. legion_label_seq is
-- the seq of the event that added the legion label the issue carries now, and legion_label_by is
-- that event's actor kind (`user` for a person, `session` for a session or the Legion controller,
-- `system` for Dispatch itself). They are kept in issue_handover_facts, one row per issue keyed by
-- its key; an issue with no row has all three null. The Legion daemon reads them on the issue's
-- read and on its listing row (api.issueHandoverColumns): a person's label on an issue in triage
-- hands it over while 0 < status_seq <= legion_label_seq and legion_label_by is `user`, so a later
-- status move, the person putting the issue back in triage, answers the label, and a comment or
-- any other event that changes neither status nor labels does not.
--
-- A null is unknown, never a person: the daemon gives an issue whose facts are null to the
-- controller and writes no status. Both label facts are null while the issue carries no legion
-- label. legion_label_by `unknown` with legion_label_seq null says the issue carries the label and
-- Dispatch does not know which event added it; the daemon gives it to the controller too, and the
-- API serves it as null, as it serves every fact it does not know.
--
-- The trigger issue_handover_facts keeps them, after each insert of an issue.created,
-- issue.updated or issue.closed event, in the transaction that commits the status or label change
-- and its event. Every write of status or labels appends one of those events (api/issue_patch.go,
-- api/issue_create.go, and the parent status rule's reopen), and its payload holds the issue as
-- the write left it, with `changed` naming the fields it moved. It reads the new event and the
-- issue's facts, never an earlier event: the facts are what was known before this event. So:
--   - issue.created sets status_seq to its seq and, where its labels carry legion, both label
--     facts to its seq and actor kind: a person who creates an issue in triage with the label owes
--     the handover (status_seq = legion_label_seq);
--   - an event whose `changed` names status sets status_seq to its seq;
--   - an event whose `changed` names labels: where its labels lack legion it clears both label
--     facts (known absent); where they carry legion and both facts are null, the label was absent
--     before, so this event added it, and both are set to its seq and actor kind; where they carry
--     legion and the facts are set or `unknown`, the label was there before (a reorder or another
--     label) and the facts stay. Where the event does not say which labels the issue has (no labels
--     member, or one that is neither an array nor null; every writer of d8e9c87e and later writes
--     the whole array), the label facts become unknown;
--   - any other event leaves all three alone.
-- No earlier event, however an older writer shaped it or an operator's log reset removed it, can
-- then hide a person's genuine addition or lend a person an addition that was not theirs.
-- The label is matched as Dispatch matches it elsewhere (legion.LabelSQL):
-- lower(label collate "C") = 'legion'.
--
-- The facts are a table of their own, not columns of issues, so this migration takes no lock on
-- issues above the ACCESS SHARE of its reads (store.TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation),
-- and the previous build's reads and writes of issues go on beside it. CREATE TRIGGER takes
-- events' SHARE ROW EXCLUSIVE lock, which waits for each append in flight and holds each later
-- append until this migration commits. While it waits, every append, so every issue write of the
-- previous build, queues behind its request, so it waits no longer than the migrations that lock
-- a written table for a moment do: from CREATE TRIGGER on, this file sets lock_timeout to 500 ms
-- for its own statements (20261109022248_graph_projections, store.EmbeddingsWriteCountsTriggersLockTimeout,
-- internal/pgmigrate/doc.go). A lock it cannot take in that time fails the attempt with 55P03
-- having applied nothing, and the runner tries again after its pause within its shared run budget
-- (pgmigrate.LockTimeoutRetryBudget). Once granted, the lock is held to the commit, through the
-- marking of the labelled issues below; every append waits that long.
--
-- The trigger goes live first; the facts of the issues stored before it are then written as what
-- is known before the trigger's first event on each: legion_label_by `unknown` on each issue that
-- carries legion now, and no row, the label known absent, on the rest. That read sees every write
-- whose event is in the log, since each such write committed before CREATE TRIGGER took its lock,
-- and no write still open, whose event is appended after this migration commits, through the
-- trigger, which then reads the facts as they stood before that write.
--
-- The trigger is in the database, so a write of the release before this one keeps the facts too,
-- through the same events, and a rollback of the image alone leaves them kept. The release before
-- this one reads and writes neither of this migration's tables, so it serves this schema. The
-- trigger's upsert names only issue_handover_facts; the writer already holds the issue's row lock
-- (the append's own update of last_seq), so two writes of one issue keep its facts in turn.
--
-- The facts of the issues stored before this migration are filled by store.FillIssueHandoverFacts,
-- a release pass (cmd/dispatch/release_passes.go) that runs in committed batches outside every
-- migration transaction, before this release serves (readiness.Check reads
-- issue_handover_facts_fill): status_seq where it is null, and the label facts where they are
-- still unknown, each from a whole history. issue_handover_facts_fill is its one progress row: the
-- fill is owed while the row is there, and issue_key is the last issue it filled, null before its
-- first batch. The row is seeded only where issues already holds a row; an issue whose creation is
-- still open appends its issue.created after this migration commits, and the trigger keeps its
-- facts from it. A database migrated with no issue (a fresh test database, a seeder or a loader)
-- owes no fill.
--
-- The rollback, 20261227215723_issues_handover_facts.down.sql, drops the trigger, its functions
-- and both tables, and deletes this version's row, so the next boot of a release that carries it
-- adds them again and fills them again.
create table issue_handover_facts (
    issue_key text primary key,
    status_seq bigint,
    legion_label_seq bigint,
    legion_label_by text
);

-- Whether the labels member of an issue event's payload carries the legion label. A payload whose
-- labels are null or not an array carries none.
create function issue_payload_carries_legion(labels jsonb) returns boolean
    language sql immutable parallel safe as $$
    select case when jsonb_typeof(labels) = 'array' then exists (
        select from jsonb_array_elements_text(labels) as label where lower(label collate "C") = 'legion')
    else false end
$$;

create function issue_handover_facts() returns trigger language plpgsql as $$
declare
    moved jsonb := coalesce(new.payload -> 'changed', '[]'::jsonb);
    carries boolean := issue_payload_carries_legion(new.payload -> 'labels');
    labels_said boolean := coalesce(jsonb_typeof(new.payload -> 'labels') in ('array', 'null'), false);
begin
    if new.type = 'issue.created' then
        insert into issue_handover_facts (issue_key, status_seq, legion_label_seq, legion_label_by)
        values (new.issue_key, new.seq,
                case when carries then new.seq end,
                case when carries then new.actor ->> 'kind' when not labels_said then 'unknown' end)
        on conflict (issue_key) do update
           set status_seq = excluded.status_seq,
               legion_label_seq = excluded.legion_label_seq,
               legion_label_by = excluded.legion_label_by;
        return null;
    end if;
    if not moved ?| array['status', 'labels'] then
        return null;
    end if;
    -- The values are the rule applied to an issue with no row, every fact null.
    insert into issue_handover_facts as f (issue_key, status_seq, legion_label_seq, legion_label_by)
    values (new.issue_key,
            case when moved ? 'status' then new.seq end,
            case when moved ? 'labels' and labels_said and carries then new.seq end,
            case when moved ? 'labels' and not labels_said then 'unknown'
                 when moved ? 'labels' and carries then new.actor ->> 'kind' end)
    on conflict (issue_key) do update set
        status_seq = case when moved ? 'status' then new.seq else f.status_seq end,
        legion_label_seq = case
            when not moved ? 'labels' then f.legion_label_seq
            when not labels_said or not carries then null
            when f.legion_label_seq is null and f.legion_label_by is null then new.seq
            else f.legion_label_seq end,
        legion_label_by = case
            when not moved ? 'labels' then f.legion_label_by
            when not labels_said then 'unknown'
            when not carries then null
            when f.legion_label_seq is null and f.legion_label_by is null then new.actor ->> 'kind'
            else f.legion_label_by end;
    return null;
end $$;

set local lock_timeout = '500ms';

create trigger issue_handover_facts after insert on events
    for each row
    when (new.issue_key is not null and new.type in ('issue.created', 'issue.updated', 'issue.closed'))
    execute function issue_handover_facts();

insert into issue_handover_facts (issue_key, legion_label_by)
select key, 'unknown' from public.issues
 where exists (select from unnest(labels) as label where lower(label collate "C") = 'legion');

create table issue_handover_facts_fill (
    singleton boolean primary key default true check (singleton),
    issue_key text
);

insert into issue_handover_facts_fill (singleton)
select true
 where exists (select from public.issues);
