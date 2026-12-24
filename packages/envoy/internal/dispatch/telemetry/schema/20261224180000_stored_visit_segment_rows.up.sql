-- Each stage visit's segments are stored, cut, one row per issue, so events.stage_visit_segments and
-- events.stage_visit_segments_public read them by key (INFRA-979, the speed bar: one issue in under
-- 100 ms as legion_reader reads it). events.stored_visit_segments cut each visit at every read, from
-- the issue's two stored rows, through six levels of array sweeps under a join of the CI rows: on
-- production, as a legion_reader login, one issue's public read took 109 to 361 ms, and 116 to
-- 144 ms for an issue with no row, so most of it was ClickHouse's analysis and planning of the cut.
-- On a local 26.8 store of 6,000 issues, the public read of one issue took 97 to 274 ms over three
-- runs, about 33 to 58 ms of it analysis and 47 to 74 ms planning, whether or not the issue had a row.
--
-- events.visit_segment_rows holds each issue's cut: for each visit with a start and each segment,
-- the visit's columns and the segment's spans, as the cut of 20261223060000_stored_ci_segments
-- gives them; the repositories of the two stored rows (the timeline row's pull requests and the CI
-- row's); and the computed_at of each of the two rows it was cut from. Its refresh cuts again, every
-- 10 seconds, the issues whose timeline row or CI row is newer than the rows their stored cut was
-- made from, or that have no stored cut, at most 1,000 a refresh, oldest first. It reads the two
-- tables' keys and computed_at alone to find them, and each stale issue's two rows by key. So a cut
-- is as far behind the issue's newest change as the later of its two rows, and up to 10 seconds and
-- a refresh more. On the local store, on 2 threads, a refresh of 1,000 issues took 0.26 to 0.53 s
-- and 32 to 88 MiB, one that found none 63 to 164 ms (84 to 109 ms of CPU, most of it analysis) and
-- 4 to 5 MiB, and one of all 6,000 issues 2.1 s and 208 MiB.
--
-- An open visit is cut to its cut_end, 1 ms past the latest of its start and of each start and end of
-- the claims it holds, so its last span ends there and every claim has ended before it. The
-- read cuts the spans at now and runs the span that ends at cut_end to now, so its segments run to now
-- at the read, as before, for any now: the claims that start after now and the ends after now change
-- no piece before now, and after cut_end no claim is open. Its visit_seconds runs to now as before.
-- private_repo_count is read at the read, as before: the private repositories now among the stored
-- repositories, and those of the issue's credited pull requests now (events.pull_request_credits),
-- so no ordering of the three refreshes shows a private repository's CI or queue time.
--
-- events.stored_visit_segments keeps its name, columns, types and order, so events.stage_visit_segments
-- and events.stage_visit_segments_public, which read it, keep their text and grants. Until the
-- refresh has cut an issue, the views give nothing of it: the first refreshes after this migration
-- cut every stored issue, 1,000 a refresh.
--
-- Every statement can run again over what it made: CREATE ... IF NOT EXISTS, CREATE OR REPLACE VIEW
-- and a GRANT.

CREATE TABLE IF NOT EXISTS events.visit_segment_rows (
    project LowCardinality(String),
    issue_key String,
    segments Array(Tuple(stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, 'UTC')),
        ended_at Nullable(DateTime64(3, 'UTC')), open UInt8, sessions Array(String), segment String,
        spans Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC'))), cut_end DateTime64(3, 'UTC'))),
    repos Array(String),
    computed_at DateTime64(3, 'UTC'),
    ci_computed_at DateTime64(3, 'UTC'),
    stored_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(stored_at)
ORDER BY (project, issue_key)
SETTINGS index_granularity = 256, fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

-- An issue is stale when the newest computed_at of its timeline row, or of its CI row (the epoch
-- where it has none), is not the one its newest stored cut was made from, or it has no stored cut.
-- Each stale issue gets a row, with no segment where its timeline row holds no visit with a start,
-- so no issue stays stale for ever. A visit's pieces, runs and spans are the cut of
-- 20261223060000_stored_ci_segments, to the visit's end, or an open visit's cut_end.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.visit_segment_rows_refresh
REFRESH EVERY 10 SECOND APPEND TO events.visit_segment_rows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH ['ci', 'merge_queue', 'spec_lock', 'other'] AS kinds,
    (SELECT groupArray((p, k)) FROM (
        SELECT t.project AS p, t.issue_key AS k
        FROM (SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_timeline_rows GROUP BY project, issue_key) AS t
        LEFT JOIN (SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_ci_rows GROUP BY project, issue_key) AS c
            ON c.project = t.project AND c.issue_key = t.issue_key
        LEFT JOIN (
            SELECT project, issue_key, argMax((computed_at, ci_computed_at), stored_at) AS stamps
            FROM events.visit_segment_rows
            GROUP BY project, issue_key
        ) AS s ON s.project = t.project AND s.issue_key = t.issue_key
        WHERE s.stamps != (t.computed_at, c.computed_at)
        ORDER BY greatest(t.computed_at, c.computed_at), p, k
        LIMIT 1000)
    ) AS batch
SELECT project, issue_key,
    groupArrayIf((stage, visit, vid, started_at, ended_at, open, sessions, kinds[k],
        arrayMap(r -> (r.1, r.2), arrayFilter(r -> r.3 = k, runs)), t1), started_at IS NOT NULL) AS segments,
    any(repos) AS repos, any(computed_at) AS computed_at, any(ci_computed_at) AS ci_computed_at, now64(3, 'UTC') AS stored_at
FROM (
    -- Neighbouring pieces of one rank are one run: (from, to, rank). The pieces are contiguous, so a
    -- run ends where the next run's first piece starts.
    SELECT * EXCEPT (pieces, firsts),
        arrayMap(n -> (pieces[firsts[n]].1, if(n = length(firsts), pieces[length(pieces)].2, pieces[firsts[n + 1]].1), pieces[firsts[n]].3),
            arrayEnumerate(firsts)) AS runs
    FROM (
        SELECT *, arrayFilter(j -> j = 1 OR pieces[j].3 != pieces[j - 1].3, arrayEnumerate(pieces)) AS firsts
        FROM (
            -- The pieces between neighbouring ends, each of the first rank open after its start (4,
            -- other, where none is); a piece between two ends at one instant has no length and goes.
            SELECT * EXCEPT (ends, open_ci, open_queue, open_lock),
                arrayFilter(p -> p.2 > p.1, arrayMap(i -> (ends[i].1, ends[i + 1].1,
                        toUInt8(multiIf(open_ci[i] > 0, 1, open_queue[i] > 0, 2, open_lock[i] > 0, 3, 4))),
                    range(1, length(ends)))) AS pieces
            FROM (
                SELECT *, arrayCumSum(arrayMap(b -> b.2, ends)) AS open_ci, arrayCumSum(arrayMap(b -> b.3, ends)) AS open_queue,
                    arrayCumSum(arrayMap(b -> b.4, ends)) AS open_lock
                FROM (
                    -- Each end of a claim inside the visit, with what it adds to the open claims of
                    -- ranks 1, 2 and 3, and the visit's own ends, sorted by time.
                    SELECT * EXCEPT (inside),
                        arraySort(b -> b.1, arrayConcat([(t0, toInt64(0), toInt64(0), toInt64(0)), (t1, toInt64(0), toInt64(0), toInt64(0))],
                            arrayMap(x -> (greatest(x.1, t0), toInt64(x.3 = 1), toInt64(x.3 = 2), toInt64(x.3 = 3)), inside),
                            arrayMap(x -> (least(x.2, t1), -toInt64(x.3 = 1), -toInt64(x.3 = 2), -toInt64(x.3 = 3)), inside))) AS ends
                    FROM (
                        -- Each claim inside the visit, (from, to, rank): the CI row's intervals, rank
                        -- 1, and the timeline row's claims.
                        SELECT * EXCEPT (claims), arrayFilter(x -> x.1 < t1 AND x.2 > t0, claims) AS inside
                        FROM (
                            SELECT project, issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at,
                                v.ended_at AS ended_at, v.open AS open, v.sessions AS sessions, computed_at, ci_computed_at, repos,
                                assumeNotNull(v.started_at) AS t0,
                                if(v.ended_at IS NULL,
                                    greatest(t0, arrayMax(arrayMap(x -> greatest(x.1, x.2), arrayFilter(x -> x.2 > t0, claims)))) + INTERVAL 1 MILLISECOND,
                                    greatest(t0, assumeNotNull(v.ended_at))) AS t1,
                                arrayConcat(arrayMap(c -> (c.from_at, c.to_at, toUInt8(1)), ci_claims), segment_claims) AS claims
                            FROM (
                                SELECT t.project AS project, t.issue_key AS issue_key,
                                    arrayFilter(v -> v.started_at IS NOT NULL, t.visits) AS visits, t.segment_claims AS segment_claims,
                                    t.computed_at AS computed_at, c.ci_claims AS ci_claims, c.computed_at AS ci_computed_at,
                                    arrayDistinct(arrayConcat(arrayMap(p -> p.repo, t.pull_requests), arrayMap(w -> w.repo, c.ci_waits))) AS repos
                                FROM events.issue_timeline_rows AS t FINAL
                                LEFT JOIN (
                                    SELECT project, issue_key, ci_claims, ci_waits, computed_at FROM events.issue_ci_rows FINAL
                                    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
                                ) AS c ON c.project = t.project AND c.issue_key = t.issue_key
                                WHERE (t.project, t.issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
                            )
                            -- An issue with no visit with a start keeps one row, of no visit, so it
                            -- gets its row of no segment.
                            LEFT ARRAY JOIN visits AS v
                        )
                    )
                )
            )
        )
    )
)
ARRAY JOIN arrayEnumerate(kinds) AS k
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0, max_memory_usage = 1000000000;

-- Each stage visit's segments from the issue's stored cut, read by key: an open visit's spans cut at
-- now and the one that ends at its cut_end run to now, its seconds and visit_seconds with them, and
-- private_repo_count read at the read. computed_at is the timeline row's the cut was made from.
CREATE OR REPLACE VIEW events.stored_visit_segments
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of,
    (SELECT groupArray(repository) FROM events.private_repositories) AS private_repos,
    (SELECT groupArray((toString(project), issue_key, toString(repo))) FROM events.pull_request_credits
        WHERE has(private_repos, repo)) AS private_credits
SELECT project, issue_key, s.stage AS stage, s.visit AS visit, s.vid AS vid, s.started_at AS started_at, s.ended_at AS ended_at,
    s.open AS open, s.sessions AS sessions, computed_at, s.segment AS segment,
    arraySum(arrayMap(r -> dateDiff('millisecond', r.1, r.2), spans)) / 1000 AS seconds,
    dateDiff('millisecond', assumeNotNull(s.started_at), greatest(assumeNotNull(s.started_at), ifNull(s.ended_at, as_of))) / 1000 AS visit_seconds,
    CAST(if(s.ended_at IS NULL, arrayFilter(r -> r.2 > r.1, arrayMap(r -> (r.1, if(r.2 >= s.cut_end, as_of, least(r.2, as_of))), s.spans)), s.spans),
        'Array(Tuple(DateTime64(3, \'UTC\'), DateTime64(3, \'UTC\')))') AS spans,
    toUInt64(length(arrayDistinct(arrayConcat(
        arrayMap(x -> x.3, arrayFilter(x -> x.1 = project AND x.2 = issue_key, private_credits)),
        arrayFilter(r -> has(private_repos, r), repos))))) AS private_repo_count
FROM events.visit_segment_rows FINAL
ARRAY JOIN segments AS s;

-- legion_dispatch_reader reads the stored cut, as it reads events.issue_timeline_rows and
-- events.issue_ci_rows; legion_reader does not.
GRANT ON CLUSTER events SELECT ON events.visit_segment_rows TO legion_dispatch_reader;
