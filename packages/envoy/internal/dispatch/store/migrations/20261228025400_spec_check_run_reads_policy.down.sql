set local lock_timeout = '3s';
lock table only public.spec_check_run_reads in access exclusive mode;
alter policy dispatch_row_security on public.spec_check_run_reads using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
