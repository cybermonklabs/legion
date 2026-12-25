-- The writes tree's views (TestCorpusWrites reads them as the census reads the store's).
--
-- step_samples calls setseed, which a read of the view runs: writes/view-calls-setseed.
create view step_samples (key, seeded) as
  select key, setseed(0.5) from steps;

-- step_totals calls count alone: writes/admitted-view-listed-calls.
create view step_totals as
  select count(*) as total from steps;
