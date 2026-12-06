-- 20261129025714_eval_days_firsts.up.sql
--
-- The first day of each series' day rows, stored (dispatch://INFRA-2918, T33). An eval read states
-- each listed series' first day, before which a range reads "no data" (evals.FirstDaysIn, R12): the
-- earliest all-repositories row (repo '') of the series among the rows of every key the project
-- reads (eval_project_owners), of the eval's own writer and of each deploy repository its read
-- reads. That read was one probe of eval_days' primary key for each eval, deploy repository,
-- series and key: 655 probes for the four kinds of INFRA's evals on a seed at a quarter of INFRA's
-- size, 26.8 of the Evals tab's first paint's 74.3 ms of database time at 28 days at INFRA's rate,
-- most of them of keys that hold no row of the eval. It now reads this table, a few rows of each
-- key, by its primary key.
--
-- eval_days_firsts holds, for each owner, eval, writer, deploy repository and series of eval_days
-- (its primary key less repo and day: project_key the owner, a project's key or an owner key,
-- evals.OwnerKey), the earliest day of its rows of repo '', and no row for a series that holds no
-- such row. The triggers below keep it so in the statement that writes, deletes or moves the day
-- rows, whichever writer's and whatever its build, so in every snapshot it states the rows that
-- snapshot holds:
--   - eval_days_firsts_inserted: each key of the rows a statement inserted takes the earliest of
--     its stored day and the earliest it inserted. An upsert's update half moves no key and no
--     day, so it moves no first day.
--   - eval_days_firsts_deleted: each key whose stored day a statement deleted the row of takes the
--     earliest day of its rows left, and loses its row where none is left.
--   - eval_days_firsts_moved: of the rows an update statement wrote (the boot's rename pass,
--     store/repo_rename_pass.go, alone moves a key, a repository or a day), each (key, day) it no
--     longer holds counts as a deleted row, and each it holds anew as an inserted one. It names no
--     column, so no later change of a column's type meets it.
-- A first day moves later only where its row is deleted, and a statement that does so must not
-- read the rows left before a transaction that inserts an earlier row of the key, and relies on
-- the stored day being at or before it, commits. So each insert takes FOR KEY SHARE on the stored
-- rows of the keys it inserted, and each delete FOR UPDATE on those it moves later, which waits for
-- the inserts that hold them, before it reads the rows left in a statement of its own, whose
-- snapshot holds every insert that committed by then; an insert that comes after finds the day the
-- delete wrote. FOR KEY SHARE conflicts with no other insert's lock or write of the table, an
-- insert that moves a day earlier takes the row FOR NO KEY UPDATE, and every writer of eval_days
-- runs at read committed. Each statement locks the stored rows after its day rows, in the byte
-- order of their keys, as the change trigger writes eval_day_owners (evals/defaults.go's lock
-- order, step 3).
--
-- A project's deletion deletes its day rows (eval_days_project_deleted), whose trigger deletes its
-- stored rows. The table holds an owner key, which names no project, so it references none.
--
-- The migration creates the table and the triggers, then fills the table from the rows that stand,
-- in its one transaction: create trigger takes SHARE ROW EXCLUSIVE on eval_days, which every
-- writer of eval_days waits behind until the fill commits, so no row is written between the fill's
-- read and the triggers. The fill reads eval_days' rows of repo '' once (91,576 of 229,433 rows,
-- 1,004 keys, on the seed above; 712 MB at INFRA's size, under the census limit). The release
-- before reads and writes eval_days as it did, and its writes keep the table through the triggers.
-- The census answers 0: nothing is refused or rewritten.
create table eval_days_firsts (
    project_key text not null,
    eval_id text not null,
    writer text not null,
    deploy_repo text not null,
    series text not null,
    day date not null,
    primary key (project_key, eval_id, writer, deploy_repo, series)
);

