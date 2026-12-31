-- replaces: 0134_asks_written_version_backfill.up.sql sha256:f3b1da7ad2eb21a7885c718aca586a7252a569095d4c16217eac5e26d57997a3
-- replaces: 0134_asks_written_version_backfill.up.sql sha256:39a25adf3707bf2a98bc87bf4517ba0b4774a2ff25948bea3fd206a3596608f7
-- replaces: 0134_asks_written_version_backfill.up.sql sha256:47a6b5ead781e334156f0a2e48a294a7b01ffca45bf9b8cf836f71a9d90f1002
lock table asks in exclusive mode;

with opened as (
  select a.id,
    case when e.payload -> 'approval' ->> 'version' ~ '^[1-9][0-9]{0,9}$'
      then (e.payload -> 'approval' ->> 'version')::bigint
    end as version
  from asks a
  cross join lateral (
    select payload from events
    where type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
      and type = 'ask.opened'
      and payload ->> 'id' = a.id::text
    order by id
    limit 1
  ) e
  where a.kind = 'approval' and a.written_version is null
)
update asks a
set written_version = opened.version
from opened
where a.id = opened.id and opened.version <= 2147483647;

update asks a
set written_version = (
  select max(v.number) from artifact_versions v
  where v.artifact_id = a.artifact_id and v.created_at <= a.created_at
)
where a.kind <> 'approval'
  and a.artifact_id is not null
  and a.anchor is null
  and a.block_artifact_id is null
  and a.written_version is null
  and exists (
    select 1 from artifact_versions v
    where v.artifact_id = a.artifact_id and v.created_at <= a.created_at
  );
