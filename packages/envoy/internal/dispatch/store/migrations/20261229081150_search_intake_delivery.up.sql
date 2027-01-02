set local lock_timeout = '500ms';

alter table delivery_intents
    drop constraint delivery_intents_reason_check,
    add constraint delivery_intents_reason_check
        check (reason in ('mention', 'direct', 'broadcast', 'search-intake')) not valid;

create function public.search_intake_requires_reader() returns trigger language plpgsql as $$
begin
    perform pg_catalog.pg_advisory_xact_lock(1397313108, 0);
    if not exists (
        select 1 from public.duty_holds
        where name = 'dispatch-outbox' and token like 'search-intake-v1:%'
          and expires_at > pg_catalog.clock_timestamp()
    ) then
        raise exception using errcode = 'object_not_in_prerequisite_state',
            constraint = 'search_intake_relay_ready',
            message = 'the outbox holder cannot relay search intake messages';
    end if;
    return new;
end $$;

create trigger delivery_intents_search_intake_reader
    before insert or update of reason on public.delivery_intents
    for each row when (new.reason = 'search-intake')
    execute function public.search_intake_requires_reader();

create function public.search_intake_fences_older_readers() returns trigger language plpgsql as $$
begin
    perform pg_catalog.pg_advisory_xact_lock(1397313108, 0);
    if exists (
        select 1 from public.delivery_intents
        where state = 'pending' and reason = 'search-intake'
    ) then
        raise exception using errcode = 'object_not_in_prerequisite_state',
            constraint = 'search_intake_older_reader',
            message = 'search intake messages still need a compatible outbox relay';
    end if;
    return new;
end $$;

create trigger duty_holds_search_intake_reader
    before insert or update of token on public.duty_holds
    for each row when (new.name = 'dispatch-outbox' and new.token not like 'search-intake-v1:%')
    execute function public.search_intake_fences_older_readers();
