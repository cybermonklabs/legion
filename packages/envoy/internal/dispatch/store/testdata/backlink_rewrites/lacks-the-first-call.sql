-- A control of TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue, which the census
-- refuses: it replaces issue_links and marks every issue as its last statement alone, so a key the
-- old relation named that the new one does not, and that no stored count names, is marked by
-- neither call.
set local lock_timeout = '500ms';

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
