-- These functions keep what the lists of issues read after every write of an issue and every event, and some of that is
-- hidden from the writer. Run as the writer, they would leave an issue below its newest event, and a policy would refuse a
-- write that the issue itself admits. Each keeps its other settings, and no row is read here.
alter function public.events_issue_last_event_delete() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_last_event_delete() from public;
alter function public.events_issue_last_event_insert() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_last_event_insert() from public;
alter function public.events_issue_last_event_truncate() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_last_event_truncate() from public;
alter function public.issue_folds_truncate() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_folds_truncate() from public;
alter function public.issue_folds_write() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_folds_write() from public;
alter function public.issues_never_appended_truncate() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issues_never_appended_truncate() from public;
alter function public.issues_never_appended_write() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issues_never_appended_write() from public;
