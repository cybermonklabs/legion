-- 20261203001004_artifact_versions_refs_one_source_trigger.up.sql
-- Every text version any build writes owes its document an index with the one-source rule
-- 20261203001000 adds. Extend the installed grammar hook rather than installing a trigger:
-- replacing its function takes no lock on artifact_versions. The trigger's predicate and
-- timing stay as 20261103205041 installed them, so a file or image version owes nothing.
-- Keep the grammar statement first: the installed forms hook runs before the grammar hook,
-- and the one-source enqueue follows both, as a separate one-source trigger would.
-- The reference drains wait out transactions present before their first seed batch, so a
-- writer that used the old function body cannot commit behind the document walk's cursor.
create or replace function refs_grammar_owe_version() returns trigger language plpgsql as $$
begin
  insert into refs_grammar_owed (kind, id, enqueued_at)
  select owed.kind, new.artifact_id, now() from unnest(array['artifact', 'scope']) as owed(kind)
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  insert into refs_one_source_owed (kind, id, enqueued_at) values ('artifact', new.artifact_id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
