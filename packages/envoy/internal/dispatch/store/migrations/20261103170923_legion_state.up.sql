-- replaces: 20261103170923_legion_state.up.sql sha256:3c269694bedf2afc1a5c20b1cb964536e70c8d6996b377645d6b99b04fbcc6bc
--
-- 20261103170923_legion_state.up.sql — what Dispatch records of each Legion daemon's state.
--
-- dispatch://INFRA-1077: when this shipped, Dispatch read each Legion daemon's
-- `GET /legion/v1/state` every minute from one replica (internal/dispatch/legion, the leased
-- `legion-state` loop) and recorded what changed, which the project's Legion board
-- (`GET /api/v1/projects/{key}/legion/board`) and the four Legion metrics
-- (internal/dispatch/legion/metrics) read. No recurring timer reads a daemon now: Dispatch's
-- intake takes each daemon's state events (20261118212431) and reads its state whole only for the
-- reasons legion's ReadReason constants name (internal/dispatch/legion/whole_read.go). This
-- migration creates the three tables that reading held: which daemon each project has, how each
-- read went, and every change a read found.
--
-- legion_settings is one row per project, the daemon Dispatch reads it from
-- (GET/PUT/DELETE /api/v1/projects/{key}/legion/daemon, api/settings_legion.go).
--
-- - project is the project's own key and the row's identity: one daemon per project.
-- - state_url is the daemon's base URL; a whole read (legion's Intake.readWhole) reads
--   `state_url + /legion/v1/state`. The
--   route holds it to an absolute http(s) URL with a host and no path, as Dispatch holds
--   DISPATCH_AGENT_SECRETS_URL.
-- - created_by is the actor that first set the project's setting, as repo_projects.created_by is
--   the actor that first mapped a repository; a later write of the same project changes the URL
--   and updated_at and keeps it.
-- - updated_at is when the row was last written.
--
-- legion_reads is appended, one row per read when this shipped, and since 20261118212431 also one
-- row per transaction of state events the intake applies: the freshness the board shows and the
-- last failure it names. A read that failed keeps its bytes, so a daemon answering more than the
-- cap, legion's ResponseLimit, reads as a size, not as silence.
--
-- - ok and error are one fact written twice over: a read that failed names why and one that
--   succeeded names nothing, which the check holds.
-- - bytes is what the daemon sent, as far as the read knows it. For an answer over the cap it is
--   the size the read's failure names: a Content-Length over the cap as the answer declared it,
--   which the read refuses before it reads any of the body, recorded as math.MaxInt32 where it is
--   larger, the most the column holds (legion's readBytes); or, for an answer with no
--   Content-Length, the point the read stopped (the cap and one byte), since no reader counts past
--   a body it refused.
-- - The index was the board's one read when this shipped: the newest row of a project. The board
--   now takes that row by recorded_at, through legion_reads_project_recorded_at (20261118212431).
--
-- legion_observations is append-only, one row per value that changed. A whole read (legion's
-- recordObservations) writes a row where the value differs from the newest row that project,
-- issue and field already hold, and a `null` row for each field whose newest row holds a value and
-- that a read of the project's own state no longer carries, so a read in which nothing moved
-- writes nothing, and an issue that left the daemon's state reads as absent from the read it left
-- at. A transaction of state events (the intake's recordEvents) writes a row for each field it
-- names whose value differs from that newest row. When this shipped, a sampler made a whole read
-- every minute and wrote every row. The fields are an issue's `phase`, `slot`,
-- `waiting_on`, `step_role`, `tree`, `generation` and `claim.<role>`, and the project's own
-- `admission` and `settings` (internal/dispatch/legion/state.go).
--
-- - issue_key is the daemon's own issue key and no foreign key: the daemon records issues of its
--   project, and Dispatch records what the daemon says whether or not it holds that issue itself.
-- - value is the field's value as JSON, `null` where the issue carries none, and the comparison
--   that decides whether to write a row is Postgres's own jsonb comparison, so no Go encoding
--   difference can write a row for a value that did not move.
-- - The unique index is the row's own identity, (project, issue_key, field, observed_at): one
--   value per field per moment. When this shipped it also served the newest-value lookup each
--   write made (an ordered scan of its first three columns); each write now reads the newest value
--   from legion_current, which the trigger of 20261117022936 keeps. The second index is for a read
--   of a project's changes over a window.
--
-- Three new tables no earlier release names: nothing existing is read or rewritten, and the
-- release before this one never names them, so it rolls
-- (`internal/dispatch/store/README.md`). Each foreign key takes SHARE ROW EXCLUSIVE on
-- projects, and the migration, one transaction with its version, holds it until it commits. The
-- identifier is the UTC moment this was written, as `migrationid` requires of every migration
-- past the numbered series.
-- replaces: 20261103170923_legion_state.up.sql sha256:e3c5f1a25cb12b2b5806bbfa45780156a3e95dcfc476f521ce267492aa7516e0
-- replaces: 20261103170923_legion_state.up.sql sha256:2da432f9899adbf8357a63fca061ed7f44fef77fcc7cd161fb5367d48ef08019
-- replaces: 20261103170923_legion_state.up.sql sha256:3be3d10ab852671d2630d651904028f1beccbf4a8dcb752c6692487369940f47
create table legion_settings (
  project text primary key references projects(key) on delete cascade,
  state_url text not null,
  created_by jsonb not null,
  updated_at timestamptz not null default now()
);

create table legion_reads (
  id bigserial primary key,
  project text not null references projects(key) on delete cascade,
  read_at timestamptz not null default now(),
  ok boolean not null,
  error text,
  bytes integer not null default 0 check (bytes >= 0),
  check (ok = (error is null))
);

create index legion_reads_project_read_at on legion_reads (project, read_at desc, id desc);

create table legion_observations (
  id bigserial primary key,
  project text not null references projects(key) on delete cascade,
  issue_key text not null,
  field text not null,
  value jsonb not null,
  observed_at timestamptz not null default now()
);

create unique index legion_observations_point on legion_observations (project, issue_key, field, observed_at);

create index legion_observations_project_observed_at on legion_observations (project, observed_at);
