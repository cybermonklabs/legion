-- Give every issue and window owner a slot to serialize writes before any trigger uses them.
insert into public.search_upkeep_window_slots (slot, touched) select s, 0 from generate_series(0, 65535) s;
