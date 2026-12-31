CREATE TABLE events.github_use_compaction_parts
(
    stage String,
    table_name String,
    parts UInt64,
    rows UInt64
)
ENGINE = MergeTree ORDER BY (stage, table_name);

INSERT INTO events.github_use_compaction_parts
SELECT 'before', table, count(), sum(rows) FROM system.parts
WHERE database = 'events' AND active AND table != 'github_use_compaction_parts'
GROUP BY table;

-- Compact only the unique initial history so replayed copies still reach the materialized views.
SYSTEM START MERGES events.github_rate;
OPTIMIZE TABLE events.github_rate FINAL;
SYSTEM STOP MERGES events.github_rate;

INSERT INTO events.github_use_compaction_parts
SELECT 'after', table, count(), sum(rows) FROM system.parts
WHERE database = 'events' AND active AND table != 'github_use_compaction_parts'
GROUP BY table;