-- eval_days_firsts_lower takes, for each key the arrays name, the earliest of its stored first day
-- and the day given: the rows a statement inserted, by key, with their earliest day.
create function eval_days_firsts_lower(p_projects text[], p_evals text[], p_writers text[], p_deploys text[], p_series text[], p_days date[])
returns void language plpgsql as $$
begin
  perform 1
  from eval_days_firsts f
  join unnest(p_projects, p_evals, p_writers, p_deploys, p_series) as k(project_key, eval_id, writer, deploy_repo, series)
    on (f.project_key, f.eval_id, f.writer, f.deploy_repo, f.series) = (k.project_key, k.eval_id, k.writer, k.deploy_repo, k.series)
  order by f.project_key collate "C", f.eval_id collate "C", f.writer collate "C", f.deploy_repo collate "C", f.series collate "C"
  for key share of f;
  insert into eval_days_firsts as f (project_key, eval_id, writer, deploy_repo, series, day)
  select k.project_key, k.eval_id, k.writer, k.deploy_repo, k.series, k.day
  from unnest(p_projects, p_evals, p_writers, p_deploys, p_series, p_days) as k(project_key, eval_id, writer, deploy_repo, series, day)
  where not exists (
    select from eval_days_firsts s
    where (s.project_key, s.eval_id, s.writer, s.deploy_repo, s.series) = (k.project_key, k.eval_id, k.writer, k.deploy_repo, k.series)
      and s.day <= k.day)
  order by k.project_key collate "C", k.eval_id collate "C", k.writer collate "C", k.deploy_repo collate "C", k.series collate "C"
  on conflict (project_key, eval_id, writer, deploy_repo, series) do update set day = excluded.day
  where excluded.day < f.day;
end $$;

-- eval_days_firsts_raise sets, for each key the arrays name whose stored first day is the day given
-- (a row a statement deleted or moved away), the earliest day of its rows of repo '' left, and
-- deletes its row where none is left.
create function eval_days_firsts_raise(p_projects text[], p_evals text[], p_writers text[], p_deploys text[], p_series text[], p_days date[])
returns void language plpgsql as $$
declare
  k_projects text[];
  k_evals text[];
  k_writers text[];
  k_deploys text[];
  k_series text[];
begin
  select array_agg(m.project_key), array_agg(m.eval_id), array_agg(m.writer), array_agg(m.deploy_repo), array_agg(m.series)
    into k_projects, k_evals, k_writers, k_deploys, k_series
  from (
    select f.project_key, f.eval_id, f.writer, f.deploy_repo, f.series
    from eval_days_firsts f
    where (f.project_key, f.eval_id, f.writer, f.deploy_repo, f.series, f.day) in (
      select * from unnest(p_projects, p_evals, p_writers, p_deploys, p_series, p_days))
    order by f.project_key collate "C", f.eval_id collate "C", f.writer collate "C", f.deploy_repo collate "C", f.series collate "C"
    for update of f
  ) m;
  if k_projects is null then
    return;
  end if;
  with left_days as (
    select k.project_key, k.eval_id, k.writer, k.deploy_repo, k.series, (
      select d.day from eval_days d
      where d.project_key = k.project_key and d.eval_id = k.eval_id and d.writer = k.writer and d.deploy_repo = k.deploy_repo
        and d.series = k.series and d.repo = ''
      order by d.day limit 1) as day
    from unnest(k_projects, k_evals, k_writers, k_deploys, k_series) as k(project_key, eval_id, writer, deploy_repo, series)
  ), emptied as (
    delete from eval_days_firsts f using left_days l
    where (f.project_key, f.eval_id, f.writer, f.deploy_repo, f.series) = (l.project_key, l.eval_id, l.writer, l.deploy_repo, l.series)
      and l.day is null
  )
  update eval_days_firsts f set day = l.day
  from left_days l
  where (f.project_key, f.eval_id, f.writer, f.deploy_repo, f.series) = (l.project_key, l.eval_id, l.writer, l.deploy_repo, l.series)
    and l.day is not null and f.day <> l.day;
end $$;

create function eval_days_firsts_inserted() returns trigger language plpgsql as $$
begin
  perform eval_days_firsts_lower(array_agg(w.project_key), array_agg(w.eval_id), array_agg(w.writer), array_agg(w.deploy_repo),
    array_agg(w.series), array_agg(w.day))
  from (
    select n.project_key, n.eval_id, n.writer, n.deploy_repo, n.series, min(n.day) as day
    from written n where n.repo = ''
    group by n.project_key, n.eval_id, n.writer, n.deploy_repo, n.series
  ) w
  having count(*) > 0;
  return null;
end $$;

create function eval_days_firsts_deleted() returns trigger language plpgsql as $$
begin
  perform eval_days_firsts_raise(array_agg(g.project_key), array_agg(g.eval_id), array_agg(g.writer), array_agg(g.deploy_repo),
    array_agg(g.series), array_agg(g.day))
  from (select distinct o.project_key, o.eval_id, o.writer, o.deploy_repo, o.series, o.day from gone o where o.repo = '') g
  having count(*) > 0;
  return null;
