-- 20261230052500_ci_repair_passes.up.sql
--
-- One row for each pass of the CI repair that sent GitHub a request, written right before that
-- request. A pass first deletes the rows that are 65 minutes old. If 17 are left, it sends GitHub
-- nothing. So the hourly bound of the repair's requests holds across restarts and lease moves.
--
-- The release before this one neither reads nor writes the table, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"): its passes are not
-- counted. The read role (dispatch_reader) reads the columns, which hold no credential.
--
-- statuses_alone names the App installations for which the pass asked GitHub for lost commit statuses
-- one by one. At most four of the rows may name one installation.
--
-- ci_repair_turns holds, for one App installation, whose turn it is at each of GitHub's two limits. A pass
-- writes the row at its end, so passes that may send one request each still serve every kind of read. A
-- lead over 0 gives the turn to the other kind: lost_lead to an object that the record proves
-- incomplete, open_lead to the lost object that is owed longest. The release before this one does not
-- write it, and an old row only moves the next turn.
create table ci_repair_passes (
    started_at timestamptz primary key,
    statuses_alone bigint[] not null default '{}'
);
create table ci_repair_turns (
    installation_id bigint primary key,
    rest_lost_lead integer not null,
    rest_open_lead integer not null,
    graphql_lost_lead integer not null,
    graphql_open_lead integer not null,
    rest_went_last boolean not null
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (started_at, statuses_alone) on public.ci_repair_passes to dispatch_reader;
    grant select (installation_id, rest_lost_lead, rest_open_lead, graphql_lost_lead, graphql_open_lead, rest_went_last)
      on public.ci_repair_turns to dispatch_reader;
  end if;
end
$$;
