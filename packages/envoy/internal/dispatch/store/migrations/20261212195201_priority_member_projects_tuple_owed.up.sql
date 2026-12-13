-- Issue writes and tuple writes acquire their source locks in opposite orders.
set local lock_timeout = '500ms';

create function public.priority_tuples_priority_members_owe() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan as $$
begin
    if tg_op = 'TRUNCATE' then
        perform public.priority_members_owe(null);
    elsif tg_op = 'DELETE' then
        perform public.priority_members_owe(old.from_id);
    else
        perform public.priority_members_owe(old.from_id);
        perform public.priority_members_owe(new.from_id);
    end if;
    return null;
end $$;

create trigger priority_tuples_priority_members_changed
    after update of from_kind, from_id, kind, to_kind, to_id, seq, asserted on public.priority_tuples
    for each row when (
        ((old.from_kind = 'issue' and old.kind = 'advances' and old.to_kind = 'priority')
         or (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority'))
        and (not public.priority_members_key_same(old.from_kind, new.from_kind)
          or not public.priority_members_key_same(old.from_id, new.from_id)
          or not public.priority_members_key_same(old.kind, new.kind)
          or not public.priority_members_key_same(old.to_kind, new.to_kind)
          or not public.priority_members_key_same(old.to_id, new.to_id)
          or old.seq is distinct from new.seq or old.asserted is distinct from new.asserted))
    execute function public.priority_tuples_priority_members_owe();
create trigger priority_tuples_priority_members_deleted after delete on public.priority_tuples
    for each row when (old.from_kind = 'issue' and old.kind = 'advances' and old.to_kind = 'priority')
    execute function public.priority_tuples_priority_members_owe();
create trigger priority_tuples_priority_members_truncated after truncate on public.priority_tuples
    for each statement execute function public.priority_tuples_priority_members_owe();
