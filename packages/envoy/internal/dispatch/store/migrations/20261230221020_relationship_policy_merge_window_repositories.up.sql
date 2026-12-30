-- A request reads a row of merge_window_repositories where it may read what the row is about.
set local lock_timeout = '3s';
alter table only "public"."merge_window_repositories" enable row level security;
create policy dispatch_row_security on "public"."merge_window_repositories" to dispatch_app using ((((select public.dispatch_viewer_open())) and not lower("repo") = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("words_unread" is false or not lower("repo") = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])))) with check ((((select public.dispatch_viewer_open())) and not lower("repo") = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("words_unread" is false or not lower("repo") = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[]))));
create policy dispatch_other_roles on "public"."merge_window_repositories" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."merge_window_repositories" to dispatch_open using (true) with check (true);
