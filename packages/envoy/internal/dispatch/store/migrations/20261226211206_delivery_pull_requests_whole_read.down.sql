-- 20261226211206_delivery_pull_requests_whole_read.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261226211206 serving, after the down files of 20261226211209, 20261226211208 and
-- 20261226211207 and before those of 20261226211205 and 20261226211204: it restores
-- delivery_pull_requests as it stood before the up file, with delivery_pull_requests_changed as
-- 20261215043907 left it and delivery_pull_requests_attribution_unread as 20261222235000 left it,
-- and neither the trigger, its function nor the marker column. It locks delivery_pull_requests
-- alone, so it never holds one table's lock while it waits for another's, and a writer of the
-- release before that runs beside it closes no lock cycle with it. It deletes the migration's
-- version row last, so the next boot of a release that carries it applies it again.
drop trigger delivery_pull_requests_whole_read on delivery_pull_requests;
drop function delivery_pull_requests_whole_read();

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
    'attribution_gone_since', 'attribution_retry_after'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
  end if;
  return null;
end $$;

drop index delivery_pull_requests_attribution_unread;
alter table delivery_pull_requests drop column attribution_whole_read_at;
create index delivery_pull_requests_attribution_unread on delivery_pull_requests (merged_at desc)
  where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null
    or attribution_title_only_keys is null or attribution_inputs_stale)
    and not partial and unfetchable_at is null;

delete from schema_migrations where version = 20261226211206;
