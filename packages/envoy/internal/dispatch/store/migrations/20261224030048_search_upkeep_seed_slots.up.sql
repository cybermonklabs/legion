-- replaces: 20261224030048_search_upkeep_seed_slots.up.sql sha256:beb164f3025d5aeeed3af98ef95361b48cca8a11c1154b37053b46e96c2143f6
-- Give every issue and window owner a slot to serialize writes before any trigger uses them. A database
-- with no issue has no writer to serialize, so it gets none: 20261230073259 lets a writer create the row
-- of a slot when it first takes it.
insert into public.search_upkeep_window_slots (slot, touched) select s, 0 from generate_series(0, 65535) s
where exists (select from public.issues);
