-- 20261230052446_pull_request_heads_whole_read.up.sql
--
-- The first of two migrations that mark which stored rows a whole read of a pull request's
-- commits wrote: this one pull_request_heads, 20261230052447 delivery_pull_requests. It marks the
-- attributions of pull_request_heads.
-- GitHub's list of a pull request's commits holds at most 250, the most GitHub's REST
-- documentation says it lists, with no next link past them, and the builds before this one counted
-- such a list of 250 whole: a row they stored complete may hold the credit of a trailer in the
-- listed commits while an older commit's trailer names another issue. The release before this one
-- keeps writing during the roll and names none of these columns, so a trigger, not a one-time
-- update alone, keeps the marks. It adds:
--
--   pull_request_heads.attribution_whole_read_at
--                        the whole-read marker, which this build's complete write of the row
--                        stores; no row stored before this migration holds one.
--   pull_request_heads.attribution_commit_trailer_keys, .attribution_commit_keys
--                        the trailer keys and the mentioned keys of the commits of the last whole
--                        history read, in commit order, '{}' where the history names none, and
--                        null where no history was read.
--   pull_request_heads.attribution_commit_keys_head
--                        the head those keys were read at, null with them.
--   pull_request_heads.attribution_history_repo, .attribution_history_base
--                        the repository whose pull request history gave those keys and the base
--                        commit that read captured; keys stand in only for that repository.
--   pull_request_heads.attribution_history_decided
--                        true where that history decided the credit: a commit trailer, a title or
--                        body mention, a commit mention, or no issue at all. The stored source
--                        cannot say so, since title_body holds a body trailer too.
--
-- Branch, external link, GitHub issue link and task binding can settle credit without a history
-- marker. The first update makes other open or merged complete rows incomplete and keeps their
-- rule and their blank proof columns. Among the sources that can settle credit without history,
-- the second update sets rule 21 on complete open or merged rows last judged by rule 16, 18 or 20
-- that hold both provider IDs. Incomplete rows, rows without both IDs and rows judged under older
-- rules keep their rule so the reconcile can read them. Rule 16 can change the credit of a branch
-- that names another repository's issue.
--
-- pull_request_heads_whole_read, before insert or update, sorts after
-- pull_request_heads_unread_write. An update that leaves the marker as it was while it changes the
-- head, the base branch, the issue, the source or the completeness clears the marker, and one that
-- changes the head or the base also clears the three key columns and attribution_history_decided.
-- A complete row with no marker and a source that needs history becomes incomplete at a rule of
-- at most 20, the previous release's own rule. That release offers an already checked row again
-- only below 20, so its successful rule-20 write ends the offer. This build offers these rows
-- below 21, within the same batch limit.
-- The row an upsert proposes for a key already stored is left as proposed: the conflict arm reads
-- it as excluded and writes the stored row as an update, which the trigger judges then. The check
-- constraint holds the key columns null together, the keys' head the row's head, and a history
-- decided credit to rows with keys; it is added not valid, as no stored row holds a key.
--
-- It changes pull_request_heads alone in its transaction, so it never holds pull_request_heads and
-- delivery_pull_requests together: the release before's writers take those tables, and a pull
-- request's advisory lock, in orders that would close a cycle with a migration that held both, and
-- Postgres ends such a cycle with 40P01 after deadlock_timeout, before the runner's lock_timeout.
-- The first update fires check_states_owe_head_update and check_scope_owe_head_update for the
-- credited issues. The delivery_rank_pull_inputs trigger also stages affected project revisions
-- when delivery rank is enabled. The separate delivery migration makes the delivery backfill
-- read the stored inputs again once its new index applies.
-- Each column is nullable with no default, a change to the catalog alone. The alter table takes
-- ACCESS EXCLUSIVE on pull_request_heads, which the runner holds to the commit.
--
-- An image rollback leaves the columns, the trigger and the constraint. A complete legacy write
-- whose credit needs history is stored incomplete at a rule of at most 20 if it has no marker.
-- A write that leaves the head, base branch, issue, source and completeness as they were keeps
-- an existing marker. The final migration adds title to that check for a facts write.
-- For a lasting rollback, run this down file after those of versions 20261230052450 through
-- 20261230052447 in descending order. It restores the previous schema and sets rule 13 on the
-- affected incomplete rows so the previous release can select them again.
alter table pull_request_heads
  add column attribution_whole_read_at timestamptz,
  add column attribution_commit_trailer_keys text[],
  add column attribution_commit_keys text[],
  add column attribution_commit_keys_head text,
  add column attribution_history_repo text,
  add column attribution_history_base text,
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
      new.attribution_history_repo := null;
      new.attribution_history_base := null;
      new.attribution_history_decided := null;
    elsif (new.issue_key, new.attribution_source, new.attribution_complete)
          is distinct from (old.issue_key, old.attribution_source, old.attribution_complete) then
      new.attribution_whole_read_at := null;
    end if;
  end if;
  if new.attribution_complete and new.attribution_whole_read_at is null
     and new.attribution_source not in ('branch', 'external_link', 'github_issue_link', 'task_binding')
     and (tg_op = 'UPDATE'
          or not exists (select from pull_request_heads stored where stored.repo = new.repo and stored.number = new.number))
  then
    new.attribution_complete := false;
    new.attribution_rule := least(new.attribution_rule, 20);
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
  and attribution_source not in ('branch', 'external_link', 'github_issue_link', 'task_binding');

update pull_request_heads set attribution_rule = 21
where attribution_complete and attribution_rule in (16, 18, 20) and state in ('open', 'merged')
  and attribution_source in ('branch', 'external_link', 'github_issue_link', 'task_binding')
  and pull_repository_id > 0 and pull_request_id > 0;
