-- pgmigrate:non-transactional
-- Serves asof.ApprovalAsksNamingDocuments: find matching requests before the asks
-- shadow reconstructs their state. Current approval membership cannot provide
-- these candidates: an older writer can remove a secondary document. Both the
-- historical documents array and the legacy first-document field are indexed.
-- The caller deduplicates ask IDs and keeps the shadow's state and membership
-- filters, so an older matching event never decides the answer by itself.
--
-- The type list is exactly asof.AskStateTypes, in its order. Missing approvals
-- yield an empty array and match no document. No extra payload predicate is
-- repeated in a bitmap heap recheck, which could detoast the payload again.
-- GIN finds matches at any time; the events shadow rejects those after the cut.
--
-- created_at is not null keeps this historical index out of present ask reads,
-- as for events_ask_state. The events shadow's comparison with the cut proves
-- it, but a present lookup by issue or ask ID does not. With the type list alone,
-- an ask-turn read implies this predicate and can AND a whole GIN scan into its
-- keyed read. The guard adds no payload read to a bitmap heap recheck.
--
-- fastupdate is off, as for events_issue_blocked_by: every read would otherwise
-- scan the pending list, including unrelated events not yet merged into the
-- index. Inserts write their keys directly so unrelated histories do not add
-- that read cost. Each matching state event indexes its named documents.
--
-- Built concurrently outside the runner's transaction: SHARE UPDATE EXCLUSIVE
-- holds off no ordinary event read or write. The build scans events twice and
-- waits for older snapshots. It refuses and rewrites no row. The existing runner
-- drops an INVALID same-name index on this table with DROP INDEX CONCURRENTLY
-- before retrying an interrupted build. A valid existing index is kept.
-- The prior release remains compatible, and an image rollback can leave this
-- additive performance index in place. No later migration depends on it.
create index concurrently if not exists events_approval_documents
    on events using gin ((jsonb_path_query_array(payload, '$.approval.documents[*].artifact_id') ||
                          jsonb_path_query_array(payload, '$.approval.artifact_id')) jsonb_ops)
    with (fastupdate = off)
    where type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and created_at is not null;
