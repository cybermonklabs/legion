CREATE OR REPLACE VIEW events.repository_ci_wait_part_ranks
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, row_number() OVER (PARTITION BY kind ORDER BY mean_minutes DESC, part, path, job, step) AS rank,
    part, path, job, step, mean_minutes, heads, heads_with_part, inconsistent_parts
FROM (
    SELECT p.1 AS repository, kind, p.3 AS part, p.4 AS path, p.5 AS job, p.6 AS step,
        sum(p.7) / 60 / any(top_heads) AS mean_minutes, any(top_heads) AS heads, uniqExact(p.2) AS heads_with_part,
        countIf(p.8 = 1) AS inconsistent_parts
    FROM (
        SELECT kind, arraySort(groupArrayIf(assumeNotNull(wait_seconds), part_index = 1)) AS waits,
            waits[toUInt64(ceil(0.9 * length(waits)))] AS p90, arrayCount(x -> x >= p90, waits) AS top_heads,
            groupArray((repository, head_sha, part, path, job, step, seconds, inconsistent, wait_seconds)) AS rows
        FROM events.repository_ci_wait_parts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
            required = {required:Array(String)})
        GROUP BY kind
    )
    ARRAY JOIN rows AS p
    WHERE p.9 >= p90
    GROUP BY repository, kind, part, path, job, step
);
