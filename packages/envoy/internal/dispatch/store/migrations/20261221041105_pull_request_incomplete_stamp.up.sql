-- 20261221041105_pull_request_incomplete_stamp.up.sql
--
-- Records on a pull request's head row the read that left its attribution incomplete or last
-- stamped it so, so a later read whose answer rests on the row, on this process or another, can
-- name that read. Which log lines name the read's id is
-- docs/site/src/content/docs/dispatch/server/access-log.md's. It adds:
--
--   pull_request_heads.attribution_incomplete_by
--                        the id of the read the stamp names: a results read's log_id, the id a
--                        merge bot gate read makes, a result record's log_id, an intake's GitHub
--                        delivery id, or the id of a delivery reconcile pass or of a merge window
--                        refresh or reconcile pass; null where that read named none.
--   pull_request_heads.attribution_incomplete_cause
--                        why that read could not complete the row's attribution, cut to
--                        githubreads.CauseLimit bytes.
--   pull_request_heads.attribution_incomplete_at
--                        when that read was made.
--
-- pull_request_heads_whole_read is replaced by a body that does all 20261220230601's did and, where
-- it takes trust from a complete row of an at-risk source with no marker, on insert and update
-- alike, stamps the row with that judgement: no id, the cause 'judged before the whole
-- commit-history read', the moment of the write. pull_request_heads_whole_read_stamp, before
-- update, sorts after it: an update that changes attribution_complete, event_at, head_sha or state
-- and leaves the three as they were clears them. So a write of the release before, which names none
-- of them, clears the stamp where it changes one of those four columns, and its other writes keep
-- the stamp unless pull_request_heads_whole_read replaces it with its judgement.
--
-- Each column is nullable with no default, a change to the catalog alone. The alter table takes
-- ACCESS EXCLUSIVE on pull_request_heads, which the runner's one transaction holds to the commit;
-- the function and the trigger touch no row.
--
-- An image rollback leaves the columns and both triggers, so the release before's writes clear and
-- keep the stamps as above, and it reads none of the three. The .down.sql restores the schema
-- before this migration, 20261220230601's function among it; an operator runs it on a lasting
-- rollback.
alter table pull_request_heads
  add column attribution_incomplete_by text,
  add column attribution_incomplete_cause text,
  add column attribution_incomplete_at timestamptz;

create or replace function pull_request_heads_whole_read() returns trigger language plpgsql as $$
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
    new.attribution_incomplete_by := null;
    new.attribution_incomplete_cause := 'judged before the whole commit-history read';
    new.attribution_incomplete_at := now();
  end if;
  return new;
end $$;

create function pull_request_heads_whole_read_stamp() returns trigger language plpgsql as $$
begin
  if (new.attribution_incomplete_by, new.attribution_incomplete_cause, new.attribution_incomplete_at)
       is not distinct from (old.attribution_incomplete_by, old.attribution_incomplete_cause, old.attribution_incomplete_at)
     and (new.attribution_complete, new.event_at, new.head_sha, new.state)
       is distinct from (old.attribution_complete, old.event_at, old.head_sha, old.state)
  then
    new.attribution_incomplete_by := null;
    new.attribution_incomplete_cause := null;
    new.attribution_incomplete_at := null;
  end if;
  return new;
end $$;

create trigger pull_request_heads_whole_read_stamp before update on pull_request_heads
  for each row execute function pull_request_heads_whole_read_stamp();
