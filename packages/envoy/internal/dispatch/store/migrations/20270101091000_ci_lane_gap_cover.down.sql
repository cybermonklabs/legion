create or replace function ci_window_evidence_current(p_repo text, p_head text, p_view jsonb)
returns boolean language sql stable as $$
    select coalesce(
        (p_view #>> '{evidence,generation}')::bigint = e.generation
        and (p_view #>> '{evidence,repository_id}')::bigint = e.repository_id
        and (p_view #>> '{evidence,lane_generation}')::bigint = e.lane_generation
        and coalesce((
            select p.stream_epoch from ci_event_positions p
            where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
            order by (p.durable = 'dispatch-ci-copies') desc limit 1
        ), 0) <= coalesce((p_view ->> 'stream_epoch')::bigint, 0)
        and not exists (
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and ((p_view -> 'passed') ? s.context or (p_view -> 'failed') ? s.context or (p_view -> 'running') ? s.context)
                and e.gap_to is not null
                and coalesce(ci_status_proved_at(s.newer_at, s.status_read_at, exists (
                    select from pull_request_heads h
                    where lower(h.repo) = lower(p_repo) and h.head_sha = p_head and h.state = 'open')) < e.gap_to, true))
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;

create or replace function ci_window_evidence_stamp(p_repo text, p_head text)
returns table (generation bigint, repository_id bigint, lane_generation bigint, gap_to timestamptz)
language sql stable as $$
    select coalesce(named.generation, 0) + coalesce(aliased.generation, 0), coalesce(r.id, 0),
        coalesce((select max(generation) from ci_lane_controls), 0), (select max(gap_to) from ci_event_gaps)
    from ci_evidence_repository_id(p_repo) as r(id)
    left join ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
    left join ci_head_evidence aliased on aliased.repo = 'id:' || r.id and aliased.head_sha = p_head
$$;

drop function ci_lane_gap_to();
drop function ci_loss_range_covered(ci_loss_recovery);
alter table ci_lane_controls drop column published_at;
drop trigger ci_receipt_version_rule on ci_receipt_debts;
drop function ci_receipt_version_rule();
alter table ci_receipt_debts drop column status_created_at;
alter table ci_receipt_debts drop column status_id;
alter table ci_receipt_debts drop column read_attempts;
alter table ci_receipt_debts drop column claim_versioned;
alter table ci_event_positions drop column ack_unproved_at;
alter table ci_event_positions drop column ledger_from;
alter table ci_event_positions drop column copy_first_at;
alter table ci_loss_recovery drop column receipt_ledger_covered_at;
drop table ci_receipt_commits;
alter table ci_event_gaps drop column unmeasured;
alter table ci_event_gaps drop column unapplied_from;
