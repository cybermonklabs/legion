set local lock_timeout = '500ms';

do $$
begin
    lock table delivery_intents in access exclusive mode;
    if exists (select 1 from delivery_intents where reason = 'search-intake') then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = 'search intake delivery records exist; nothing changed';
    end if;
    alter table delivery_intents
        drop constraint delivery_intents_reason_check,
        add constraint delivery_intents_reason_check check (reason in ('mention', 'direct', 'broadcast'));
    drop trigger delivery_intents_search_intake_reader on public.delivery_intents;
    drop trigger duty_holds_search_intake_reader on public.duty_holds;
    drop function public.search_intake_requires_reader();
    drop function public.search_intake_fences_older_readers();
end $$;
