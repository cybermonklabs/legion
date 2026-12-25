-- 20261224055602_pull_request_heads_whole_read.up.sql
--
-- The second of the three migrations that mark which stored rows a whole read of a pull request's
-- commits wrote (20261224055601 says which): it marks the attributions of pull_request_heads.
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
--   pull_request_heads.attribution_history_decided
--                        true where that history decided the credit: a commit trailer, a title or
--                        body mention, a commit mention, or no issue at all. The stored source
--                        cannot say so, since title_body holds a body trailer too.
--
-- A row of an at-risk source (any but branch, external_link and github_issue_link, so a value no
-- build names is never trusted) is unproven unless it is complete and holds the marker. The
-- one-time update makes every open or merged complete row of such a source incomplete, its rule
-- capped at 18, and check_states_owe_head_update, redefined below to watch attribution_complete
-- too, owes each credited issue's check states. The cap reaches the rows this build proved at rule
-- 20 that a lasting rollback left complete, when a later boot applies this migration again: this
-- build's reconcile offers a read row again only below 20, so without the cap it would read none
-- of them. It sets rule 20 on the open and merged rows of the safe sources that rule 16 or 18
-- judged, since no history and no title decides them; a row an older rule judged keeps its rule,
-- since rule 16 can change the credit of a branch that names another repository's issue.
--
-- pull_request_heads_whole_read, before insert or update, sorts after
-- pull_request_heads_unread_write. An update that leaves the marker as it was while it changes the
-- head, the base branch, the issue, the source, the completeness or the title clears the marker,
-- and one that changes the head or the base also clears the three key columns and
-- attribution_history_decided. The title counts because a sole title key and a body mention store
-- the same source, title_body, with commit trailers ranked between them: an edit that moves the
-- issue key from the title to the body keeps the issue and the source in a write of the release
-- before, which reads at most 250 commits, while a trailer past them may now decide the credit.
-- The row holds no body, so an update that changes the body alone keeps the marker.
-- A complete row with no marker and an at-risk source becomes incomplete, its rule capped at 18,
-- the release before's own: that release's reconcile offers a read row again only below its rule,
-- so it never reads such a row and writes it back unmarked for the trigger to judge again, and this
-- build's offers each row below 20.
-- The row an upsert proposes for a key already stored is left as proposed: the conflict arm reads
-- it as excluded and writes the stored row as an update, which the trigger judges then. The check
-- constraint holds the key columns null together, the keys' head the row's head, and a history
-- decided credit to rows with keys; it is added not valid, as no stored row holds a key.
--
-- It changes pull_request_heads alone in its transaction (20261224055601 says why). Its one-time
-- update fires check_states_owe_head_update, whose function reads issues, projects and
-- issue_external_links and inserts into check_states_owed while the transaction holds
-- pull_request_heads: ACCESS SHARE and ROW EXCLUSIVE, which no writer's lock conflicts with, so
-- it waits behind no writer there and closes no cycle. Each column is nullable with no default, a
-- change to the catalog alone. The alter table takes ACCESS EXCLUSIVE on pull_request_heads, which
-- the runner's transaction holds to the commit, and the one-time update and the rule stamp read
-- the open and merged rows once.
--
-- A boot that applies this migration and keeps failing 20261224055603 never serves, so the release
-- before goes on serving over the rows the one-time update made incomplete with their read time,
-- and its reconcile offers a read row again only below its rule, 18: it reads again those below 18,
-- and those at 18 are read again once this build serves, since its reconcile offers a read row
-- again below 20.
--
-- An image rollback leaves the columns, the trigger and the constraint: a complete write of an
-- at-risk attribution by the release before, which names no marker, is stored incomplete at a
-- rule of at most 18, unless the row holds a marker and the write leaves its head, base branch,
-- issue, source, completeness and title as they were, which keeps the marker and the credit. The
-- .down.sql restores the schema before this migration, sets rule 13 on each incomplete row of an
-- at-risk source, which the release before's reconcile offers again below its rule, and clears the
-- read time of each incomplete merged row with a read_via, which neither of that release's head
-- selects takes and its parent pull requests step reads only while no read time is stored; an
-- operator runs it on a lasting rollback, after the down files of 20261224055604 and
-- 20261224055603.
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
    elsif (new.issue_key, new.attribution_source, new.attribution_complete, new.title)
          is distinct from (old.issue_key, old.attribution_source, old.attribution_complete, old.title) then
      new.attribution_whole_read_at := null;
    end if;
  end if;
  if new.attribution_complete and new.attribution_whole_read_at is null
     and new.attribution_source not in ('branch', 'external_link', 'github_issue_link')
     and (tg_op = 'UPDATE'
          or not exists (select from pull_request_heads stored where stored.repo = new.repo and stored.number = new.number))
  then
    new.attribution_complete := false;
    new.attribution_rule := least(new.attribution_rule, 18);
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

update pull_request_heads set attribution_complete = false, attribution_rule = least(attribution_rule, 18)
where attribution_complete and state in ('open', 'merged')
  and attribution_source not in ('branch', 'external_link', 'github_issue_link');

update pull_request_heads set attribution_rule = 20
where attribution_rule in (16, 18) and state in ('open', 'merged')
  and attribution_source in ('branch', 'external_link', 'github_issue_link');
