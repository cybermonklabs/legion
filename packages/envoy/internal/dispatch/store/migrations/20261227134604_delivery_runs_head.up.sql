-- pgmigrate:non-transactional
-- A changed pull request must find its rows of delivery_runs without reading the rest.
create index concurrently if not exists delivery_runs_head
    on public.delivery_runs (head_sha);
