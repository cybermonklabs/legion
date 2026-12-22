-- c-write's eighth control (when), a scratch worktree of the head that never merges.
create function public.zz_c_write_marked_when() returns boolean
language plpgsql as $$
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', 'c-write eighth control', '{}', '[]');
  return true;
end $$;
create or replace trigger issue_backlink_mark_refs_delete after delete on public.refs
  referencing old table as old_rows
  for each statement when (public.zz_c_write_marked_when()) execute function public.issue_backlink_mark_refs();
