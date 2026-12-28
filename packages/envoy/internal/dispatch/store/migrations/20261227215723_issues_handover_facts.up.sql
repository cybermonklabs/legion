-- 20261227215723_issues_handover_facts.up.sql — the three facts on each issue's row that tell
-- whether a person's legion label still hands the issue over (INFRA-3570).
--
-- status_seq is the seq of the issue's event that last changed its status. legion_label_seq is
-- the seq of the event that added the legion label the issue carries now, and legion_label_by is
-- that event's actor kind (`user` for a person, `session` for a session or the Legion controller,
-- `system` for Dispatch itself). The Legion daemon reads them on the issue's read and on its
-- listing row: a person's label on an issue in triage hands it over while
-- 0 < status_seq <= legion_label_seq and legion_label_by is `user`, so a later status move, the
-- person putting the issue back in triage, answers the label, and a comment or any other event
-- that changes neither status nor labels does not.
--
-- A null is unknown, never a person: the daemon gives an issue whose facts are null to the
-- controller and writes no status. The label facts are null too while the issue carries no legion
-- label.
--
-- The trigger issue_handover_facts keeps them, after each insert of an issue.created,
-- issue.updated or issue.closed event, in the transaction that commits the status or label change
-- and its event. Every write of status or labels appends one of those events (api/issue_patch.go,
-- api/issue_create.go, and the parent status rule's reopen), and its payload holds the issue as
-- the write left it, with `changed` naming the fields it moved. So:
--   - issue.created sets status_seq to its seq and, where its labels carry legion, both label
--     facts to its seq and actor kind: a person who creates an issue in triage with the label owes
--     the handover (status_seq = legion_label_seq);
--   - an event whose `changed` names status sets status_seq to its seq;
--   - an event whose `changed` names labels and whose labels lack legion clears both label facts;
--     one whose labels carry legion sets them to its seq and actor kind only where the issue's
--     previous issue.created, issue.updated or issue.closed event carried no legion (its labels an
--     array without legion, or a JSON null: an added label), leaves them where it carried legion
--     (a reorder or another label), and clears them where that event does not say which labels the
--     issue had (no labels member, or one that is neither an array nor null, which an older writer
--     may have left; every writer of d8e9c87e and later writes the whole array) or where no previous such
--     event exists, which only a seeded issue lacks: no event then says the label was added, so the
--     facts are unknown and the daemon gives the issue to the controller;
--   - any other event leaves all three alone.
-- The label is matched as Dispatch matches it elsewhere (legion.LabelSQL):
-- lower(label collate "C") = 'legion'.
--
-- The trigger is in the database, so a write of the release before this one keeps the facts too,
-- through the same events, and a rollback of the image alone leaves them kept. The release before
-- this one names its own columns of issues in every read and write, so it serves this schema.
--
-- The trigger runs after the insert's statement, whose own common table expression has already
-- moved the issue's last_seq; its update names only the three columns, and no trigger of issues
-- fires on an update of only them. The previous event's read uses events_issue_state, one probe.
--
-- The three columns are nullable with no default and no check, so the ALTER writes only the
-- catalog and holds issues' ACCESS EXCLUSIVE lock for the catalog write alone; creating the
-- trigger takes events' SHARE ROW EXCLUSIVE lock until this migration commits. The runner's
-- lock_timeout (pgmigrate.LockTimeout) bounds each wait.
--
-- The facts of the issues stored before this migration are null until store.FillIssueHandoverFacts
-- fills them, a release pass (cmd/dispatch/release_passes.go) that runs in committed batches
-- outside every migration transaction, before this release serves (readiness.Check reads
-- issue_handover_facts_fill). issue_handover_facts_fill is its one progress row: the fill is owed
-- while the row is there, and issue_key is the last issue it filled, null before its first batch.
-- The row is seeded only where issues already holds a row. That is exact: the ALTER holds issues'
-- ACCESS EXCLUSIVE lock to this migration's end, so no issue is added between the check and the
-- trigger going live, and a database migrated with no issue (a fresh test database, a seeder or a
-- loader) owes no fill, its trigger keeping the facts from its first event.
--
-- The rollback, 20261227215723_issues_handover_facts.down.sql, drops the trigger, its functions,
-- the fill's row and the three columns, and deletes this version's row, so the next boot of a
-- release that carries it adds them again, null, and fills them again.
alter table issues
  add column status_seq bigint,
  add column legion_label_seq bigint,
  add column legion_label_by text;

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
    previous_labels jsonb;
    label_added boolean := false;
    label_unknown boolean := false;
begin
    if new.type = 'issue.created' then
        update issues set status_seq = new.seq,
            legion_label_seq = case when carries then new.seq end,
            legion_label_by = case when carries then new.actor ->> 'kind' end
        where key = new.issue_key;
        return null;
    end if;
    if not moved ?| array['status', 'labels'] then
        return null;
    end if;
    if moved ? 'labels' and carries then
        select previous.payload -> 'labels' into previous_labels
        from events previous
        where previous.issue_key = new.issue_key and previous.seq < new.seq
          and previous.type in ('issue.created', 'issue.updated', 'issue.closed')
        order by previous.seq desc
        limit 1;
        if previous_labels is null or jsonb_typeof(previous_labels) not in ('array', 'null') then
            label_unknown := true;
        else
            label_added := not issue_payload_carries_legion(previous_labels);
        end if;
    end if;
    update issues set
        status_seq = case when moved ? 'status' then new.seq else status_seq end,
        legion_label_seq = case
            when not moved ? 'labels' then legion_label_seq
            when not carries then null
            when label_unknown then null
            when label_added then new.seq
            else legion_label_seq end,
        legion_label_by = case
            when not moved ? 'labels' then legion_label_by
            when not carries then null
            when label_unknown then null
            when label_added then new.actor ->> 'kind'
            else legion_label_by end
    where key = new.issue_key;
    return null;
end $$;

create trigger issue_handover_facts after insert on events
    for each row
    when (new.issue_key is not null and new.type in ('issue.created', 'issue.updated', 'issue.closed'))
    execute function issue_handover_facts();

create table issue_handover_facts_fill (
    singleton boolean primary key default true check (singleton),
    issue_key text
);

insert into issue_handover_facts_fill (singleton)
select true
 where exists (select from public.issues);
