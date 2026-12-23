-- 20261130120654_search_records.up.sql
-- replaces: 20261130120654_search_records.up.sql sha256:ce0b842c25950bbda79be338a76b6c167ba4d516e74de7b75970248e65ffec59
--
-- A record of each search runSearch handles, which search_records below lists, and of each hit a
-- person opens from a search in the command bar. A related-item check searches outside runSearch
-- and stores no record. The request log holds no query text (accesslog's package comment), so
-- these tables are where what a search asked, who asked it, which client sent it, why it fell
-- back to keywords and how long each step took are kept.
--
--   search_records
--                      one row per search runSearch handles: GET /api/v1/search, GET
--                      /api/v1/search/results and GET /api/v2/search-results, each its own
--                      source, and the answerer's searches for an answer run, source answerer.
--                      Written once, in one insert, by the search itself on the server's
--                      background work (api's storeSearchRecord): a route search's once its
--                      handler has written its answer, an answerer search's when runSearch
--                      returns. The ranked results are each result's kind and id, in rank order,
--                      in two parallel arrays, with no title, snippet or other text, so the worst
--                      row stays under 9,000 bytes. Read by GET /api/v1/search-records, and by
--                      the opened-hit route's check of a hit's rank; the maintenance sweep
--                      deletes a row 90 days after its searched_at.
--
--   search_opened_hits
--                      one row per hit a person opened from a search's answer in the command bar,
--                      at its 1-based rank in the record's results plus the answer's offset,
--                      written by POST /api/v1/search-records/{id}/opened-hits and read with its
--                      search by GET /api/v1/search-records. Nothing deletes a row but its
--                      search's delete (on delete cascade).
--
-- The tables are new: the release before this one neither reads nor writes them, so it serves
-- beside this one while the release rolls. Its searches store no record, and its answers carry no
-- search_id, so the command bar reports no hit opened from one of them.
-- replaces: 20261130120654_search_records.up.sql sha256:e1eab9db9d80811cae3d7bb424768fd5e822c2a27be5c866e87a910aeef6899f
-- replaces: 20261130120654_search_records.up.sql sha256:66a1990cb58fce845a619a0c627a00d0a791027960f778c22e0692c05afdb4dd
--
-- The way back is an image rollback alone. By hand, with no process of this release serving, the
-- block below also takes the schema back: it loses every search's record and every opened hit,
-- and its last statement makes this release apply this migration again at its next boot with
-- DISPATCH_MIGRATE_STEP off, or its next `envoy-dispatch migrate` with it on.
--
-- drop table search_opened_hits;
-- drop table search_records;
-- delete from schema_migrations where version = 20261130120654;
--
-- `search_records_searched_at` on `(searched_at, id)` serves the read route's pages and the sweep's
-- oldest-first delete. The read route reads each search's opened hits through
-- `search_opened_hits_search`.
create table search_records (
    -- Made at the search's entry, before it runs, and answered as the answer's search_id.
    id uuid primary key,
    searched_at timestamptz not null,
    source text not null check (source in ('/api/v1/search', '/api/v1/search/results', '/api/v2/search-results', 'answerer')),
    -- The caller as the request's access-log line names it, the id and the client (the request's
    -- User-Agent; for an answerer search, the asking request's) cut to 256 bytes as the line cuts
    -- them, each run of bytes that are not UTF-8, and each U+0000, replaced by U+FFFD first, since
    -- this column cannot store them.
    caller_kind text not null,
    caller_id text not null,
    client text not null,
    -- The first 1,000 UTF-16 units of the words (contracts.SearchQueryMax), and words_cut says
    -- where the search's words were longer, as an answerer search's can be (api's
    -- searchRecordWords).
    words text not null,
    words_cut boolean not null,
    -- The project, or the first 10 projects of a search naming several and the number it names,
    -- the number_project, status, author, window, kinds and the cut of a search at a past time,
    -- each left out where the search named none.
    filters jsonb not null,
    keywords_only boolean not null,
    page_limit integer not null,
    -- A route takes any offset a 64-bit integer holds, so the column is bigint.
    page_offset bigint not null,
    -- Null where the search failed.
    total integer,
    broadened boolean not null,
    -- The statement's shape as the request line names it (api's noteShape); empty for a search
    -- that failed before it chose one.
    shape text not null,
    result_kinds text[] not null,
    result_ids text[] not null,
    check (cardinality(result_kinds) = cardinality(result_ids)),
    -- Why the meaning half fell back to keywords, null where it did not: one of the four reasons
    -- a full search had no query embedding, or meaning_timeout, the meaning statement ended by its
    -- bound and the one keyword read after it ran (api's runMeaningSearchWithFallback).
    fallback_reason text check (fallback_reason in ('no_embedder', 'embed_timeout', 'embed_cancelled', 'embed_failed', 'meaning_timeout')),
    -- The vector set the meaning statement read: null for a keyword-only search, one that fell
    -- back, and one that ran no statement.
    embedder text,
    text_version integer,
    check ((embedder is null) = (text_version is null)),
    -- Each step that ran, in order, each {name, us, outcome}.
    steps jsonb not null,
    total_us bigint not null,
    embed_us bigint,
    status text not null check (status in ('ok', 'failed', 'timed_out', 'canceled')),
    -- The status the route's handler wrote, 499 where the request's access-log line names 499
    -- (its client's own close); null for an answerer search.
    http_status integer,
    pipeline_version text not null
);

-- The read route pages a window of searched_at by position, and the sweep deletes the oldest
-- first.
create index search_records_searched_at on search_records (searched_at, id);

create table search_opened_hits (
    id uuid primary key default gen_random_uuid(),
    search_id uuid not null references search_records(id) on delete cascade,
    -- The record's page_offset plus the hit's place, so bigint as page_offset is.
    rank bigint not null check (rank > 0),
    kind text not null,
    item_id text not null,
    opened_at timestamptz not null default now()
);

-- A search's opened hits are read, and deleted with it, by its id.
create index search_opened_hits_search on search_opened_hits (search_id);
