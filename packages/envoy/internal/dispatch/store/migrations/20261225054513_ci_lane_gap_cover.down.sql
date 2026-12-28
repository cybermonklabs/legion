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
                and s.last_message_at >= coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity')
                and s.last_message_at < e.gap_to)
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

drop function ci_status_known_at(ci_commit_statuses);
drop function ci_lane_gap_to();
drop function ci_loss_range_covered(ci_loss_recovery);
drop table ci_lane_copy_first;
alter table ci_lane_controls drop column published_at;
alter table ci_commit_statuses drop column known_at;
alter table ci_commit_statuses drop column known_status_created_at;
alter table ci_commit_statuses drop column known_status_id;
drop trigger ci_receipt_version_rule on ci_receipt_debts;
drop function ci_receipt_version_rule();
alter table ci_receipt_debts drop column status_created_at;
alter table ci_receipt_debts drop column status_id;
alter table ci_receipt_debts drop column read_attempts;
alter table ci_receipt_debts drop column claim_versioned;
alter table ci_event_positions drop column ack_unproved_at;
alter table ci_event_positions drop column ledger_from;
drop table ci_receipt_commits;
alter table ci_event_gaps drop column unmeasured;
alter table ci_event_gaps drop column unapplied_from;
drop table ci_lane_receipt_first;
