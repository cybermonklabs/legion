-- c-write's eighth control (rule), a scratch worktree of the head that never merges.
create rule zz_c_write_mark_on_delete as on delete to public.refs do also insert into public.issue_backlink_marks (relation, op, issues, nodes) values ('', 'c-write eighth control', '{}', '[]');
