-- Run by hand. A login that has no right on the tables that these functions write can then no longer make the writes
-- that fire them.
alter function public.issue_filings_changed() security invoker;
alter function public.issue_filings_changed() reset search_path;
alter function public.merge_bot_index_staging_prefixes() security invoker;
alter function public.merge_bot_index_staging_prefixes() reset search_path;
grant execute on function public.issue_filings_changed(),
    public.merge_bot_index_staging_prefixes(),
    public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz)
to public;
alter function public.delivery_rank_issue_revision() security invoker;
alter function public.delivery_rank_issue_revision() reset search_path;
grant execute on function public.delivery_rank_issue_revision() to public;
alter function public.delivery_rank_link_revision() security invoker;
alter function public.delivery_rank_link_revision() reset search_path;
grant execute on function public.delivery_rank_link_revision() to public;
alter function public.delivery_rank_setting_revision() security invoker;
alter function public.delivery_rank_setting_revision() reset search_path;
grant execute on function public.delivery_rank_setting_revision() to public;
alter function public.delivery_rank_visibility_revision() security invoker;
alter function public.delivery_rank_visibility_revision() reset search_path;
grant execute on function public.delivery_rank_visibility_revision() to public;
alter function public.delivery_rank_advance_issue(text) reset search_path;
grant execute on function public.delivery_rank_advance_issue(text) to public;
alter function public.delivery_rank_advance_project(text) reset search_path;
grant execute on function public.delivery_rank_advance_project(text) to public;
