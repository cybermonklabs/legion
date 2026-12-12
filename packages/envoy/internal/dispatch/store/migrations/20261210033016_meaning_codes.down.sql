-- Rolls back 20261210033016 by hand, after 20261210033017's rollback: the trigger on artifacts
-- first, so no removal of a document fires a function this drops, then the functions and the
-- registry.
set local lock_timeout = '500ms';
drop trigger if exists meaning_owner_removed on public.artifacts;
drop function if exists public.meaning_owner_removed();
drop function if exists public.meaning_codes_drop_set(text);
drop function if exists public.meaning_codes_create_set(text, bigint, text, text, integer);
drop function if exists public.meaning_code_owner(text, text);
drop table if exists public.meaning_codes_sets;
