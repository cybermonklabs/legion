-- 20261222114406_task_progress_owe.up.sql
--
-- task_progress_owe, the function of the deferred constraint triggers that owe an issue its task
-- count (20261222114407 on artifact_versions, 20261222114408 on issues). It runs at the commit of a
-- transaction that inserted a version of an issue's primary document, or inserted the issue, so it
-- reads the count that transaction wrote last. It appends a row owing the issue to
-- task_progress_owed (20261222114404) when the issue's stored count does not name its primary
-- document's latest version, or no stamp of issue_task_progress_rules names the version the count
-- names, and notifies dispatch_task_progress_owed (docs.TaskProgressOwedChannel) only when it
-- appended one, which wakes the task progress loop of every process; Postgres sends a
-- transaction's equal notifications once. The append takes no lock another owe waits on, so two
-- transactions that owe issues in any order never wait on each other here.
--
-- It is docs.TaskProgressDrift without the rule test. The rule a count was read by is a label of
-- the build that reads (docs.TaskProgressRule), which a function of the schema cannot follow from
-- one release to the next, so a count stamped by another rule is owed by the loop's own step at its
-- boot and after each change of the registry's membership, and by the seed (20261222114409). So a
-- version written with its count and stamp in its own transaction, as every version writer of this
-- release and of the release before writes it, owes nothing, and one written with no count - the
-- fixture hook's uncounted seed, a writer that records none - owes its issue.
--
-- The latest version is read as docs.latestPrimaryVersion reads it: the primary document's id
-- through the unique partial index artifacts_one_primary, which also holds that subquery to one
-- row, and its newest version through the unique (artifact_id, number) index, read from the top and
-- stopped at its first row, so the read costs the same for a document of one version as for one of
-- thousands. A version of a document that is no issue's primary owes nothing. The function is new
-- and nothing runs it until the triggers are made, so it takes no lock on a table.
create function task_progress_owe() returns trigger
  language plpgsql as $$
declare
  owed text;
begin
  if tg_table_name = 'issues' then
    owed := new.key;
  else
    select a.issue_key into owed from artifacts a where a.id = new.artifact_id and a.is_primary;
  end if;
  insert into task_progress_owed (issue_key)
  select i.key from issues i
  where i.key = owed
    and (i.tasks_version is distinct from coalesce((
           select v.number from artifact_versions v
           where v.artifact_id = (select a.id from artifacts a where a.issue_key = i.key and a.is_primary)
           order by v.number desc limit 1), 0)
       or not exists (
            select 1 from issue_task_progress_rules r
            where r.issue_key = i.key and r.counted_version = i.tasks_version));
  if found then
    perform pg_notify('dispatch_task_progress_owed', '');
  end if;
  return null;
end
$$;
