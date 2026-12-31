-- Put back the row of every slot, which the functions of the release before need.
insert into public.search_upkeep_window_slots (slot, touched)
select s, 0 from pg_catalog.generate_series(0, 65535) as s
on conflict (slot) do nothing;

delete from public.schema_migrations where version = 20261230073300;
