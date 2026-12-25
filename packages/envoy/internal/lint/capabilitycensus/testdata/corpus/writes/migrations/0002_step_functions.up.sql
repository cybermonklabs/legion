-- The writes tree's functions (TestCorpusWrites reads them as the census reads the store's).
--
-- step_label only reads: writes/admitted-migration-function-read.
create function step_label(p_key text) returns text language sql stable as $$
  select lower(p_key)
$$;

-- step_seeded calls setseed: writes/migration-function-calls-setseed.
create function step_seeded(p_key text) returns float language sql as $$
  select setseed(0.5)
$$;

-- step_marked writes a row: writes/migration-function-writes.
create function step_marked(p_key text) returns text language sql as $$
  insert into step_marks (key) values (p_key) returning key
$$;
