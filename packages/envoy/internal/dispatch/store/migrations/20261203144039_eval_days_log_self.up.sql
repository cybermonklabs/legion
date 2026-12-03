-- 20261203144039_eval_days_log_self.up.sql — let a transaction that logs its own eval_days
-- changes skip the eval_days change triggers.
--
-- During a settings rewrite's publication (evals.rewriteSettings), stagedRowWrites upserts and
-- deletes thousands of moved day rows in eval_days. That fires eval_days_updated, which runs a
-- full join of the written and replaced transition tables and compares every non-bookkeeping column
-- on every updated row, plus eval_days_inserted (for inserts and deletes). The settings rewrite
-- already holds every changed and deleted DayRow in memory (rewrittenRows.rewrote, built by
-- diffDay) and logs each moved (project_key, eval_id) span itself through eval_days_change_log.
--
-- When the transaction-local setting dispatch.eval_days_log_self is 'on', eval_days_inserted and
-- eval_days_updated return null at once without scanning the transition tables. Both functions are
-- otherwise unchanged from 20261117100014_eval_days_changes (eval_days_inserted) and
-- 20261127230251_eval_days_sample_keys (eval_days_updated, with sample_keys in the comparison).
--
-- create or replace function writes the catalog alone, takes no table lock on eval_days, and
-- touches no stored row. The release before never sets dispatch.eval_days_log_self, so its writes
-- fire the triggers unchanged. Its census answers 0, and rolling back past this migration is an
-- image rollback alone.
create or replace function eval_days_inserted() returns trigger language plpgsql as $$
declare
  span record;
begin
  if current_setting('dispatch.eval_days_log_self', true) = 'on' then
    return null;
  end if;
  for span in
    select project_key, eval_id, min(day) as first_day, max(day) as last_day
    from written
    group by project_key, eval_id
    order by project_key, eval_id
  loop
    perform eval_days_change_log(span.project_key, span.eval_id, span.first_day, span.last_day);
  end loop;
  return null;
end $$;

create or replace function eval_days_updated() returns trigger language plpgsql as $$
declare
  span record;
begin
  if current_setting('dispatch.eval_days_log_self', true) = 'on' then
    return null;
  end if;
  for span in
    select project_key, eval_id, min(day) as first_day, max(day) as last_day
    from written new_row
    full join replaced old_row using (project_key, eval_id, writer, deploy_repo, series, repo, day)
    where (old_row.project_key, old_row.eval_id, old_row.writer, old_row.deploy_repo, old_row.series, old_row.repo,
           old_row.day, old_row.listed, old_row.n, old_row.sum, old_row.num, old_row.den, old_row.max, old_row.samples,
           old_row.last_value, old_row.last_at, old_row.last_recorded_at, old_row.last_reading, old_row.counts,
           old_row.via_repository, old_row.sample_keys)
      is distinct from (new_row.project_key, new_row.eval_id, new_row.writer, new_row.deploy_repo, new_row.series,
           new_row.repo, new_row.day, new_row.listed, new_row.n, new_row.sum, new_row.num, new_row.den, new_row.max,
           new_row.samples, new_row.last_value, new_row.last_at, new_row.last_recorded_at, new_row.last_reading,
           new_row.counts, new_row.via_repository, new_row.sample_keys)
    group by project_key, eval_id
    order by project_key, eval_id
  loop
    perform eval_days_change_log(span.project_key, span.eval_id, span.first_day, span.last_day);
  end loop;
  return null;
end $$;
