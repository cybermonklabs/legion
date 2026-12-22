-- 20261220230601_pull_request_whole_commit_list.up.sql
--
-- Which stored attributions a whole read of the pull request's commits wrote. GitHub's list of a
-- pull request's commits holds at most 250, the most GitHub's REST documentation says it lists,
-- with no next link past them, and the builds before this one counted such a list of 250 whole: a
-- row they stored complete may hold the credit of a trailer in the listed commits while an older
-- commit's trailer names another issue. Nothing a row holds says how its commits were read, and the
-- release before this one names only its own columns, so a raised rule or a one-time update alone
-- would be undone by its writes during the roll. So:
--
--   pull_request_heads.attribution_whole_read_at
--                        when a write that read every source whole, the commits included where
--                        they could decide (or judged them from the stored keys of a whole history
--                        read at the same head and base branch, where its own history read
--                        failed), stored the row's attribution; null where none did: every row
--                        stored before this migration, every row the release before inserts or
--                        updates to another head, base branch, issue, source or completeness, and
--                        a row an incomplete write left.
--   pull_request_heads.attribution_commit_trailer_keys, .attribution_commit_keys
--                        the trailer keys and the mentioned keys of the commits of the last whole
--                        history read, in commit order, '{}' where the history names none, and
--                        null where no history was read.
--   pull_request_heads.attribution_commit_keys_head
--                        the head those keys were read at, null with them.
--   pull_request_heads.attribution_history_decided
--                        true where that history decided the credit: a commit trailer, a title or
--                        body mention, a commit mention, or no issue at all. The stored source
--                        cannot say so, since title_body holds a body trailer too.
--   delivery_pull_requests.attribution_whole_read_at
--                        when a whole read stored the row's attribution inputs; null where none did.
--   commit_pull_reads.answered_whole_at
--                        when this build recorded the pair's answer; null where the release before
--                        recorded it from cut lists.
--
-- A row is unproven where its source is at risk (any but branch, external_link and
-- github_issue_link, so a value no build names is never trusted) and it holds no marker. The
-- one-time update takes trust from every open or merged complete row of such a source, which a
-- cut list may have credited; it reads only the stored source. It owes each credited issue's check
-- states, since check_states_owe_head_update, redefined below, watches attribution_complete too.
-- The open and merged rows of the safe sources that rule 14 judged read rule 15, which judges them
-- alike, since no history decides them, so the reconcile's rule arm (< 15) offers none of them
-- again; it still offers a row of any source judged below 14, and a safe row the release before
-- writes at 14 during the roll.
--
-- pull_request_heads_whole_read, before insert or update, sorts after
-- pull_request_heads_unread_write. An update that leaves the marker as it was while it changes the
-- head, the base branch, the issue, the source or the completeness clears the marker, and one that
-- changes the head or the base also clears the three key columns and attribution_history_decided,
-- so keys never outlive the head and base they were read at, whoever writes. A complete row with no
-- marker and an at-risk source becomes incomplete at a rule of at most 14, which this build's
-- reconcile offers where the row is open or merged (its rule arm where the row is stamped read, its
-- unread arm where not); the release before's (< 14) offers it only while its rule stays below 14,
-- and that release's own write of the row stamps 14, so the two never loop. The row an upsert
-- proposes for a key already stored is left as proposed: the conflict arm reads it as excluded and
-- writes the stored row as an update, which the trigger judges then, so an upsert that changes no
-- attribution fact keeps the marker. The check constraint holds the key columns null together, the
-- keys' head the row's head, and a history decided credit to rows with keys; it is added not valid,
-- as no stored row holds a key.
--
-- delivery_pull_requests_whole_read clears the delivery row's marker on an update that changes
-- any of the seven input columns and leaves the marker as it was, and delivery_pull_requests_changed
-- ignores the marker, which no view reads. delivery_pull_requests_attribution_unread takes a row
-- with no marker, so the backfill reads again every stored row that is not partial and not
-- unfetchable; the release before's condition implies the new predicate, so every row it wants is
-- in the new index.
-- commit_pull_reads_whole_answer clears the pair's marker on any update that does not write it,
-- such as the release before's upsert, which sets answered again and raises not_before.
--
-- Each column is nullable with no default, a change to the catalog alone. The alter table takes
-- ACCESS EXCLUSIVE on pull_request_heads, then on delivery_pull_requests, then on
-- commit_pull_reads, the order UpsertPullRequestHead locks the first two in, and the runner's one
-- transaction holds each to the commit. The one-time update and the rule stamp read the open and
-- merged rows of pull_request_heads once, and the index build reads the delivery population's
-- merged pull requests.
--
-- An image rollback leaves the columns and the triggers. The release before then writes each
-- at-risk attribution it writes incomplete at rule 14, except a row this release proved whose
-- head, base branch, issue, source and completeness that write leaves as they were, which keeps its
-- marker and its credit. Its rule arm (< 14) never offers a row it wrote at 14 again, so the checks
-- of other issues that meet those rows read not known for as long as the rollback lasts, and a
-- merged row's own issue keeps the credit the row holds. The .down.sql restores the schema before
-- this migration and sets rule 13 on each incomplete row of an at-risk source, so the release
-- before's reconcile offers the open and merged ones again; an operator runs it on a lasting
-- rollback.
alter table pull_request_heads
  add column attribution_whole_read_at timestamptz,
  add column attribution_commit_trailer_keys text[],
  add column attribution_commit_keys text[],
  add column attribution_commit_keys_head text,
  add column attribution_history_decided boolean;

