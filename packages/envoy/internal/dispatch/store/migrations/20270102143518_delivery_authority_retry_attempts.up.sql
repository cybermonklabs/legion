-- Keep the access retry budget and recovery data while the primary save is refused.
create table public.delivery_authority_retry_attempts (
    delivery_guid text primary key check (delivery_guid <> ''),
    attempts bigint not null check (attempts > 0),
    terminal boolean not null,
    subject text not null,
    payload text not null,
    issued_at bigint not null,
    last_error text not null
);

alter table only public.delivery_authority_retry_attempts enable row level security;
create policy dispatch_row_security on public.delivery_authority_retry_attempts to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.delivery_authority_retry_attempts using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.delivery_authority_retry_attempts from dispatch_app, dispatch_open;
