-- Mark the pull requests whose stored GitHub review decision already shows an approving or
-- change-requesting review, as the reconcile stores it or as the readiness read does, so the
-- timeline does not show them as waiting for their first review.
-- The fill has a file of its own, so it does not run under the ACCESS EXCLUSIVE lock of
-- 20270101194127_pull_request_window_first_review_at, which adds the column.

update pull_request_window_facts
set review_seen = true
where (review_decision in ('APPROVED', 'CHANGES_REQUESTED')
        or github_readiness ->> 'review' in ('APPROVED', 'CHANGES_REQUESTED'))
    and not review_seen;
