-- replaces: 0131_asks_written_version.up.sql sha256:f8c938bc07c360f518c0a2ed3e3f5e79bdb72708f1636d931e2719b5eced2aaa
-- replaces: 0131_asks_written_version.up.sql sha256:ae520138a43afd2a4dc58da92a03314ff03817edb9bcd81eec628bb417eb279a
-- replaces: 0131_asks_written_version.up.sql sha256:5af0abc42df6e3f172a8b29f7044281b0ce9f6e930c57928dd79ecb9dceae647
alter table asks add column written_version integer;

create function asks_written_version() returns trigger language plpgsql as $$
declare
  named bigint;
begin
  if new.kind = 'approval' then
    if jsonb_typeof(new.approval -> 'version') = 'number' and new.approval ->> 'version' ~ '^[1-9][0-9]{0,9}$' then
      named := (new.approval ->> 'version')::bigint;
      if named <= 2147483647 then
        new.written_version := named;
      end if;
    end if;
  else
    select max(number) into new.written_version from artifact_versions where artifact_id = new.artifact_id;
  end if;
  return new;
end;
$$;

create trigger asks_written_version before insert on asks
  for each row when (
    new.written_version is null
    and (new.kind = 'approval' or (new.artifact_id is not null and new.anchor is null and new.block_artifact_id is null))
  )
  execute function asks_written_version();
