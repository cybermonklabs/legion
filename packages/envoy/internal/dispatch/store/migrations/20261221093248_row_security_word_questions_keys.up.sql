-- Apply the same stored-key test to reads and writes.
alter policy viewer on public.word_questions
	using (project = any ((select public.dispatch_viewer_projects())::text[]) or (project is null and ((select public.dispatch_viewer_open()) or parties && (select public.dispatch_viewer_parties()))))
	with check (project = any ((select public.dispatch_viewer_projects())::text[]) or (project is null and ((select public.dispatch_viewer_open()) or parties && (select public.dispatch_viewer_parties()))));
