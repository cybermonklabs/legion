set local lock_timeout = '500ms';

alter table comments add column note boolean not null default false;

comment on column comments.note is 'An agent wrote this root for the issue''s people.';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (note) on comments to dispatch_reader;
  end if;
end
$$;
