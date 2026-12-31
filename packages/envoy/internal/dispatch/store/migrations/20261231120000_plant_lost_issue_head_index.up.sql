-- Planted fault for PR #18658 (not for merge): the index that mergebotstore.IssueRevisions reads
-- an issue's open heads by, issue_key, is lost.
drop index pull_request_heads_issue_head;
