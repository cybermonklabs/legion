-- 20261220230601_pull_request_whole_commit_list.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261220230601 serving: it restores the schema that stood before the up file, with
-- check_states_owe_head_update as 20261206090020 left it, delivery_pull_requests_changed and
-- delivery_pull_requests_attribution_unread as 20261215043907 left them, and none of the three
-- triggers, their functions, the check constraint or the added columns. Once the trigger is gone,
-- it sets rule 13 on each incomplete row of an at-risk source, so the release before's reconcile,
-- which offers an open or merged row of a rule below 14 whether or not it is stamped read, offers
-- each open or merged one again. It deletes the migration's version row last, so the next boot of a
-- release that carries it applies it again.
-- It changes commit_pull_reads first, the table the serving head write of the release before
-- takes first, so a head write that runs beside it waits rather than deadlocks.
drop trigger commit_pull_reads_whole_answer on commit_pull_reads;
drop function commit_pull_reads_whole_answer();
alter table commit_pull_reads drop column answered_whole_at;

drop trigger pull_request_heads_whole_read on pull_request_heads;
drop function pull_request_heads_whole_read();

drop trigger check_states_owe_head_update on pull_request_heads;
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key))
  execute function check_states_owe_head();

alter table pull_request_heads
  drop constraint pull_request_heads_commit_keys_check,
  drop column attribution_whole_read_at,
  drop column attribution_commit_trailer_keys,
  drop column attribution_commit_keys,
  drop column attribution_commit_keys_head,
  drop column attribution_history_decided;

update pull_request_heads set attribution_rule = 13
where not attribution_complete and attribution_source not in ('branch', 'external_link', 'github_issue_link');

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
    or attribution_inputs_stale)
    and not partial and unfetchable_at is null;

delete from schema_migrations where version = 20261220230601;
