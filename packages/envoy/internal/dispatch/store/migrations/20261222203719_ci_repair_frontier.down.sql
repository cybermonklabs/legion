do $$
declare
    t text;
begin
    foreach t in array array['ci_check_runs', 'ci_check_suites', 'ci_workflow_runs', 'ci_workflow_jobs',
        'ci_commit_statuses', 'pull_request_heads', 'pull_request_former_heads'] loop
        execute format('drop trigger ci_repair_frontier_insert on %I', t);
        execute format('drop trigger ci_repair_frontier_update on %I', t);
        execute format('drop trigger ci_repair_frontier_delete on %I', t);
    end loop;
end
$$;

drop function ci_repair_frontier_mark();
drop function ci_repair_frontier_refresh(integer, timestamptz);
drop function ci_repair_frontier_configure(bigint, bigint, bigint, bigint, timestamptz);
drop function ci_repair_frontier_counts(timestamptz, timestamptz, timestamptz);
drop function ci_repair_frontier_object_wins(ci_repair_frontier, timestamptz, timestamptz, timestamptz);
drop function ci_repair_frontier_eligible(ci_repair_frontier, timestamptz, timestamptz, timestamptz);
drop function ci_repair_frontier_head_ready(text, text);
drop function ci_repair_frontier_member(integer, text, text);
drop function ci_repair_frontier_due(integer, timestamptz, timestamptz, bigint, bigint, bigint, bigint);
drop function ci_repair_frontier_project(text[], text[]);
drop table ci_repair_frontier_waits;
drop table ci_repair_frontier;
drop table ci_repair_frontier_refreshed;
drop table ci_repair_dirty;
