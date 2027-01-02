-- Let a writer create the row of a search upkeep slot when it first takes the slot, so a database
-- needs no row for a slot that no writer has taken.
--
-- search_upkeep_touch_slots takes its slots in ascending order, one insert for each: a slot with no
-- row gets one, and a slot with a row has it updated. Either write holds the slot to commit. A
-- second writer of a new slot waits on the primary key for the first, and at repeatable read it
-- fails with 40001 once the first commits, as it does for a slot that has a row. A slot this
-- transaction wrote before is already held, so it is not written again.
--
-- search_upkeep_try_slots is for a transaction that must not wait: it takes the slots of p_slots
-- that no other transaction holds and returns them. SKIP LOCKED passes over a held row. It cannot
-- see a row that another writer has yet to commit, and an insert of that row waits, so the insert of
-- the missing rows runs under a lock_timeout of 1 ms. When that ends it, the insert runs again for
-- one slot at a time, so only the slots that the other writers create are left out.
--
-- search_upkeep_preserve_truncated_markdown waits for every writer. At read committed a SHARE lock
-- on the slots does that, since each writer holds ROW EXCLUSIVE there to its commit, and the next
-- statement reads what they committed. A table lock raises no 40001 for a write that a repeatable
-- read snapshot misses, so above read committed the trigger still takes every slot.
create or replace function public.search_upkeep_touch_slots(p_slots int[]) returns void
language plpgsql as $$
begin
  insert into public.search_upkeep_window_slots as s (slot, touched)
  select distinct taken.slot, 1
  from pg_catalog.unnest(p_slots) as taken (slot)
  where taken.slot is not null and not exists (
    select from public.search_upkeep_window_slots held
    where held.slot = taken.slot and held.xmin = pg_catalog.pg_current_xact_id()::xid
  )
  order by taken.slot
  on conflict (slot) do update set touched = s.touched + 1;
end $$;

create function public.search_upkeep_try_slots(p_slots int[]) returns int[]
language plpgsql as $$
declare
  v_taken int[];
  v_missing int[];
  v_slot int;
  v_lock_timeout text := pg_catalog.current_setting('lock_timeout');
begin
  v_missing := array(
    select distinct asked.slot from pg_catalog.unnest(p_slots) as asked (slot)
    where asked.slot is not null
      and not exists (select from public.search_upkeep_window_slots s where s.slot = asked.slot)
    order by asked.slot
  );
  if pg_catalog.cardinality(v_missing) <> 0 then
    begin
      perform pg_catalog.set_config('lock_timeout', '1ms', true);
      insert into public.search_upkeep_window_slots (slot, touched)
      select missing.slot, 0 from pg_catalog.unnest(v_missing) as missing (slot) order by missing.slot
      on conflict (slot) do nothing;
      perform pg_catalog.set_config('lock_timeout', v_lock_timeout, true);
    exception when lock_not_available then
      foreach v_slot in array v_missing loop
        begin
          perform pg_catalog.set_config('lock_timeout', '1ms', true);
          insert into public.search_upkeep_window_slots (slot, touched) values (v_slot, 0)
          on conflict (slot) do nothing;
          perform pg_catalog.set_config('lock_timeout', v_lock_timeout, true);
        exception when lock_not_available then
          null;
        end;
      end loop;
    end;
  end if;
  with free as materialized (
    select s.slot from public.search_upkeep_window_slots s where s.slot = any(p_slots)
    order by s.slot for no key update skip locked
  ), taken as (
    update public.search_upkeep_window_slots s set touched = s.touched + 1
    from free where s.slot = free.slot returning s.slot
  )
  select coalesce(pg_catalog.array_agg(slot order by slot), array[]::int[]) into v_taken from taken;
  return v_taken;
end $$;

create or replace function public.search_upkeep_preserve_truncated_markdown() returns trigger
language plpgsql as $$
begin
  if pg_catalog.current_setting('transaction_isolation') = 'read committed' then
    lock table public.search_upkeep_window_slots in share mode;
  else
    perform public.search_upkeep_touch_slots(array(select pg_catalog.generate_series(0, 65535)));
  end if;
  insert into public.search_upkeep_mark_texts (mark_id, markdown)
  select m.id, v.markdown from public.search_upkeep_marks m
  join public.artifact_versions v on v.id = m.version_id where m.source = 'issue_text'
  on conflict (mark_id) do nothing;
  return null;
end $$;
