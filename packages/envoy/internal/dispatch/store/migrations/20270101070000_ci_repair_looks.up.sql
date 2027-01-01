-- 20270101070000_ci_repair_looks.up.sql
--
-- One row for each commit whose owed CI objects (ci_repair_needs) a pass of the CI repair read. The whole
-- view takes more than a minute once the record is full, so a pass reads it only at the commits that can
-- have another answer: those without a row, those whose generation (ci_head_evidence), repository id, place
-- or rules changed, and those that owed something (owes). Any row can go at any time, because that only
-- leads to another look.
--
-- askable says whether the needs 1 to 8 applied to the commit: they apply to the heads of pull requests
-- alone. quiet says whether need 9 applied: it also covers merge queue groups and pushes to the default
-- branch, and leaves out a commit which an open pull request has left behind. Both can change while no
-- generation moves, because a pull request that opens or closes stores no CI object.
--
-- rules is a digest of the view and of the functions that it calls, so a migration that changes one of
-- them makes every row old.
--
-- ci_evidence_repository_id also finds the id of a repository whose first object under a new name is a
-- suite. A message raises the generation of its commit under that id, so without it the row of the
-- repository's former name stayed good after the message.
--
-- The release before this one neither reads nor writes the table and reads the whole view, so it serves
-- beside this one while the release rolls (internal/dispatch/store/README.md, "Rolling releases"). The read
-- role (dispatch_reader) reads the columns, which hold no credential.
create table ci_repair_looks (
    repo text not null,
    head_sha text not null,
    generation bigint not null,
    repository_id bigint not null,
    owes boolean not null,
    quiet boolean not null,
    askable boolean not null,
    rules bigint not null,
    looked_at timestamptz not null,
    primary key (repo, head_sha)
);
create or replace function ci_evidence_repository_id(p_repo text) returns bigint language sql stable as $$
    select coalesce((
    select repository_id from ci_check_runs where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
    ), (
    select repository_id from ci_check_suites where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
    ))
$$;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, head_sha, generation, repository_id, owes, quiet, askable, rules, looked_at) on public.ci_repair_looks to dispatch_reader;
  end if;
end
$$;
