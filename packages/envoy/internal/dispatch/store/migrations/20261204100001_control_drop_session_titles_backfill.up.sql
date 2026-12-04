-- owner: agents
-- A planted control of INFRA-7373's c-migration-lint, on a scratch branch that never merges:
-- legion-envoy-v35.87.0 runs FillSessionTitles at boot, which reads session_titles_backfill, so
-- the contract leg of that tag must fail and name it.
-- contract: legion-envoy-v35.87.0
-- squawk-ignore ban-drop-table
drop table session_titles_backfill;
