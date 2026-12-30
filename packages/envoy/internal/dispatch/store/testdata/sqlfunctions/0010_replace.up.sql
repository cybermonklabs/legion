drop function if exists public.removed(int4);
create or replace function public.replaced(n pg_catalog.int4) returns int language sql as $$select n$$;
alter function public.renamed(integer) rename to renamed_writer;
create function renamed(n int) returns int language sql as $$select n$$;
alter function renamed(int) stable;