end $$;

-- eval_days_firsts_moved is the update half: of the rows of repo '' a statement updated, each
-- (key, day) it replaced and no longer holds is a row deleted (eval_days_firsts_raise), and each it
-- wrote and did not hold a row inserted (eval_days_firsts_lower). It reads each half from the
-- transition tables once, into arrays, since it fires on every upsert's update half. An update that
-- moves no key, no repository and no day, as every upsert's update half and every update but the
-- boot's rename pass's, names none and returns there, locking nothing. Otherwise it locks the
-- stored rows of both halves' keys in one pass, in the byte order of their keys, before either
-- half, so the statement takes them in one order.
create function eval_days_firsts_moved() returns trigger language plpgsql as $$
declare
  g_projects text[];
  g_evals text[];
  g_writers text[];
  g_deploys text[];
  g_series text[];
  g_days date[];
  c_projects text[];
  c_evals text[];
  c_writers text[];
  c_deploys text[];
  c_series text[];
  c_days date[];
begin
  select array_agg(g.project_key), array_agg(g.eval_id), array_agg(g.writer), array_agg(g.deploy_repo), array_agg(g.series), array_agg(g.day)
    into g_projects, g_evals, g_writers, g_deploys, g_series, g_days
  from (
    select distinct r.project_key, r.eval_id, r.writer, r.deploy_repo, r.series, r.day
    from replaced r
    where r.repo = '' and not exists (
      select from written w
      where w.repo = '' and (w.project_key, w.eval_id, w.writer, w.deploy_repo, w.series, w.day)
        = (r.project_key, r.eval_id, r.writer, r.deploy_repo, r.series, r.day))
  ) g;
  select array_agg(c.project_key), array_agg(c.eval_id), array_agg(c.writer), array_agg(c.deploy_repo), array_agg(c.series), array_agg(c.day)
    into c_projects, c_evals, c_writers, c_deploys, c_series, c_days
  from (
    select w.project_key, w.eval_id, w.writer, w.deploy_repo, w.series, min(w.day) as day
    from written w
    where w.repo = '' and not exists (
      select from replaced r
      where r.repo = '' and (r.project_key, r.eval_id, r.writer, r.deploy_repo, r.series, r.day)
        = (w.project_key, w.eval_id, w.writer, w.deploy_repo, w.series, w.day))
    group by w.project_key, w.eval_id, w.writer, w.deploy_repo, w.series
  ) c;
  if g_projects is null and c_projects is null then
    return null;
  end if;
  perform 1
  from eval_days_firsts f
  where (f.project_key, f.eval_id, f.writer, f.deploy_repo, f.series) in (
    select * from unnest(g_projects, g_evals, g_writers, g_deploys, g_series)
    union
    select * from unnest(c_projects, c_evals, c_writers, c_deploys, c_series))
  order by f.project_key collate "C", f.eval_id collate "C", f.writer collate "C", f.deploy_repo collate "C", f.series collate "C"
  for update of f;
  if g_projects is not null then
    perform eval_days_firsts_raise(g_projects, g_evals, g_writers, g_deploys, g_series, g_days);
  end if;
  if c_projects is not null then
    perform eval_days_firsts_lower(c_projects, c_evals, c_writers, c_deploys, c_series, c_days);
  end if;
  return null;
end $$;

create trigger eval_days_firsts_inserted after insert on eval_days
  referencing new table as written
  for each statement execute function eval_days_firsts_inserted();

create trigger eval_days_firsts_deleted after delete on eval_days
  referencing old table as gone
  for each statement execute function eval_days_firsts_deleted();

-- The update half names no column, in its declaration or a WHEN clause, as eval_days' own update
-- triggers name none (eval_days_updated, 20261117100014; eval_days_rebuild_updated,
-- 20261117100021): a trigger that names a column holds it against a later change of its type.
create trigger eval_days_firsts_moved after update on eval_days
  referencing old table as replaced new table as written
  for each statement execute function eval_days_firsts_moved();

insert into eval_days_firsts (project_key, eval_id, writer, deploy_repo, series, day)
select project_key, eval_id, writer, deploy_repo, series, min(day)
from eval_days
where repo = ''
group by project_key, eval_id, writer, deploy_repo, series;
