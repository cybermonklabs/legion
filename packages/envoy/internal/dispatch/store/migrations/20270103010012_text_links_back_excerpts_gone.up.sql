-- 20270103010012_text_links_back_excerpts_gone.up.sql: a new version of a document owes nobody its passages.
--
-- No build that can still run keeps the passage of a link beside it.
set local lock_timeout = '500ms';

drop trigger text_links_back_excerpts on public.artifact_versions;
drop function public.text_links_back_excerpts();
