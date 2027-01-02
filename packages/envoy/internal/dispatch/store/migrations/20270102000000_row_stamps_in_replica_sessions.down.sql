-- The stamps of the four tables fire outside a replica session only, as they did. The rights that the up file took stay
-- away, because nothing says who held them and no server needs one.
set local lock_timeout = '500ms';
lock table public.comment_list_marks, public.comment_watermarks, public.issues_never_appended, public.workflow_step_order
  in share row exclusive mode nowait;
alter table public.comment_list_marks enable trigger zz_row_security_stamp;
alter table public.comment_list_marks enable trigger zz_row_security_stamp_unfilled;
alter table public.comment_watermarks enable trigger zz_row_security_stamp;
alter table public.comment_watermarks enable trigger zz_row_security_stamp_unfilled;
alter table public.issues_never_appended enable trigger zz_row_security_stamp;
alter table public.issues_never_appended enable trigger zz_row_security_stamp_unfilled;
alter table public.workflow_step_order enable trigger zz_row_security_stamp;
alter table public.workflow_step_order enable trigger zz_row_security_stamp_unfilled;

delete from public.schema_migrations where version = 20270102000000;