alter table pull_request_heads add constraint pull_request_heads_commit_keys_check check (
  num_nulls(attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head) in (0, 3)
  and (attribution_commit_keys_head is null or attribution_commit_keys_head = head_sha)
  and (attribution_history_decided is not true or attribution_commit_keys_head is not null)
) not valid;

create function pull_request_heads_whole_read() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.attribution_whole_read_at is not distinct from old.attribution_whole_read_at then
    if (new.head_sha, new.base_ref) is distinct from (old.head_sha, old.base_ref) then
      new.attribution_whole_read_at := null;
      new.attribution_commit_trailer_keys := null;
      new.attribution_commit_keys := null;
      new.attribution_commit_keys_head := null;
      new.attribution_history_decided := null;
    elsif (new.issue_key, new.attribution_source, new.attribution_complete)
          is distinct from (old.issue_key, old.attribution_source, old.attribution_complete) then
      new.attribution_whole_read_at := null;
    end if;
  end if;
  -- The row an upsert proposes is no insert where its key is stored: its conflict arm writes it as
  -- an update, which this trigger judges then, and the arm reads the proposed row as excluded.
  if new.attribution_complete and new.attribution_whole_read_at is null
     and new.attribution_source not in ('branch', 'external_link', 'github_issue_link')
     and (tg_op = 'UPDATE'
          or not exists (select from pull_request_heads stored where stored.repo = new.repo and stored.number = new.number))
  then
    new.attribution_complete := false;
    new.attribution_rule := least(new.attribution_rule, 14);
  end if;
  return new;
end $$;

create trigger pull_request_heads_whole_read before insert or update on pull_request_heads
  for each row execute function pull_request_heads_whole_read();

drop trigger check_states_owe_head_update on pull_request_heads;
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.attribution_complete)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.attribution_complete))
  execute function check_states_owe_head();

update pull_request_heads set attribution_complete = false
where attribution_complete and state in ('open', 'merged')
  and attribution_source not in ('branch', 'external_link', 'github_issue_link');

update pull_request_heads set attribution_rule = 15
where attribution_rule = 14 and state in ('open', 'merged')
  and attribution_source in ('branch', 'external_link', 'github_issue_link');

alter table delivery_pull_requests add column attribution_whole_read_at timestamptz;

create function delivery_pull_requests_whole_read() returns trigger language plpgsql as $$
begin
  if new.attribution_whole_read_at is not distinct from old.attribution_whole_read_at
     and (new.attribution_title_keys, new.attribution_cited_issues, new.attribution_branch_keys,
          new.attribution_commit_keys, new.attribution_body_trailer_keys, new.attribution_commit_trailer_keys,
          new.attribution_head_repo)
         is distinct from
         (old.attribution_title_keys, old.attribution_cited_issues, old.attribution_branch_keys,
          old.attribution_commit_keys, old.attribution_body_trailer_keys, old.attribution_commit_trailer_keys,
          old.attribution_head_repo)
  then
    new.attribution_whole_read_at := null;
  end if;
  return new;
end $$;

create trigger delivery_pull_requests_whole_read before update on delivery_pull_requests
  for each row execute function delivery_pull_requests_whole_read();

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
    'attribution_gone_since', 'attribution_retry_after', 'attribution_whole_read_at'];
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

-- The ALTER above already holds ACCESS EXCLUSIVE on the table until the commit, so a concurrent
-- drop or build would block nothing less, and neither can run inside this transaction, which the
-- ALTER needs to precede the build (the predicate names its column). The table holds the delivery
-- population's merged pull requests.
-- squawk-ignore require-concurrent-index-deletion
drop index delivery_pull_requests_attribution_unread;
-- squawk-ignore require-concurrent-index-creation
create index delivery_pull_requests_attribution_unread on delivery_pull_requests (merged_at desc)
  where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null
    or attribution_inputs_stale or attribution_whole_read_at is null)
    and not partial and unfetchable_at is null;

alter table commit_pull_reads add column answered_whole_at timestamptz;

create function commit_pull_reads_whole_answer() returns trigger language plpgsql as $$
begin
  if new.answered_whole_at is not distinct from old.answered_whole_at then
    new.answered_whole_at := null;
  end if;
  return new;
end $$;

create trigger commit_pull_reads_whole_answer before update on commit_pull_reads
  for each row execute function commit_pull_reads_whole_answer();
