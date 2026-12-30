-- pgmigrate:non-transactional
-- pull_request_heads_cross_head serves the arms that find a pull request whose head is another
-- repository's commit: check_states_owe_commit and ci_check_map_heads_owe (20261229023500),
-- delivery's HeadStoredAt and cievents' laneGapRule (INFRA-3663). It holds only the rows whose
-- head_repo is another repository than the row's key. A performance index: no constraint depends
-- on it. A failed concurrent build leaves an INVALID index of this name, which the runner drops
-- with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists pull_request_heads_cross_head
  on pull_request_heads (head_sha) where head_repo is not null and lower(head_repo) <> lower(repo);
