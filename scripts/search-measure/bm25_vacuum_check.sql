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

CREATE TEMP TABLE bm25_partial_items (LIKE bm25_rewritten_items INCLUDING ALL EXCLUDING INDEXES);
INSERT INTO bm25_partial_items (kind, id, written_at, node_kind, node_id, text, search)
SELECT 'comment', i::text, now(), 'comment', i::text, body, to_tsvector('english', body)
FROM generate_series(1, 20000) AS seed(i)
CROSS JOIN LATERAL (SELECT CASE WHEN i % 10 = 0 THEN 'orrery tundra ' ELSE 'meadow marsh ' END ||
                          repeat('ballast ', i % 17 + 40)) AS t(body);

CREATE INDEX bm25_partial_comment ON bm25_partial_items USING bm25 (text)
    WITH (text_config = 'english') WHERE kind = 'comment';

-- The other 18,000 documents retain their original rows and index entries.
UPDATE bm25_partial_items AS item
SET text = updated.body, search = to_tsvector('english', updated.body)
FROM (
    SELECT id, CASE WHEN id::int <= 320 THEN 'orrery tundra ' || repeat('saffron ', id::int / 10)
                    ELSE 'fern meadow brook' END AS body
    FROM bm25_partial_items
    WHERE id::int % 10 = 0
) AS updated
WHERE item.id = updated.id;

CREATE TEMP TABLE bm25_readings (
    fixture text NOT NULL,
    phase text NOT NULL,
    documents bigint NOT NULL,
    ranked jsonb NOT NULL,
    PRIMARY KEY (fixture, phase)
);

-- Refuse to compare a sort over sequential scores instead of the BM25 index's own ranked scan.
CREATE FUNCTION pg_temp.record_bm25_reading(fixture text, phase text, items regclass, bm25_index name)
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
    INSERT INTO bm25_readings VALUES (fixture, phase, documents, ranked);
END
$$;

SET enable_seqscan = off;
SET enable_bitmapscan = off;
SET enable_sort = off;

SELECT pg_temp.record_bm25_reading('whole', 'after-update', 'bm25_rewritten_items', 'bm25_rewritten_comment');
VACUUM (ANALYZE) bm25_rewritten_items;
SELECT pg_temp.record_bm25_reading('whole', 'after-plain', 'bm25_rewritten_items', 'bm25_rewritten_comment');
VACUUM (FULL, ANALYZE) bm25_rewritten_items;
SELECT pg_temp.record_bm25_reading('whole', 'after-full', 'bm25_rewritten_items', 'bm25_rewritten_comment');

SELECT pg_temp.record_bm25_reading('partial', 'after-update', 'bm25_partial_items', 'bm25_partial_comment');
VACUUM (ANALYZE) bm25_partial_items;
SELECT pg_temp.record_bm25_reading('partial', 'after-plain', 'bm25_partial_items', 'bm25_partial_comment');
VACUUM (FULL, ANALYZE) bm25_partial_items;
SELECT pg_temp.record_bm25_reading('partial', 'after-full', 'bm25_partial_items', 'bm25_partial_comment');

CREATE TEMP TABLE bm25_fresh_items (LIKE bm25_rewritten_items);
INSERT INTO bm25_fresh_items SELECT * FROM bm25_rewritten_items;
CREATE INDEX bm25_fresh_comment ON bm25_fresh_items USING bm25 (text)
    WITH (text_config = 'english') WHERE kind = 'comment';
ANALYZE bm25_fresh_items;
SELECT pg_temp.record_bm25_reading('whole', 'fresh-index', 'bm25_fresh_items', 'bm25_fresh_comment');

CREATE TEMP TABLE bm25_fresh_partial_items (LIKE bm25_partial_items);
INSERT INTO bm25_fresh_partial_items SELECT * FROM bm25_partial_items;
CREATE INDEX bm25_fresh_partial_comment ON bm25_fresh_partial_items USING bm25 (text)
    WITH (text_config = 'english') WHERE kind = 'comment';
ANALYZE bm25_fresh_partial_items;
SELECT pg_temp.record_bm25_reading('partial', 'fresh-index', 'bm25_fresh_partial_items', 'bm25_fresh_partial_comment');

SELECT fixture, phase, documents, ranked AS top_ten_ids_and_scores
FROM bm25_readings
ORDER BY fixture, array_position(ARRAY['after-update', 'after-plain', 'after-full', 'fresh-index'], phase);
SELECT updated.fixture, updated.documents <> fresh.documents AS update_document_count_differed,
       updated.ranked <> fresh.ranked AS update_scores_or_order_differed,
       plain.documents = fresh.documents AND plain.ranked = fresh.ranked AS plain_vacuum_matches_fresh
FROM bm25_readings AS updated
JOIN bm25_readings AS plain ON plain.fixture = updated.fixture AND plain.phase = 'after-plain'
JOIN bm25_readings AS fresh ON fresh.fixture = updated.fixture AND fresh.phase = 'fresh-index'
WHERE updated.phase = 'after-update'
ORDER BY updated.fixture;

DO $$
DECLARE
    probe record;
    before bm25_readings%ROWTYPE;
    repaired bm25_readings%ROWTYPE;
    fresh bm25_readings%ROWTYPE;
BEGIN
    FOR probe IN
        SELECT * FROM (VALUES
            ('whole', 3000, (SELECT count(*) FROM bm25_fresh_items WHERE kind = 'comment')),
            ('partial', 20000, (SELECT count(*) FROM bm25_fresh_partial_items WHERE kind = 'comment'))
        ) AS cases(fixture, expected, row_count)
    LOOP
        SELECT * INTO STRICT before FROM bm25_readings WHERE fixture = probe.fixture AND phase = 'after-update';
        SELECT * INTO STRICT repaired FROM bm25_readings WHERE fixture = probe.fixture AND phase = 'after-full';
        SELECT * INTO STRICT fresh FROM bm25_readings WHERE fixture = probe.fixture AND phase = 'fresh-index';
        IF probe.row_count <> probe.expected OR fresh.documents <> probe.expected
           OR repaired.documents <> fresh.documents OR repaired.ranked <> fresh.ranked THEN
            RAISE EXCEPTION 'FAIL (%): full vacuum counts, scores, or order differ from the fresh index', probe.fixture;
        END IF;
        IF before.documents = fresh.documents AND before.ranked = fresh.ranked THEN
            RAISE EXCEPTION 'INCONCLUSIVE (%): the reading after UPDATE matched the fresh index', probe.fixture;
        END IF;
    END LOOP;
END
$$;
\echo PASS: serial full vacuum matches the fresh index after both the whole and partial rewrites; see plain_vacuum_matches_fresh for each case.
