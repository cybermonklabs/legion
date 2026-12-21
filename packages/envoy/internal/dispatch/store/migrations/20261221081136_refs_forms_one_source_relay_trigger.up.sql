-- 20261221081136_refs_forms_one_source_relay_trigger.up.sql
-- Relay every deleted refs_forms_owed row for a surviving source into refs_one_source_owed.
-- Every write of any build to a comment, an ask, an issue message or a document version owes
-- refs_forms_owed its source (20261117025901-20261117025904), and so does every delete of its
-- edges (20261117025906-20261117025910). The release before indexes that text by its own rule -
-- a mention inside an ask block under the ask as well as the document, a key written bare in code
-- as an edge - then settles refs_forms_owed and clears the rows that settle relays into the
-- Decisions, store forms and result forms queues. It knows nothing of this queue, which only a
-- build that reads each mention from one source drains, so the row relayed here stays. This build
-- clears its own relayed row in the statement after its delete from refs_forms_owed: a statement
-- trigger fires after its statement, so a delete beside that first delete would run before the
-- relay.
-- As in 20261211023100, a gone source owes no text, an issue message needs its issue, and a row
-- already owed keeps its enqueued_at. The statement trigger inserts once even for a bulk delete.
-- This migration takes refs_forms_owed's SHARE ROW EXCLUSIVE trigger lock alone, bounded by the
-- migration runner's lock timeout. It rewrites no stored row.
-- kept for one release: one-source-ref-repair
create or replace function refs_one_source_relay() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger refs_forms_owed_one_source_relay after delete on refs_forms_owed
  referencing old table as gone
  for each statement execute function refs_one_source_relay();
