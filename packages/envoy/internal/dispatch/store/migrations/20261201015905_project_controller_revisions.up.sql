-- The daemon's latest intent survives manual clears. A null revision means Dispatch
-- has not yet received a versioned publication, including on a prerelease row.
-- Allow a revision-only row before the first visible controller change.
alter table project_controllers
  add column publication_revision bigint check (publication_revision >= 0),
  add column published_session text,
  alter column written_at drop not null;
