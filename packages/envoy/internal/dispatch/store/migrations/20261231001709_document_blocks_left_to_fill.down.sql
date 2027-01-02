-- Each update of a block or of a block's text without keys stamps the row again, also before the key fill begins. Every
-- build can serve meanwhile. A refused lock changes nothing: run the file again.
lock table "public"."document_block_texts",
  "public"."document_blocks"
  in access exclusive mode nowait;
drop trigger zz_row_security_left_to_fill on public.document_block_texts;
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_block_texts for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_block_texts_row_security_stamp();
drop trigger zz_row_security_left_to_fill on public.document_blocks;
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_blocks for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_blocks_row_security_stamp();
drop function public.row_security_left_to_fill();
