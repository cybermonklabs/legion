-- The rollback an operator runs by hand: the relay takes back the body of 20261224033129, which
-- relays under the mirroring guard too.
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
