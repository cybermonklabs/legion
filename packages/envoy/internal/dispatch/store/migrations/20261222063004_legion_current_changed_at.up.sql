-- 20261222063004_legion_current_changed_at.up.sql
--
-- legion_current.changed_at is when the field took the value its row holds: the moment of the
-- newest row whose value is distinct from the row before it, so the moment the value changed, and
-- null where Dispatch has stored no change of the field (its first row, or rows that never moved).
-- The board shows each card's current phase from when that phase began, and without the event
-- store that is the one age it shows; every reader takes it as `coalesce(changed_at,
-- observed_at)` (legion.ReadCurrent, legion.ReadIssue), since a field with no change stored began,
-- as far as Dispatch knows, when it was first observed. One issue's read tells "Dispatch saw the
-- phase begin" from "this is the first phase it saw" by changed_at being set
-- (IssueCurrent.PhaseStartSeen), which it read from legion_observations' history before.
--
-- A change's moment is the daemon's own where it sent one: legion_observations.changed_at, which
-- the intake writes on the rows of a state message, the message's `at` (legion's recordEvents),
-- and leaves null on the rows of a whole read, whose moment is the read's own. A row's observed_at
-- stays the moment that orders the rows of a field, which for an event's row is its `at` or 1 µs
-- after the field's newest row where that is later (the daemon's clock and Dispatch's differ), so
-- observed_at is not the message's `at` where the two clocks disagree, and changed_at is. A row
-- with no changed_at, a whole read's and every row the build before this one writes, changed at
-- its observed_at.
--
-- The fill reads each field's history once, in the order legion_observations_point keeps it, and
-- takes the newest row whose value is distinct from the row before it, at its moment
-- (`coalesce(changed_at, observed_at)`, the column being new, observed_at); a field whose rows
-- never moved stays null. legion_current holds the newest row of each field, so the newest change
-- is the one its value began at.
--
-- legion_observations_current(), the function the statement-level trigger on legion_observations
-- runs (20261117022936_legion_current), is replaced so each upsert keeps changed_at: of the rows a
-- statement wrote of one field, in the order they were observed, each row's predecessor is the
-- statement's row before it, or the row legion_current held for a statement's first row; changed_at
-- is the moment of the newest of the rows whose value is distinct from a predecessor, and where no
-- row is, the one legion_current held, null for a field that had no row. So a field's first row is
-- null, a row whose value moved takes its moment, and a row that repeats the value keeps the
-- moment the value began at. The rest of the upsert is as it was: a row older than the one held
-- leaves it.
--
-- Two tables in one migration, as 20261117022936 made them, since the trigger's function writes
-- the one from the other. Locks, in the intake's order, which inserts into legion_observations and
-- then, in its trigger, upserts legion_current: SHARE ROW EXCLUSIVE on legion_observations first,
-- which waits for the writes in flight and holds off every other until the commit, so no row lands
-- between the fill and the new function, and no write upserts legion_current through the old one
-- after the fill; then its ALTER's ACCESS EXCLUSIVE, which no writer waits behind, every one being
-- held off already; then legion_current's ALTER's ACCESS EXCLUSIVE, which holds off the board's
-- reads of it for the fill, one read of the history and one update of each row legion_current
-- holds. Neither ALTER rewrites its table: each adds a nullable column with no default.
--
-- Additive: two nullable columns, which no build before this one reads or writes, and a function
-- whose every write the build before reads as it read the old one's; that build's writes go
-- through the new function too, so changed_at stays kept during the roll, its event rows changed
-- at their observed_at. Rolling back is an image rollback: the columns and the function stay, and
-- the build before neither reads the one nor depends on the other's old body.
lock table legion_observations in share row exclusive mode;

alter table legion_observations add column changed_at timestamptz;

alter table legion_current add column changed_at timestamptz;

create or replace function legion_observations_current() returns trigger language plpgsql as $$
begin
  with ordered as (
    select written.project, written.issue_key, written.field, written.value, written.observed_at,
      coalesce(written.changed_at, written.observed_at) as moment,
      coalesce(lag(written.value) over (
        partition by written.project, written.issue_key, written.field order by written.observed_at
      ), held.value) as before
    from written
    left join legion_current held
      on held.project = written.project and held.issue_key = written.issue_key and held.field = written.field
  ), newest as (
    select distinct on (project, issue_key, field) project, issue_key, field, value, observed_at
    from ordered
    order by project, issue_key, field, observed_at desc
  ), moved as (
    select distinct on (project, issue_key, field) project, issue_key, field, moment
    from ordered
    where before is not null and before is distinct from value
    order by project, issue_key, field, observed_at desc
  )
  insert into legion_current (project, issue_key, field, value, observed_at, changed_at)
  select newest.project, newest.issue_key, newest.field, newest.value, newest.observed_at, moved.moment
  from newest
  left join moved
    on moved.project = newest.project and moved.issue_key = newest.issue_key and moved.field = newest.field
  on conflict (project, issue_key, field) do update
     set value = excluded.value, observed_at = excluded.observed_at,
         changed_at = coalesce(excluded.changed_at, legion_current.changed_at)
   where excluded.observed_at > legion_current.observed_at;
  return null;
end;
$$;

update legion_current kept
   set changed_at = moved.moment
  from (
    select distinct on (history.project, history.issue_key, history.field)
      history.project, history.issue_key, history.field, coalesce(history.changed_at, history.observed_at) as moment
    from (
      select project, issue_key, field, value, observed_at, changed_at,
        lag(value) over (partition by project, issue_key, field order by observed_at) as before
      from legion_observations
    ) history
    where history.before is not null and history.before is distinct from history.value
    order by history.project, history.issue_key, history.field, history.observed_at desc
  ) moved
 where kept.project = moved.project and kept.issue_key = moved.issue_key and kept.field = moved.field;
