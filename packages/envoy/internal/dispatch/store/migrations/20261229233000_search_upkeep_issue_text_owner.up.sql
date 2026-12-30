-- A write to an issue, to its document or to a version of it records the issue's title and its newest spec version for
-- the search upkeep. With its writer's rights the function finds neither where a row policy hides the issue from the
-- writer, and the upkeep then takes the issue to have no text. So it runs as the tables' owner.
--
-- Only the rights of a function change. That locks no table, and an image rollback needs nothing.
alter function public.search_upkeep_emit_issue_text(text[]) security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.search_upkeep_emit_issue_text(text[]) from public;
grant execute on function public.search_upkeep_emit_issue_text(text[]) to dispatch_app;
