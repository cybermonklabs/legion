-- A row of document_blocks or document_block_texts from before the key columns has no keys until the key fill reaches it,
-- and zz_row_security_stamp_unfilled stamps such a row at each update. One write changes many rows of these tables: an
-- edit moves every block behind its place, while it holds the lock of its issue. It would run a stamp for each of them.
--
-- Until the fill of the table begins, an update leaves such a row to it. zz_row_security_stamp still stamps a row whose
-- document or version changes. Once the fill has begun, each update stamps the row, because it can bring the row to a page
-- that the fill has passed.
set local lock_timeout = '500ms';
lock table "public"."document_block_texts",
  "public"."document_blocks"
  in share row exclusive mode nowait;
create or replace function public.row_security_left_to_fill() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform pg_current_xact_id();
  perform set_config('dispatch.left_to_fill_' || tg_table_name,
    (not exists (select from public.key_fills fill where fill.table_name = tg_table_name and fill.started_at is not null))::text, true);
  return null;
end
$$;
revoke all on function public.row_security_left_to_fill() from public;
create or replace trigger zz_row_security_left_to_fill before update on public.document_block_texts for each statement execute function public.row_security_left_to_fill();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_block_texts for each row when (current_setting('dispatch.left_to_fill_document_block_texts', true) is distinct from 'true' and (old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_block_texts_row_security_stamp();
create or replace trigger zz_row_security_left_to_fill before update on public.document_blocks for each statement execute function public.row_security_left_to_fill();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_blocks for each row when (current_setting('dispatch.left_to_fill_document_blocks', true) is distinct from 'true' and (old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_blocks_row_security_stamp();
