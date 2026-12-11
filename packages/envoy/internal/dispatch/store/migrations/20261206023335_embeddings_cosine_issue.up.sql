-- pgmigrate:non-transactional
-- 20261206023335_embeddings_cosine_issue.up.sql — the HNSW index of the issues' vectors alone,
-- which search's issue arm (meaning_issue_candidates) orders by, built concurrently.
--
-- Why it exists is 20261206023337_embeddings_cosine_message_block's reason, for the issue arm.
-- On production on 2026-12-06 embeddings_cosine held 3,471,625 vectors, 21,947 of them issues
-- (0.6%), and the plan of search's statement of every project read every issue, read each one's
-- vector out of TOAST by embeddings_pkey and sorted them all by distance to keep 100
-- (dispatch://INFRA-6601/artifact/infra6601-meaning-plans-out-txt): 254,653 shared buffers of the
-- statement's 1,245,451 in production's split of 2026-11-26
-- (dispatch://INFRA-4864/artifact/production-split-report-txt), the same for each word it measured. With this
-- index the arm's walk reads issues alone and stops at its limit; the arm of the statements an
-- unfiltered search runs takes its issues from the walk before it joins issues, since the planner
-- misprices that join inside the limit and sorts the issues even with this index present
-- (api/search.go, searchMeaningIssueArm). Its predicate is the arm's own conditions,
-- `kind = 'issue' and embedding is not null`, written as literals, so the planner proves it under
-- the generic plan too; its operator class and build parameters are embeddings_cosine's. The walk
-- is approximate where the sort was exact, as the document and comment arms already are. An
-- issue's vector goes into this index beside embeddings_cosine.
--
-- Boot cost and failed-build recovery are 20261206023337's:
-- two passes over the table's heap under SHARE UPDATE EXCLUSIVE, the
-- graph of the kind's vectors built in pgmigrate.IndexBuildMaintenanceWorkMem, and an INVALID
-- index that the next boot drops and builds again. While it is invalid the arm plans as it did
-- before this index.
-- replaces: 20261206023335_embeddings_cosine_issue.up.sql sha256:58878d2ccf940879a40c6bcd62baf266d2f860d4833f4b37bf5bb9056f736351
create index concurrently if not exists embeddings_cosine_issue
    on embeddings using hnsw (embedding vector_cosine_ops)
    where kind = 'issue' and embedding is not null;
