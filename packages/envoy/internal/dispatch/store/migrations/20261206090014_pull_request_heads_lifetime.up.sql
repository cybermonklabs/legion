-- 20261206090014_pull_request_heads_lifetime.up.sql
--
-- Gives each pull request's head row the two moments that bound its current open lifetime, and the
-- head a push replaced to reach the stored head:
--
--   closed_at        the latest moment the pull request closed or merged: set by the trigger
--                    pull_request_heads_closed_at below on each update that names state and
--                    leaves it other than open, to the later of the stored closed_at and the
--                    write's event_at (now() where the write carries none). No push writes it.
--   opened_at        the latest moment a `reopened` event reopened the pull request. Only that
--                    event's write sets it: neither the first `opened` nor a push that moves a
--                    closed row to open.
--   head_before_sha  the `before` of the `synchronize` push whose head the row stores: the head
--                    that push replaced. A write that applies a push's head sets it, any other
--                    write that changes head_sha clears it, and a write that keeps the head keeps
--                    it.
--
-- A former head (20261206090015_pull_request_former_heads) belongs to the current open lifetime
-- only when its push came strictly after greatest(closed_at, opened_at), which is null for a pull
-- request that never closed. All three are null on every row this migration finds: a closed row
-- stored before it has no former head (Dispatch keeps none from before this release), and its
-- reopen sets opened_at.
--
-- No owe trigger watches the three columns (20261206090020_check_states_owe_pull_request_heads),
-- so a write of them alone marks no issue.
--
-- Postgres fires the BEFORE UPDATE triggers of pull_request_heads in the order of their names, so
-- pull_request_heads_closed_at runs before pull_request_heads_older_read, which can skip the
-- update (20261130131126): a skipped update writes nothing, closed_at included.
--
-- Three added nullable columns with no default, a function and a trigger: each statement changes
-- the catalog alone and reads no row, so the census admits the migration as catalog-only. The
-- alter takes ACCESS EXCLUSIVE on pull_request_heads to the commit, blocking reads as well as
-- writes until then; no statement scans or rewrites the table. The release before this one
-- neither reads nor writes the columns, and a write of it that closes a pull request sets
-- closed_at through the trigger, so it serves beside this one unchanged. The census answers 0.
alter table pull_request_heads
  add column closed_at timestamptz,
  add column opened_at timestamptz,
  add column head_before_sha text;

create function pull_request_heads_closed_at() returns trigger language plpgsql as $$
begin
  new.closed_at := greatest(coalesce(old.closed_at, '-infinity'::timestamptz), coalesce(new.event_at, now()));
  return new;
end $$;

create trigger pull_request_heads_closed_at before update of state on pull_request_heads
  for each row when (new.state <> 'open')
  execute function pull_request_heads_closed_at();
