-- pgmigrate:non-transactional
-- replaces: 20261120140001_events_issue_claim.up.sql sha256:2effafce718746a1cdb4936bc14ccb04aad53f4f46ca8339b898789684377357
-- replaces: 20261120140001_events_issue_claim.up.sql sha256:0e47e7dd3cf2806620d78c0ba1278aec7b25258cd16d814eead2314af7c55e1f
-- replaces: 20261120140001_events_issue_claim.up.sql sha256:66c33e8f1d15c6ab9198b804f3851e238870f84f5cdc1a361607887f175a3c2f
-- 20261120140001_events_issue_claim.up.sql: the index on events through which a read at a cut
-- finds the claim of each issue, built concurrently.
create index concurrently if not exists events_issue_claim
    on events (issue_key, seq desc) include (created_at)
    where type in ('issue.claimed', 'issue.released');
