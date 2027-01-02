-- An assigned launch can distinguish the exact signed pull observation from a provider read.
set local lock_timeout = '3s';

create sequence public.pull_launch_write_order;

alter table public.pull_request_heads
    add column signed_launch_observation jsonb,
    add column signed_launch_facts_order bigint;

alter table public.applied_deliveries add column pull_launch_receipt_order bigint;

create function public.invalidate_signed_launch_observation() returns trigger language plpgsql as $$
begin
    if tg_op = 'INSERT' or
       (old.number, old.pull_repository_id, old.pull_request_id, old.head_sha, old.head_ref, old.base_ref, old.state)
       is distinct from
       (new.number, new.pull_repository_id, new.pull_request_id, new.head_sha, new.head_ref, new.base_ref, new.state) then
        new.signed_launch_observation := null;
        new.signed_launch_facts_order := nextval('public.pull_launch_write_order');
    end if;
    return new;
end $$;

create trigger invalidate_signed_launch_observation
before insert or update of number, pull_repository_id, pull_request_id, head_sha, head_ref, base_ref, state on public.pull_request_heads
for each row execute function public.invalidate_signed_launch_observation();

create function public.record_pull_launch_receipt_order() returns trigger language plpgsql as $$
begin
    update public.applied_deliveries set pull_launch_receipt_order = nextval('public.pull_launch_write_order')
    where delivery_id = new.delivery_id and effect = new.effect;
    return null;
end $$;

create constraint trigger record_pull_launch_receipt_order after insert on public.applied_deliveries
deferrable initially deferred for each row when (new.effect in ('pull_request_event', 'pull_request_head'))
execute function public.record_pull_launch_receipt_order();

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (signed_launch_observation, signed_launch_facts_order) on public.pull_request_heads to dispatch_reader;
        grant select (pull_launch_receipt_order) on public.applied_deliveries to dispatch_reader;
    end if;
end $$;
