-- The merge bot's two triggers read and write the stored heads of pull requests, which get a row rule. They run as their owner,
-- so that what they store does not depend on who made the write that fires them.
alter function public.merge_bot_group_first_readiness() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_bot_staging_first_readiness() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.merge_bot_group_first_readiness(), public.merge_bot_staging_first_readiness() from public;
