-- A migration TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue admits: it replaces
-- issue_links, a relation the backlink count reads, by create, copy, drop and rename, which fire
-- none of its triggers, and marks every issue before its first change and as its last statement.
set local lock_timeout = '500ms';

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
