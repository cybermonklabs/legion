lock table "public"."comment_block_texts",
  "public"."comment_blocks"
  in access exclusive mode nowait;
drop trigger zz_row_security_check_insert on public.comment_block_texts;
drop function public.comment_block_texts_row_security_check_insert();
create or replace function public.comment_block_texts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_block_texts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  select true, true, (p.project_key)::text, (null::text)::text, (null::text[])::text[] into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from public.comments p where (p.id = t.comment_id);
  if not found then source_0_present := false; source_fact_0_present := false; end if;
end if;
end if;
new.project_key := case when (t.comment_id is not null) and not source_0_present then '!' else source_fact_0_project end;
return new;
end
$$;
drop trigger zz_row_security_check_insert on public.comment_blocks;
drop function public.comment_blocks_row_security_check_insert();
create or replace function public.comment_blocks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_blocks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  select true, true, (p.project_key)::text, (null::text)::text, (null::text[])::text[] into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from public.comments p where (p.id = t.comment_id);
  if not found then source_0_present := false; source_fact_0_present := false; end if;
end if;
end if;
new.project_key := case when (t.comment_id is not null) and not source_0_present then '!' else source_fact_0_project end;
return new;
end
$$;
