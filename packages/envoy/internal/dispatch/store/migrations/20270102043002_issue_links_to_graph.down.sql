-- A write of the release before then reaches issue_links alone, and the release that reads stated_links must not serve.
set local lock_timeout = '500ms';

drop trigger if exists issue_links_to_graph on public.issue_links;
drop function if exists public.issue_links_to_graph();
delete from public.release_pass_receipts where pass = 'stated-links-copy/needs';
