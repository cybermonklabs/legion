alter table pull_request_heads
    add column recovered_for_verification boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (recovered_for_verification) on pull_request_heads to dispatch_reader;
  end if;
end
$$;
