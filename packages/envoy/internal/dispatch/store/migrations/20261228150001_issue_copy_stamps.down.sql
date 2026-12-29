set local lock_timeout = '500ms';
drop trigger zz_row_security_stamp_unfilled on public.issue_last_event;
drop trigger zz_row_security_stamp on public.issue_last_event;
drop trigger zz_row_security_stamp_unfilled on public.issue_folds;
drop trigger zz_row_security_stamp on public.issue_folds;
drop function public.issue_last_event_row_security_stamp();
drop function public.issue_folds_row_security_stamp();
