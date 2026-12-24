\set ON_ERROR_STOP on

CREATE EXTENSION IF NOT EXISTS pg_textsearch;
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_extension WHERE extname = 'pg_textsearch' AND extversion = '1.5.1') THEN
        RAISE EXCEPTION 'This control requires pg_textsearch 1.5.1';
    END IF;
END
$$;

SET search_path = pg_temp, public;
SET pg_textsearch.compress_segments = off;
SET max_parallel_maintenance_workers = 0;
SET statement_timeout = '2min';

CREATE TEMP TABLE bm25_rewritten_items (
    kind text NOT NULL CHECK (kind IN ('issue', 'document', 'comment', 'ask', 'message')),
    id text NOT NULL,
    project_key text,
    issue_key text,
    author jsonb,
    written_at timestamptz NOT NULL,
    node_kind text NOT NULL,
    node_id text NOT NULL,
    name text NOT NULL DEFAULT '',
    text text NOT NULL,
    search tsvector NOT NULL,
    PRIMARY KEY (kind, id)
);

INSERT INTO bm25_rewritten_items (kind, id, written_at, node_kind, node_id, text, search)
SELECT kind, i::text, now(), kind, i::text, body, to_tsvector('english', body)
FROM generate_series(1, 3300) AS seed(i)
CROSS JOIN LATERAL (SELECT CASE WHEN i <= 3000 THEN 'comment' ELSE 'issue' END) AS k(kind)
CROSS JOIN LATERAL (SELECT CASE WHEN i % 3 = 0 THEN 'orrery tundra ' ELSE 'meadow ' END ||
                          repeat('ballast ', i % 17 + 1)) AS t(body);

-- The comment body index uses the same column, text configuration and predicate as Dispatch.
CREATE INDEX bm25_rewritten_comment ON bm25_rewritten_items USING bm25 (text)
    WITH (text_config = 'english') WHERE kind = 'comment';

UPDATE bm25_rewritten_items AS item
SET text = updated.body, search = to_tsvector('english', updated.body)
FROM (
    SELECT kind, id, CASE WHEN id::int <= 32 THEN 'orrery tundra ' || repeat('saffron ', id::int)
                         WHEN id::int % 11 = 0 THEN 'orrery marsh'
                         WHEN id::int % 17 = 0 THEN 'tundra basin'
                         ELSE 'fern meadow brook' END AS body
    FROM bm25_rewritten_items
) AS updated
WHERE (item.kind, item.id) = (updated.kind, updated.id);

CREATE TEMP TABLE bm25_readings (phase text PRIMARY KEY, documents bigint NOT NULL, ranked jsonb NOT NULL);

-- Refuse to compare a sort over sequential scores instead of the BM25 index's own ranked scan.
CREATE FUNCTION pg_temp.record_bm25_reading(phase text, items regclass, bm25_index name)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    ranked_sql text := format($query$
        SELECT id, bm25_get_current_score() AS score
        FROM %s
        WHERE kind = 'comment' AND to_tsvector('english', text) @@ plainto_tsquery('english', 'orrery tundra')
        ORDER BY text <@> to_bm25query('orrery tundra', %L)
        LIMIT 10
    $query$, items, bm25_index);
    plan jsonb;
    documents bigint;
    ranked jsonb := '[]';
    hit record;
BEGIN
    SELECT substring(bm25_summarize_index(bm25_index::text) FROM '(?n)^  total_docs: ([0-9]+)$')::bigint
    INTO documents;
    EXECUTE 'EXPLAIN (FORMAT JSON, COSTS OFF) ' || ranked_sql INTO plan;
    IF NOT jsonb_path_exists(plan, '$.**."Index Name" ? (@ == $index)', jsonb_build_object('index', bm25_index::text)) THEN
        RAISE EXCEPTION '% did not use its BM25 index: %', phase, plan;
    END IF;
    FOR hit IN EXECUTE ranked_sql LOOP
        IF hit.score IS NULL OR NOT (hit.score < 0 AND hit.score > '-Infinity'::float8) THEN
            RAISE EXCEPTION '% returned an invalid BM25 score', phase;
        END IF;
        ranked := ranked || jsonb_build_array(jsonb_build_array(hit.id, hit.score));
    END LOOP;
    IF documents IS NULL OR documents <= 0 OR jsonb_array_length(ranked) <> 10 THEN
        RAISE EXCEPTION '% did not produce index statistics and ten ranked hits', phase;
    END IF;
    INSERT INTO bm25_readings VALUES (phase, documents, ranked);
