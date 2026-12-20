-- c-write's eighth control (view), a scratch worktree of the head that never merges.
create function public.zz_c_write_marked_view() returns integer
language plpgsql as $$
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', 'c-write eighth control', '{}', '[]');
  return 1;
end $$;
create view public.zz_c_write_marking_view as select public.zz_c_write_marked_view() as marked;
