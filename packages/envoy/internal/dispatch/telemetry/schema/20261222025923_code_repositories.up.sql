CREATE TABLE IF NOT EXISTS events.code_repositories (
    version UInt32,
    project LowCardinality(String),
    repository String,
    former_names Array(String),
    start_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (version, project, repository)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

GRANT ON CLUSTER events SELECT ON events.code_repositories TO legion_dispatch_reader;

INSERT INTO events.code_repositories (version, project, repository, former_names, start_at) VALUES (1, 'plant', 'plant/repo', [], now64(3));
