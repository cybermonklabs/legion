-- 20270101032304_delivery_run_jobs_listing_marks.up.sql
-- A write of delivery_run_jobs' two every-attempt listing marks alone logs no delivery change of the
-- row. The delivery view shows neither mark, and observeRunJobs writes them and no other column
-- (20261228190147_delivery_job_observations). A write that changes another column as well logs as
-- before.
--
-- The body is 20261229080701's, with the two marks added to its ignored list. The block changes the
-- text alone, in the definition that the function has: a create or replace of its own would take back
-- what it does not repeat, such as security definer and the search_path that 20261229080701 gives the
-- function. It raises where the text is not 20261229080701's, which the md5 is of, and so writes over
-- no change that it does not know. It takes no lock on a table and leaves the function's rights as
-- they are, no stored row is written, and an image rollback needs no statement: the release before
-- writes neither mark.
do $replace$
declare
  replaced constant regprocedure := 'public.delivery_run_jobs_changed()';
  body constant text := $body$
declare
    ignored constant text[] := array['project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread',
        'attempts_listed_started_at', 'attempts_listed_completed_at'];
    r record;
    v_kind text;
    v_t timestamptz;
begin
    if tg_op = 'DELETE' then r := old; else r := new; end if;
    if tg_op = 'UPDATE' and (to_jsonb(old) - ignored) is not distinct from (to_jsonb(new) - ignored) then
        return null;
    end if;
    select kind, greatest(head_commit_at, started_at) into v_kind, v_t
    from delivery_runs where repo = r.repo and run_id = r.run_id;
    perform delivery_change_log('run_job', v_kind, r.repo, r.run_id::text, v_t, v_t);
    return null;
end $body$;
  definition text;
begin
  select replace(pg_get_functiondef(p.oid), p.prosrc, body) into definition
    from pg_catalog.pg_proc p where p.oid = replaced and md5(p.prosrc) = 'c097c10f6eef58f766be587741af06c0';
  if definition is null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('the body of %s is not the one that this migration replaces', replaced),
      hint = 'Another change replaced it: write that change and this one into one body.';
  end if;
  execute definition;
end
$replace$;
