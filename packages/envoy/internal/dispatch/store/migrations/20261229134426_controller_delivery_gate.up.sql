-- Keep the controller membership projection and order routine delivery permits with authoritative role writes.
create table public.controller_delivery_projection (
    singleton boolean primary key check (singleton),
    initialized boolean not null
);
insert into public.controller_delivery_projection (singleton, initialized) values (true, false);

create table public.controller_delivery_epochs (
    session_id text primary key,
    epoch bigint not null check (epoch > 0)
);

create table public.controller_delivery_memberships (
    role text primary key,
    session_id text not null
);
create index controller_delivery_memberships_session on public.controller_delivery_memberships (session_id);

create table public.controller_delivery_reservations (
    permit_id text primary key,
    permit_sequence numeric(20, 0) not null check (permit_sequence between 1 and 18446744073709551615),
    session_id text not null,
    epoch bigint not null check (epoch > 0),
    result text check (result in ('committed', 'canceled'))
);
create index controller_delivery_unresolved_reservations on public.controller_delivery_reservations (session_id) where result is null;

create table public.controller_delivery_claim_changes (
    operation_id text primary key,
    role text not null,
    kv_key text not null,
    expected_revision numeric(20, 0) not null check (expected_revision between 0 and 18446744073709551615),
    old_holder text not null,
    new_holder text not null,
    value bytea,
    headers jsonb,
    delete_marker boolean not null,
    observed_holder text
);
create unique index controller_delivery_pending_role on public.controller_delivery_claim_changes (role) where observed_holder is null;
create unique index controller_delivery_pending_key on public.controller_delivery_claim_changes (kv_key) where observed_holder is null;
create index controller_delivery_pending_old_holder on public.controller_delivery_claim_changes (old_holder) where observed_holder is null;
create index controller_delivery_pending_new_holder on public.controller_delivery_claim_changes (new_holder) where observed_holder is null;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (singleton, initialized) on public.controller_delivery_projection to dispatch_reader;
        grant select (session_id, epoch) on public.controller_delivery_epochs to dispatch_reader;
        grant select (role, session_id) on public.controller_delivery_memberships to dispatch_reader;
        grant select (permit_id, permit_sequence, session_id, epoch, result) on public.controller_delivery_reservations to dispatch_reader;
        grant select (operation_id, role, kv_key, expected_revision, old_holder, new_holder, value, headers, delete_marker, observed_holder)
            on public.controller_delivery_claim_changes to dispatch_reader;
    end if;
end
$$;
