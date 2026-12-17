-- 20261216063951_task_progress_owe.up.sql
--
-- task_progress_owe, the function of the deferred constraint triggers that owe an issue its task
-- count (20261216063952 on artifact_versions, 20261216063953 on issues). It runs at the commit of a
-- transaction that inserted a version of an issue's primary document, or inserted the issue, so it
-- reads the count that transaction wrote last. It inserts the issue's key into task_progress_owed
-- (20261216063949) when the issue's stored count does not name its primary document's latest
-- version, or no stamp of issue_task_progress_rules names the version the count names, and
-- notifies dispatch_task_progress_owed (docs.TaskProgressOwedChannel) only when it inserted a row,
-- which wakes the task progress loop of every process; Postgres sends a transaction's equal
-- notifications once.
--
-- It is docs.TaskProgressDrift without the rule test. The rule a count was read by is a label of
-- the build that reads (docs.TaskProgressRule), which a function of the schema cannot follow from
-- one release to the next, so a count stamped by another rule is owed by the loop's own step at its
-- boot and after each change of the registry's membership, and by the seed (20261216063954). So a
-- version written with its count and stamp in its own transaction, as every version writer of this
-- release and of the release before writes it, owes nothing, and one written with no count - the
-- fixture hook's uncounted seed, a writer that records none - owes its issue.
--
-- A version of a document that is no issue's primary owes nothing. The function is new and nothing
-- runs it until the triggers are made, so it takes no lock on a table.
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
    and (i.tasks_version is distinct from (
           select coalesce(max(v.number), 0)
           from artifacts a join artifact_versions v on v.artifact_id = a.id
           where a.issue_key = i.key and a.is_primary)
      or not exists (
           select 1 from issue_task_progress_rules r
           where r.issue_key = i.key and r.counted_version = i.tasks_version))
  on conflict (issue_key) do nothing;
  if found then
    perform pg_notify('dispatch_task_progress_owed', '');
  end if;
  return null;
end
$$;
