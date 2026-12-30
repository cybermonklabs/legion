-- 20261230080600_ci_lane_head_kind_holds.up.sql
--
-- The holds of a head after a CI-lane activation, kept by the kind of what they hold.
-- ci_lane_head_holds keeps one row per activation and head, so a head held by its statuses alone
-- (a backfill read cut its status list) could not also be held by its checks (a later read stopped
-- before it read them whole), and a hold of its checks could not narrow to its statuses once a later
-- read read every check list. Only the CI-lane intake and the backfill write this table, through
-- internal/dispatch/cievents (HoldHead, and the intake's hold when a status replaces one made before
-- the activation).
--
-- ci_lane_head_kind_holds: one row per activation, head and kind; a row holds the head as a whole
-- (head_before_activation) until a cover of that activation (ci_lane_covers) whose own stream
-- position is after the row's read_epoch and read_seq ends it, so a hold written after a cover
-- holds the head until a later cover.
--   generation           the activation.
--   repo, head_sha       the head, the repository lower case.
--   kind                 the kind of the first answer the read was about to publish, or of what it
--                        left unread: `status` holds the head by its commit statuses alone, which
--                        the check selection leaves out; any other kind holds it by its checks.
--   held_at              the database's clock at the write.
--   cause_delivery       the read or message that holds it: a backfill read that is about to
--                        publish its first answer of the head takes every hold of the head as its
--                        own, and ends them with its cover or with the hold of what it left unread.
--   read_epoch, read_seq the CI lane's notification stream position when the backfill run that
--                        holds the head began, epoch first; null for the intake's hold of a head
--                        whose stored status a newer one replaced, which any cover ends.
--
-- A new table: nothing existing is read or rewritten. Its foreign key takes a SHARE ROW EXCLUSIVE
-- lock on ci_lane_controls while the table is created, which holds off a lane control's write, and
-- no read, for that moment. The release before this one neither reads nor writes the table, and
-- this release still writes ci_lane_head_holds as before (its first writer's kind and cause, and
-- only while no cover of the head exists), so that release, serving beside this one during a roll,
-- sees every hold it reads. This release reads a ci_lane_head_holds row as a hold of its cause_kind
-- where this table holds no row of that activation and head and no cover of them exists, so a hold
-- the release before writes during the roll counts (see internal/dispatch/store/README.md,
-- "Rolling releases"). Its down file drops the table; the release before reads none of it. The read
-- role (dispatch_reader) reads every column, none of which holds a credential.
create table ci_lane_head_kind_holds (
    generation bigint not null references ci_lane_controls (generation),
    repo text not null,
    head_sha text not null,
    kind text not null,
    held_at timestamptz not null,
    cause_delivery text not null,
    read_epoch bigint,
    read_seq bigint,
    primary key (generation, repo, head_sha, kind)
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (generation, repo, head_sha, kind, held_at, cause_delivery, read_epoch, read_seq)
      on public.ci_lane_head_kind_holds to dispatch_reader;
  end if;
end
$$;
