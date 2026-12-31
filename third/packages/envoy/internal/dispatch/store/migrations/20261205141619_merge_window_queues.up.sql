-- replaces: 20261205141619_merge_window_queues.up.sql sha256:4a767872ffa3de1cbec733bd16479eda4342e46bd2a332acbe6ebf76d9c58209
-- replaces: 20261205141619_merge_window_queues.up.sql sha256:9228adefcbc8e72273e96b0231541d820669fd967dff8424a588568ca4f1c725
-- replaces: 20261205141619_merge_window_queues.up.sql sha256:6fc6d49833cf48c5f793166540e73a5a1993a8ccfea7a871499a84e5a004736e
create table merge_window_queues (
    repo text primary key,
    read_at timestamptz not null,
    entries jsonb not null
);
