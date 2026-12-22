-- 20261222114409_task_progress_owed_seed.up.sql
--
-- Owes every issue whose stored task count is drift now (docs.TaskProgressDrift, with the rule of
-- the build that ships this, 'paragraph-task-markers-v1'): the drift the release before leaves to
-- the round its processes run at their boot, which no trigger owes, since the triggers
-- (20261222114407, 20261222114408) owe only what is written after them. It runs after both triggers
-- have committed, and their creation waited for every transaction that had written a version or an
-- issue, so a count written behind its version before the triggers stood is in the snapshot this
-- reads, and one written after them was owed by them. It appends a row for each such issue beside
-- any row the triggers appended already; the loop counts an issue once however many rows owe it,
-- and deletes them together. The loop of the release that ships this takes the rows at its boot.
--
-- One statement over every issue, once: it reads issues, artifacts, artifact_versions and
-- issue_task_progress_rules, taking no lock above ACCESS SHARE on any of them, and writes
-- task_progress_owed alone. It reads each issue's latest version through the join of a document's
-- versions, which takes every version of each primary document, as a read made once can.
insert into task_progress_owed (issue_key)
select i.key from issues i
where i.tasks_version is distinct from (
        select coalesce(max(v.number), 0)
        from artifacts a join artifact_versions v on v.artifact_id = a.id
        where a.issue_key = i.key and a.is_primary)
   or not exists (
        select 1 from issue_task_progress_rules r
        where r.issue_key = i.key and r.counted_version = i.tasks_version
          and r.rule = 'paragraph-task-markers-v1');
