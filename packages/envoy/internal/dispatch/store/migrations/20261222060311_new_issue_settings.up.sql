-- 20261222060311_new_issue_settings.up.sql — the search bar's new-issue label and session, as a
-- stored deployment setting that PUT and DELETE /api/v{1,2}/settings/new-issue write.
--
-- One row at most (singleton). No row means each process reads its environment default, as
-- before this table. This adds an empty table and touches no other: older binaries neither read
-- nor write it, so they keep their environment default during a rolling release, and an image
-- rollback can leave it in place.
create table new_issue_settings (
  singleton boolean primary key default true check (singleton),
  label text not null,
  session text not null,
  updated_by jsonb not null,
  updated_at timestamptz not null default now()
);
