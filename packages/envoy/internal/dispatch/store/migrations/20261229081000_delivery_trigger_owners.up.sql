-- The triggers that count rank changes and keep the server's own records of deliveries run as their owner. With the rights
-- of the login whose write fires them, that login needs a right on each table that they write. No body changes, each has a
-- fixed search_path, and only its trigger calls it. The file changes functions alone and locks no table.
set local lock_timeout = '500ms';

alter function public.issue_filings_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_bot_index_staging_prefixes() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_filings_changed(),
    public.merge_bot_index_staging_prefixes(),
    public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz)
from public, dispatch_app, dispatch_row_limited;

-- delivery_rank_issue_revisions and delivery_rank_project_revisions: how often the inputs of the delivery rank changed.
-- When an issue's rank, priority, parent or completion changes:
alter function public.delivery_rank_issue_revision() security definer;
alter function public.delivery_rank_issue_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_issue_revision() from public;
-- When an issue gets or loses a blocker:
alter function public.delivery_rank_link_revision() security definer;
alter function public.delivery_rank_link_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_link_revision() from public;
-- When a project's rank order changes:
alter function public.delivery_rank_setting_revision() security definer;
alter function public.delivery_rank_setting_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_setting_revision() from public;
-- When a project's visibility changes:
alter function public.delivery_rank_visibility_revision() security definer;
alter function public.delivery_rank_visibility_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_visibility_revision() from public;

-- The four functions above call these two and give them the owner's rights, so they keep those of their caller.
alter function public.delivery_rank_advance_issue(text) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_advance_issue(text) from public;
alter function public.delivery_rank_advance_project(text) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_advance_project(text) from public;
