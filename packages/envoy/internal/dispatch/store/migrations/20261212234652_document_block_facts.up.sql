-- Nullable completeness metadata rewrites no existing row. Every build's payment SET list
-- names version, including an equal-version rebuild; metadata-only marks do not pay it.
-- squawk-ignore prefer-bigint-over-int -- matches artifact_versions.number
alter table document_block_versions add column facts_version integer;

create function document_block_versions_facts_paid() returns trigger language plpgsql as $$
begin
  if new.version is not null then
    new.facts_version := null;
    if old.facts_version is not null then
      new.store_owed_at := coalesce(old.store_owed_at, new.store_owed_at, now());
      new.store_owed_rule := greatest(case when old.store_owed_at is not null then old.store_owed_rule else 2 end, new.store_owed_rule, 2);
    end if;
  end if;
  return new;
end;
$$;

create trigger document_block_versions_facts_paid
  before update of version on document_block_versions
  for each row execute function document_block_versions_facts_paid();

-- This installed function runs for older binaries too. Their newer-version write cannot
-- preserve an earlier claim or leave its rule-2 work clear after a rule-1 payment.
create or replace function document_block_versions_owe() returns trigger language plpgsql as $$
begin
  insert into document_block_versions (artifact_id, version, windows_owed_at, store_owed_at, store_owed_rule)
  values (new.artifact_id, null, now(), now(), 2)
  on conflict (artifact_id) do update
    set version = null,
        facts_version = null,
        store_owed_at = coalesce(document_block_versions.store_owed_at, excluded.store_owed_at),
        store_owed_rule = greatest(case when document_block_versions.store_owed_at is null then 2 else document_block_versions.store_owed_rule end, 2),
        windows_owed_at = coalesce(document_block_versions.windows_owed_at, excluded.windows_owed_at);
  return null;
end;
$$;
