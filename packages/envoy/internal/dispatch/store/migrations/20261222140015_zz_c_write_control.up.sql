-- c-write's eighth control (default), a scratch worktree of the head that never merges.
create function public.zz_c_write_marked_default() returns text
language plpgsql as $$
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', 'c-write eighth control', '{}', '[]');
  return 'marked';
end $$;
alter table public.document_blocks add column zz_c_write_marked text default public.zz_c_write_marked_default();
