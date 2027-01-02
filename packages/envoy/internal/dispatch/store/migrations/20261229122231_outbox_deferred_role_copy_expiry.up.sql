-- Record when the listener withheld an expired role copy for the next ordinary holder.
alter table public.outbox_role_copy_expiries
    add column deferred_for_ordinary_holder boolean not null default false;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (deferred_for_ordinary_holder) on public.outbox_role_copy_expiries to dispatch_reader;
    end if;
end
$$;
