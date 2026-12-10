-- Rolls back 20261210033016 by hand, after 20261210033017's rollback: the triggers first, so no
-- write of embeddings or artifacts fires a function this drops, then the functions and the
-- tables, whose storage goes with them.
set local lock_timeout = '500ms';
drop trigger if exists meaning_owner_removed on public.artifacts;
drop trigger if exists meaning_codes_a_insert on public.embeddings;
drop trigger if exists meaning_codes_b_vector on public.embeddings;
drop trigger if exists meaning_codes_c_covers on public.embeddings;
drop trigger if exists meaning_codes_d_delete on public.embeddings;
drop trigger if exists meaning_codes_e_truncate on public.embeddings;
drop function if exists public.meaning_owner_removed();
drop function if exists public.meaning_codes_sync();
drop function if exists public.meaning_codes_covers();
drop function if exists public.meaning_codes_truncated();
drop function if exists public.meaning_codes_write(text, text, text, timestamptz, public.vector, text[]);
drop function if exists public.meaning_codes_forget(text, text);
drop function if exists public.meaning_codes_drop_set(text);
drop function if exists public.meaning_codes_create_set(text, bigint, text, text, integer);
drop function if exists public.meaning_code_owner(text, text);
drop table if exists public.meaning_codes_comment;
drop table if exists public.meaning_codes_document;
drop table if exists public.meaning_halfvecs;
drop table if exists public.meaning_codes_sets;
