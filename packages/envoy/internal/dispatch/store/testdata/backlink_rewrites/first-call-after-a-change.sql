-- A control of TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue, which the census
-- refuses: its first change of issue_links comes before its first mark of every issue, so the
-- first mark no longer reads the old relation whole.
set local lock_timeout = '500ms';

delete from public.issue_links where issue_key = target_key;

select public.issue_backlink_mark_every_issue('issue_links replaced');

create table public.issue_links_replacement (like public.issue_links including all);
insert into public.issue_links_replacement select * from public.issue_links;
drop table public.issue_links cascade;
alter table public.issue_links_replacement rename to issue_links;

create trigger issue_backlink_mark_issue_links_insert after insert on public.issue_links
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_issue_links();
create trigger issue_backlink_mark_issue_links_update after update on public.issue_links
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_issue_links();
create trigger issue_backlink_mark_issue_links_delete after delete on public.issue_links
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_issue_links();
create trigger issue_backlink_mark_issue_links_truncate before truncate on public.issue_links
  for each statement execute function public.issue_backlink_mark_truncate();

select public.issue_backlink_mark_every_issue('issue_links replaced');
