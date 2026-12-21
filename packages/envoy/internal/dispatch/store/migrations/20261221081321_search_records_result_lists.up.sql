-- 20261221081321_search_records_result_lists.up.sql
--
-- Where each result of a search stood in each list its search of the present fused
-- (displaymodel.SearchLists): its place in the body, the title and the meaning list, and each
-- list's own score of it, the BM25 score in the body and the title list and its best window's
-- cosine similarity with the query in the meaning list. Each is an array in rank order beside
-- result_kinds, an element null where its list does not hold the result or holds it with no score,
-- so the meaning list's recall can be read from the records (GET /api/v1/search-records). A place is
-- an integer and a score a real, of seven significant digits, which keeps the worst row under 9,000
-- bytes (TestTheWorstSearchRecordRowFitsNineThousandBytes): a bigint place would take twice the
-- bytes for a number that never passes the hits a list holds, at most contracts.SearchKindDepth
-- (100) for each of the five kinds a search ranks.
--
-- Each column is nullable with no default, a catalog change that rewrites no row and scans none,
-- and null on every record stored before this release. The alter holds search_records' ACCESS
-- EXCLUSIVE lock for that catalog change alone, which an insert of a search's record waits behind
-- for at most the runner's lock timeout of each attempt (pgmigrate.LockTimeout, 5 s). The release
-- before this one neither reads nor writes the columns, and its inserts name none of them, so its
-- records keep all six null while the release rolls; this release writes all six on every record,
-- as long as result_kinds, and its read takes an element past an array's end, or of a null array,
-- as null (api's listAt), so no check holds their lengths: a hand repair that sets result_kinds
-- alone, as a test of a record's offset does, leaves a record the read still answers.
--
-- An image rollback leaves these additive columns in place, and the release before reads none of
-- them; no down migration is needed.
alter table search_records
    -- squawk-ignore prefer-bigint-over-int
    add column result_body_places integer[],
    -- squawk-ignore prefer-bigint-over-int
    add column result_title_places integer[],
    -- squawk-ignore prefer-bigint-over-int
    add column result_meaning_places integer[],
    add column result_body_scores real[],
    add column result_title_scores real[],
    add column result_meaning_scores real[];
