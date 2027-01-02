-- 20270102130002_verification_owe_dependents.up.sql
--
-- A transaction's marks also mark, at commit, every issue whose decision reads a marked issue,
-- transitively (verification_dependents, 20270102130001). verification_flush_owed upserts the keys
-- that verification_owe_keys answers in one statement, in issue-key order, so the dependents join
-- the transaction's own keys there: every transaction takes its row locks on verification_owed in
-- the same order, and each issue moves one generation however many of the transaction's keys reach
-- it. The dependents' marks write no further queue entry, so they fan out no further.
--
-- Locks. create or replace function locks no table.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The down file puts back the writer's own key set.
create or replace function verification_owe_keys(p_keys text[]) returns setof text
language sql stable as $$
  select key from unnest(p_keys) key where key <> ''
  union
  select dependent from verification_dependents(p_keys) dependent
$$;
