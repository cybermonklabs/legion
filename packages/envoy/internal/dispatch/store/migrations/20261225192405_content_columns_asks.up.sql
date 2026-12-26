-- Nullable protection columns on asks preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."asks" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "reader_person" text, add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text, add column if not exists "copied_reader_people" text[];
alter table public.asks add column previous_project_key text;
alter table public.asks add column previous_parties text[];
