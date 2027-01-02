-- Drops the copy of a merged commit's check runs. Nothing reads it, and the listener's record holds each run.
-- Its owner agreed to lose the stored rows: dispatch://INFRA-6722/ask/54826300-6988-4e4d-b5c3-4602f32cee67
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '3s';

-- legion-envoy-v91.0.0 stopped using ci_merged_head_runs.
-- squawk-ignore ban-drop-table
drop table public.ci_merged_head_runs;

-- A server reports a declared index that does not stand as one that is still to be built.
delete from public.index_build_declarations where schema = 'public' and table_name = 'ci_merged_head_runs';
