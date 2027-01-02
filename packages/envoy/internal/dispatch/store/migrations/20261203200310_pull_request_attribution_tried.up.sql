-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:64d7bfb021e31c3e742b3d0dbf0990fe26c4d21da68f1ce6f2ffab0384c60d24
-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:3d852be87cabd2a105b1cab0ffb36c1b3d083697c2ad40303731adf5e9d9292d
-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:7e8dec2753a802506cb7e236ce2abaadfbfe40ee7e6e9fe608024fbd3b89576e
-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:3f772420014cb3b2872c7b7bf21a20360455641c84002ed958721d6ba3cb0a8e
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- alter table delivery_pull_requests drop column attribution_tried_at;
-- delete from schema_migrations where version = 20261203200310;
--
-- The replaced function can stay: once the column is dropped, the name it ignores is in no row.
alter table delivery_pull_requests add column attribution_tried_at timestamptz;

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at'];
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
