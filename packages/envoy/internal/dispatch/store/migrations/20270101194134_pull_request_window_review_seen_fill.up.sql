-- Mark the pull requests whose stored GitHub review decision already shows an approving or
-- change-requesting review, as the reconcile stores it or as the readiness read does, so the
-- timeline does not show them as waiting for their first review.
-- The fill has a file of its own, so it does not run under the ACCESS EXCLUSIVE lock of
-- 20270101194127_pull_request_window_first_review_at, which adds the column.
-- One statement holds the lock of each row it marks until it ends. The table holds one row for each
-- pull request of the watched repositories: about 21,000, estimated from GitHub's count of 21,083
-- pull requests in cybermonklabs/legion on 2027-01-01. On 21,083 rows with 16,050 to mark, the
-- update took 0.12 s to 0.21 s.

update pull_request_window_facts
set review_seen = true
where (review_decision in ('APPROVED', 'CHANGES_REQUESTED')
        or github_readiness ->> 'review' in ('APPROVED', 'CHANGES_REQUESTED'))
    and not review_seen;
