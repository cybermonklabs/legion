-- Delivery operations keep server-owned records behind their declared request boundaries.
set local lock_timeout = '500ms';

alter function public.issue_facts_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issue_filings_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_bot_index_staging_prefixes() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_facts_changed(), public.issue_filings_changed(),
    public.merge_bot_index_staging_prefixes(),
    public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz)
from public, dispatch_app, dispatch_row_limited;
