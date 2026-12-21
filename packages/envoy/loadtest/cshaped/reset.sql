-- The head's database put back in a cutover's state between two of its starts, with Postgres up
-- and the head's server stopped: no definition of the count, so the next start registers it and
-- its fill begins; no stored count, issue mark, raw mark, claim or report; and the sweep's day
-- unserved, so the next start sweeps as a cutover's first start does.
\set ON_ERROR_STOP on
begin;
-- A second definition is another build's, which this reset does not know how to put back.
do $$
begin
  if (select count(*) from public.issue_backlink_count_definitions) > 1 then
    raise exception 'the database holds % backlink count definitions, want at most one',
      (select count(*) from public.issue_backlink_count_definitions);
  end if;
end $$;
delete from public.issue_backlink_counts c using public.issue_backlink_count_definitions d where c.definition_id = d.id;
delete from public.issue_backlink_issue_marks m using public.issue_backlink_count_definitions d where m.definition_id = d.id;
-- Its queue rows and reports go with it, on delete cascade.
delete from public.issue_backlink_count_definitions;
delete from public.issue_backlink_count_claims;
delete from public.issue_backlink_marks;
-- duty.ExclusiveAttempt records a served day under the lease's name and under name/period, and
-- either row serves the day.
delete from public.duty_passes where lease = 'backlink-count-sweep' or lease like 'backlink-count-sweep/%';
-- A row left of a definition no longer registered would be read as stored by the next start.
do $$
begin
  if exists (select from public.issue_backlink_counts) or exists (select from public.issue_backlink_issue_marks)
      or exists (select from public.issue_backlink_mark_queue) or exists (select from public.issue_backlink_count_reports) then
    raise exception 'the reset left rows of a backlink count definition';
  end if;
end $$;
commit;
vacuum (analyze) public.issue_backlink_count_definitions, public.issue_backlink_mark_queue, public.issue_backlink_count_reports,
  public.issue_backlink_counts, public.issue_backlink_issue_marks, public.issue_backlink_count_claims, public.issue_backlink_marks,
  public.duty_passes;