END
$$;

SET enable_seqscan = off;
SET enable_bitmapscan = off;
SET enable_sort = off;

SELECT pg_temp.record_bm25_reading('after-update', 'bm25_rewritten_items', 'bm25_rewritten_comment');
VACUUM (ANALYZE) bm25_rewritten_items;
SELECT pg_temp.record_bm25_reading('after-plain', 'bm25_rewritten_items', 'bm25_rewritten_comment');
VACUUM (FULL, ANALYZE) bm25_rewritten_items;
SELECT pg_temp.record_bm25_reading('after-full', 'bm25_rewritten_items', 'bm25_rewritten_comment');

CREATE TEMP TABLE bm25_fresh_items (LIKE bm25_rewritten_items);
INSERT INTO bm25_fresh_items SELECT * FROM bm25_rewritten_items;
CREATE INDEX bm25_fresh_comment ON bm25_fresh_items USING bm25 (text)
    WITH (text_config = 'english') WHERE kind = 'comment';
ANALYZE bm25_fresh_items;
SELECT pg_temp.record_bm25_reading('fresh-index', 'bm25_fresh_items', 'bm25_fresh_comment');

SELECT phase, documents, ranked AS top_ten_ids_and_scores
FROM bm25_readings
ORDER BY array_position(ARRAY['after-update', 'after-plain', 'after-full', 'fresh-index'], phase);
SELECT updated.documents <> fresh.documents AS update_document_count_differed,
       updated.ranked <> fresh.ranked AS update_scores_or_order_differed,
       plain.documents = fresh.documents AND plain.ranked = fresh.ranked AS plain_vacuum_matches_fresh
FROM bm25_readings AS updated, bm25_readings AS plain, bm25_readings AS fresh
WHERE updated.phase = 'after-update' AND plain.phase = 'after-plain' AND fresh.phase = 'fresh-index';

DO $$
DECLARE
    expected bigint := (SELECT count(*) FROM bm25_fresh_items WHERE kind = 'comment');
    before bm25_readings%ROWTYPE;
    plain bm25_readings%ROWTYPE;
    repaired bm25_readings%ROWTYPE;
    fresh bm25_readings%ROWTYPE;
BEGIN
    SELECT * INTO STRICT before FROM bm25_readings WHERE phase = 'after-update';
    SELECT * INTO STRICT plain FROM bm25_readings WHERE phase = 'after-plain';
    SELECT * INTO STRICT repaired FROM bm25_readings WHERE phase = 'after-full';
    SELECT * INTO STRICT fresh FROM bm25_readings WHERE phase = 'fresh-index';
    IF expected <> 3000 OR fresh.documents <> expected OR repaired.documents <> fresh.documents
       OR repaired.ranked <> fresh.ranked THEN
        RAISE EXCEPTION 'FAIL: rebuilt counts, scores, or order differ from the fresh index';
    END IF;
    IF plain.documents <> fresh.documents OR plain.ranked <> fresh.ranked THEN
        RAISE EXCEPTION 'FAIL: the runner''s plain vacuum did not match the fresh index';
    END IF;
    IF before.documents = fresh.documents AND before.ranked = fresh.ranked THEN
        RAISE EXCEPTION 'INCONCLUSIVE: the reading immediately after UPDATE did not differ from the fresh index';
    END IF;
END
$$;
\echo PASS: plain vacuum (the runner step) and full vacuum both match the fresh index; the post-update reading differs.
