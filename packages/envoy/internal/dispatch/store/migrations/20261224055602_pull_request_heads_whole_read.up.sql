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
-- build names is never trusted) is unproven unless it is complete and holds the marker, and a row
-- of a safe source unless it is complete. The one-time update makes every open or merged complete
-- row of an at-risk source incomplete, its rule capped at 18, and check_states_owe_head_update,
-- redefined below to watch attribution_complete too, owes each credited issue's check states. The
-- cap reaches the rows this build proved at rule 20 that a lasting rollback left complete, when a
-- later boot applies this migration again: this build's head pass offers a row a read stamped again
-- only below 20, and one with a read_via only while it is merged and incomplete, so without the cap
-- it would read none of them again but the open ones with a read_via, which its parent pull
-- requests step reads once their read is an hour old, whatever their rule. It sets rule 20 on the
-- open and merged complete rows of the safe sources that rule 16 or 18 judged, since no history and
-- no title decides them. An incomplete one keeps its rule, below 20, so this build reads it again,
-- and a complete one an older rule judged keeps its rule too, since rule 16 can change the credit
-- of a branch that names another repository's issue.
--
-- pull_request_heads_whole_read, before insert or update, sorts after
-- pull_request_heads_unread_write, and pull_request_heads_whole_read_facts runs its function again
-- after it, on an update that names title. An update that leaves the marker as it was clears it
-- where it names title or changes the head, the base branch, the issue, the source or the
-- completeness, and one that changes the head or the base also clears the three key columns and
-- attribution_history_decided. Each build's write of a pull request's facts, its upsert of the
-- head, names title, the release before's and the builds before 20261224040000 among them, and the
-- row holds neither the body nor the commits that write's read met, so no stored column tells
-- whether that read changed an input that decides the credit: an edit that turns the body's
-- trailer into a plain mention of the same issue keeps the title, the issue and the source
-- title_body in a write of the release before, which reads at most 250 commits, while a trailer
-- past them may now decide the credit. A stamp, of checked_at, the rule or the read that left the
-- row incomplete, names no title and changes none of those columns, so it keeps the marker; this
-- build's complete write stores a fresh marker.
-- A complete row with no marker and an at-risk source becomes incomplete, its rule capped at 18,
-- the release before's own. That release's head pass offers a row a read stamped only below its
-- rule, so it reads such a row again only where its parent pull requests step reads an open row
-- with a read_via, once that row's read is an hour old whatever its rule, and writes it back
-- unmarked for the trigger to judge again. This build reads each such row again: its head pass
-- offers it below 20, except an open one with a read_via, which its parent pull requests step reads
-- once that row's read is an hour old.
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
-- before goes on serving over the rows the one-time update made incomplete with their read time:
-- its head pass reads again those with no read_via below its rule, 18, and its parent pull requests
-- step the open ones with a read_via once their read is an hour old, whatever their rule, but never
-- a merged one with a read_via that a read stamped. The rest wait for this build, whose head pass
-- offers each of them below 20.
--
-- An image rollback leaves the columns, both triggers and the constraint: the release before's
-- upsert names title and no marker, so it takes the marker of each row it updates, and its
-- complete write of an at-risk attribution is stored incomplete at a rule of at most 18; its stamp
-- keeps the marker and the credit. The .down.sql restores the schema before this migration, sets
-- rule 13 on each incomplete row of an at-risk source, which the release before's reconcile offers
-- again below its rule, and clears the read time of each incomplete merged row with a read_via,
-- which neither of that release's head selects takes and its parent pull requests step reads only
-- while no read time is stored; an operator runs it on a lasting rollback, after the down files of
-- 20261224055605, 20261224055604 and 20261224055603.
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
    elsif 'facts' = any(tg_argv) or (new.issue_key, new.attribution_source, new.attribution_complete, new.title)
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

create trigger pull_request_heads_whole_read_facts before update of title on pull_request_heads
  for each row execute function pull_request_heads_whole_read('facts');

drop trigger check_states_owe_head_update on pull_request_heads;
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.attribution_complete)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.attribution_complete))
  execute function check_states_owe_head();

update pull_request_heads set attribution_complete = false, attribution_rule = least(attribution_rule, 18)
where attribution_complete and state in ('open', 'merged')
  and attribution_source not in ('branch', 'external_link', 'github_issue_link');

update pull_request_heads set attribution_rule = 20
where attribution_rule in (16, 18) and attribution_complete and state in ('open', 'merged')
  and attribution_source in ('branch', 'external_link', 'github_issue_link');
