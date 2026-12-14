-- 20261214090324_capture_lifetime_guards.up.sql
--
-- The lifetime of a capture row (20261214090207_capture_records): while its owner row stands, the
-- row keeps its payload and its binding. The owner of a version source and of a classification is
-- the artifact_versions row of its version, that of a Keep input the decision_keeps row of its
-- Keep, and that of a review capture and of a carry witness the artifact_reviews row of its review.
-- A document a delete has marked (artifact_deletions) keeps its rows, so its owners still stand.
--
--   - An update may change only a digest and its (P, S) revision, the re-derivation of a version
--     source's content digest or a Keep input's DecisionContentDigest at a later revision; any
--     other update is refused while the owner stands. Each update trigger's WHEN clause compares
--     the whole row but those columns, so a column a later migration adds is held too, and a
--     digest-only update runs no trigger.
--   - A delete is refused while the owner stands, except that a Keep input may be deleted where
--     its own transaction replaced it: the Keep invalidation triggers
--     (20261214090400_decision_keep_invalidation) owed the Keep in this transaction, or this
--     transaction wrote the Keep's new input.
--
-- Each guard is a constraint trigger deferred to the commit. It uses OLD only to find the owner
-- and judges the database as the commit leaves it, so a delete of the owner and its capture rows in
-- one transaction commits whatever their order: a physical removal of a document, and e2e/seed.ts's
-- reset, which deletes every table of its closure as sibling deletes of one statement, where a
-- check inside the statement would find the partner row still there. A delete of the owner alone
-- leaves the capture row an orphan, which a later delete removes. No guard writes a row.
--
-- The refusal is integrity_constraint_violation (SQLSTATE 23000), naming the trigger as its
-- constraint.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on each capture table, which only this change
-- writes; no existing table is locked.
create function artifact_version_sources_lifetime() returns trigger language plpgsql as $$
begin
  if exists (select 1 from public.artifact_versions v
              where v.artifact_id = old.artifact_id and v.number = old.version_number) then
    raise exception 'version % of document % stands, so its source is kept: % refused',
      old.version_number, old.artifact_id, lower(tg_op)
      using errcode = 'integrity_constraint_violation', constraint = tg_name, table = tg_table_name;
  end if;
  return null;
end $$;

create function version_source_classifications_lifetime() returns trigger language plpgsql as $$
begin
  if exists (select 1 from public.artifact_versions v
              where v.artifact_id = old.artifact_id and v.number = old.version_number) then
    raise exception 'version % of document % stands, so its classification is kept: % refused',
      old.version_number, old.artifact_id, lower(tg_op)
      using errcode = 'integrity_constraint_violation', constraint = tg_name, table = tg_table_name;
  end if;
  return null;
end $$;

create function decision_keep_inputs_lifetime() returns trigger language plpgsql as $$
begin
  if not exists (select 1 from public.decision_keeps k
                  where k.artifact_id = old.artifact_id and k.block_id = old.block_id) then
    return null;
  end if;
  if tg_op = 'DELETE' and (
       exists (select 1 from public.decision_keep_owed o
                where o.artifact_id = old.artifact_id and o.block_id = old.block_id
                  and o.owed_txid = pg_current_xact_id())
    or exists (select 1 from public.decision_keep_inputs i
                where i.artifact_id = old.artifact_id and i.block_id = old.block_id
                  and i.writer_txid = pg_current_xact_id())) then
    return null;
  end if;
  raise exception 'the Keep of block % of document % stands, so its input is kept: % refused',
    old.block_id, old.artifact_id, lower(tg_op)
    using errcode = 'integrity_constraint_violation', constraint = tg_name, table = tg_table_name;
end $$;

create function artifact_review_capture_lifetime() returns trigger language plpgsql as $$
begin
  if exists (select 1 from public.artifact_reviews r where r.id = old.review_id) then
    raise exception 'review % stands, so its capture is kept: % refused', old.review_id, lower(tg_op)
      using errcode = 'integrity_constraint_violation', constraint = tg_name, table = tg_table_name;
  end if;
  return null;
end $$;

create function artifact_review_carry_witness_lifetime() returns trigger language plpgsql as $$
begin
  if exists (select 1 from public.artifact_reviews r where r.id = old.review_id) then
    raise exception 'review % stands, so its carry witness is kept: % refused', old.review_id, lower(tg_op)
      using errcode = 'integrity_constraint_violation', constraint = tg_name, table = tg_table_name;
  end if;
  return null;
end $$;

create constraint trigger artifact_version_sources_lifetime_updated
  after update on artifact_version_sources
  deferrable initially deferred
  for each row
  when ((to_jsonb(old) - array['content_digest', 'content_revision_p', 'content_revision_s'])
        is distinct from (to_jsonb(new) - array['content_digest', 'content_revision_p', 'content_revision_s']))
  execute function artifact_version_sources_lifetime();

create constraint trigger artifact_version_sources_lifetime_deleted
  after delete on artifact_version_sources
  deferrable initially deferred
  for each row
  execute function artifact_version_sources_lifetime();

create constraint trigger version_source_classifications_lifetime_updated
  after update on version_source_classifications
  deferrable initially deferred
  for each row
  when (to_jsonb(old) is distinct from to_jsonb(new))
  execute function version_source_classifications_lifetime();

create constraint trigger version_source_classifications_lifetime_deleted
  after delete on version_source_classifications
  deferrable initially deferred
  for each row
  execute function version_source_classifications_lifetime();

create constraint trigger decision_keep_inputs_lifetime_updated
  after update on decision_keep_inputs
  deferrable initially deferred
  for each row
  when ((to_jsonb(old) - array['content_digest', 'content_revision_p', 'content_revision_s'])
        is distinct from (to_jsonb(new) - array['content_digest', 'content_revision_p', 'content_revision_s']))
  execute function decision_keep_inputs_lifetime();

create constraint trigger decision_keep_inputs_lifetime_deleted
  after delete on decision_keep_inputs
  deferrable initially deferred
  for each row
  execute function decision_keep_inputs_lifetime();

create constraint trigger artifact_review_capture_lifetime_updated
  after update on artifact_review_capture
  deferrable initially deferred
  for each row
  when (to_jsonb(old) is distinct from to_jsonb(new))
  execute function artifact_review_capture_lifetime();

create constraint trigger artifact_review_capture_lifetime_deleted
  after delete on artifact_review_capture
  deferrable initially deferred
  for each row
  execute function artifact_review_capture_lifetime();

create constraint trigger artifact_review_carry_witness_lifetime_updated
  after update on artifact_review_carry_witness
  deferrable initially deferred
  for each row
  when (to_jsonb(old) is distinct from to_jsonb(new))
  execute function artifact_review_carry_witness_lifetime();

create constraint trigger artifact_review_carry_witness_lifetime_deleted
  after delete on artifact_review_carry_witness
  deferrable initially deferred
  for each row
  execute function artifact_review_carry_witness_lifetime();
