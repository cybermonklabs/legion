-- replaces: 20261207200433_merge_bot_queue_reads.up.sql sha256:d79619a44fbbf8865397f6ff2be2504e76cc1036ca8342411dbbc6b50936084e
-- replaces: 20261207200433_merge_bot_queue_reads.up.sql sha256:b6c4bf0e27255a24f592ca251835aa66b1b8222db38ce1e2862f35211b6927fa
create table merge_bot_queue_reads (
    repo text not null,
    read_at timestamptz not null,
    groups jsonb not null,
    primary key (repo, read_at)
);
create index merge_bot_queue_reads_groups on merge_bot_queue_reads using gin (groups jsonb_path_ops);
-- Only rare incomplete reads belong here; entry-ambiguity lookups do not scan complete history.
create index merge_bot_queue_reads_unnamed on merge_bot_queue_reads (repo, read_at)
    where jsonb_path_exists(groups, '$[*].entries[*] ? (!exists(@.number) || @.number == null || @.number == 0 || !exists(@.head) || @.head == null || @.head == "")');
