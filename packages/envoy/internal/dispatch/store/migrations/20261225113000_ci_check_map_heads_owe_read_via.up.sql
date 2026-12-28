-- 20261225113000_ci_check_map_heads_owe_read_via.up.sql
--
-- ci_check_map_heads_owe (20261223064545_ci_check_maps) marks owed the check states of the issues
-- that hold each open pull request of the repository whose map head row moved. A parent's pull
-- request read through a fork (pull_request_heads.read_via, 20261222142000) is keyed under the
-- parent, while the check states settler and the results read take its CI from the fork's record
-- under the fork's map (delivery.AttributedHead.Repo), so a move of the fork's map changes the App and
-- the names its states stand on. The function marks too each open row whose read_via names the
-- repository, under the row's own repository and number, as the CI record watch marks such a row
-- for a write of the fork's record (delivery.recordedPullRequestOwed).
--
-- The first arm reads the rows of the repository itself. The second reads the rows that carry
-- read_via, the parent's pull requests alone, which pull_request_heads_read_via_head
-- (20261223055221) holds, so it scans few entries. A row that both arms find is marked once.
--
-- The release before this one runs the same trigger with the function this replaces, and its
-- settler reads every mark as this release's does, so it serves beside this one while the release
-- rolls (internal/dispatch/store/README.md, "Rolling releases"). Rolling back past it is an image
-- rollback alone: the function marks a parent's pull request too, which the release before settles
-- as it settles any mark.
create or replace function ci_check_map_heads_owe() returns trigger language plpgsql as $$
begin
  perform check_states_owe_pull_request(pr.repo, pr.number)
  from (select lower(h.repo) as repo, h.number from pull_request_heads h
        where lower(h.repo) = new.repo and h.state = 'open'
        union
        select lower(h.repo), h.number from pull_request_heads h
        where h.read_via is not null and lower(h.read_via) = new.repo and h.state = 'open') pr;
  return null;
end $$;
