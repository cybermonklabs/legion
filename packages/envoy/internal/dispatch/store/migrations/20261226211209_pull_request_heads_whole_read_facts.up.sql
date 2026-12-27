-- 20261226211209_pull_request_heads_whole_read_facts.up.sql
--
-- Makes a write of a pull request's facts take the whole-read marker of its head row, and caps
-- the rule of the unmarked incomplete head rows that 20261226211205 left above 18.
--
-- pull_request_heads_whole_read is replaced by a body that does all 20261226211207's did and also
-- clears the marker on an update that leaves it as it was and changes title, or that reaches it
-- through pull_request_heads_whole_read_facts, which runs it again with the argument 'facts' on
-- every update that names title, changed or not. The two triggers sort after
-- pull_request_heads_unread_write and before pull_request_heads_whole_read_stamp. Each build's
-- write of a pull request's facts, its upsert of the head, names title, the release before's and
-- the builds before 20261224040000 among them, and the row holds neither the body nor the commits
-- that write's read met, so no stored column tells whether that read changed an input that decides
-- the credit: an edit that turns the body's trailer into a plain mention of the same issue keeps
-- the title, the issue and the source title_body in a write of the release before, which reads at
-- most 250 commits, while a trailer past them may now decide the credit. A stamp, of checked_at,
-- the rule or the read that left the row incomplete, names no title and changes none of those
-- columns, so it keeps the marker; this build's complete write stores a fresh marker.
--
-- The one-time update sets rule 18 on each open or merged row that is incomplete, holds no marker
-- and stands above 18. 20261226211205 leaves two kinds of such row: an at-risk row this build
-- proved at rule 20 that a lasting rollback left complete, which its first update makes incomplete
-- at its rule when a later boot applies it again, and an incomplete row of a safe source that rule
-- 16 or 18 judged, which its second update sets to rule 20. This build's head pass offers a row a
-- read stamped again only below 20, so without the cap it would read none of them again but an
-- open one with a read_via, which its parent pull requests step reads once its read is an hour
-- old, whatever its rule. A complete row, a row with a marker and a closed row keep their rule.
-- The update names attribution_rule alone, on rows that stay incomplete:
-- pull_request_heads_whole_read and pull_request_heads_whole_read_stamp leave them as they are,
-- check_states_owe_head_update, pull_request_heads_older_read and pull_request_heads_unread_write
-- watch columns it does not change, and the triggers of named columns do not fire, so it writes no
-- other table.
--
-- It changes pull_request_heads alone in its transaction (20261226211204 says why). create or
-- replace function locks no table; create trigger takes SHARE ROW EXCLUSIVE on pull_request_heads,
-- which the runner's transaction holds to the commit, so a write of a head row waits for that
-- moment while a read does not; the update reads the table once.
--
-- An image rollback leaves the function and the trigger, so the release before's upsert takes the
-- marker of each row it updates and stores its complete write of an at-risk attribution
-- incomplete at a rule of at most 18, stamped with that judgement; its stamp keeps the marker and
-- the credit. The .down.sql drops pull_request_heads_whole_read_facts and restores
-- pull_request_heads_whole_read as 20261226211207 left it, and keeps the rules the one-time update
-- set; an operator runs it on a lasting rollback, before the down files of 20261226211208,
-- 20261226211207, 20261226211206, 20261226211205 and 20261226211204.
create or replace function pull_request_heads_whole_read() returns trigger language plpgsql as $$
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
    new.attribution_incomplete_by := null;
    new.attribution_incomplete_cause := 'judged before the whole commit-history read';
    new.attribution_incomplete_at := now();
  end if;
  if tg_op = 'UPDATE' and not new.attribution_complete and new.attribution_whole_read_at is null
     and new.attribution_rule > 18
     and old.attribution_whole_read_at is not null
     and (new.attribution_incomplete_by, new.attribution_incomplete_cause, new.attribution_incomplete_at)
         is not distinct from (old.attribution_incomplete_by, old.attribution_incomplete_cause, old.attribution_incomplete_at)
  then
    new.attribution_rule := 18;
  end if;
  return new;
end $$;

create trigger pull_request_heads_whole_read_facts before update of title on pull_request_heads
  for each row execute function pull_request_heads_whole_read('facts');

update pull_request_heads set attribution_rule = 18
where not attribution_complete and attribution_whole_read_at is null
  and state in ('open', 'merged') and attribution_rule > 18;
