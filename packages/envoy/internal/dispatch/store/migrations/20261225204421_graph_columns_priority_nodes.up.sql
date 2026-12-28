-- Nullable graph protection columns on priority_nodes precede every dependent stamper.
set local lock_timeout = '3s';
alter table "public"."priority_nodes" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
