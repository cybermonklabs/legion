create table delivery_pull_dequeue_reads (
  delivery_id text primary key,
  attempts smallint not null,
  next_read_at timestamptz not null,
  decision text,
  pull jsonb
);
