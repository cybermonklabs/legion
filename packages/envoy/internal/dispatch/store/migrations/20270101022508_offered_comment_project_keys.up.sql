-- 20270101022508_offered_comment_project_keys.up.sql: Check offered keys on comment blocks and their recorded text.
lock table "public"."comment_block_texts",
  "public"."comment_blocks"
  in share row exclusive mode nowait;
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
revoke all on function public.comment_block_texts_row_security_stamp() from public;
create or replace function public.comment_block_texts_row_security_check_parents(parent_ids uuid[])
returns table (id uuid, project_key text)
language plpgsql volatile as $$
begin
  perform p.id from public.comments p where p.id = any(parent_ids) order by p.id for key share;
  return query select p.id, (p.project_key)::text from public.comments p where p.id = any(parent_ids);
end
$$;
revoke all on function public.comment_block_texts_row_security_check_parents(uuid[]) from public;
create or replace function public.comment_block_texts_row_security_check_insert() returns trigger
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  rejected record;
begin
  select t.comment_id, t.project_key into rejected
  from offered_rows t
  left join public.comment_block_texts_row_security_check_parents(array(select distinct r.comment_id from offered_rows r)) p on (p.id = t.comment_id)
  where t.project_key is distinct from case when (t.comment_id is not null) and p.id is null then '!' else p.project_key end
  limit 1;
  if found then
    if exists (
      select from (select rejected.comment_id) t(comment_id)
      left join public.comments p on (p.id = t.comment_id)
      where rejected.project_key is not distinct from case when (t.comment_id is not null) and p.id is null then '!' else p.project_key end
    ) then
      raise sqlstate '40001' using message = 'offered project key does not match', constraint = 'dispatch_offered_project_key';
    end if;
    raise sqlstate '23514' using message = 'offered project key does not match', constraint = 'dispatch_offered_project_key';
  end if;
  return null;
end
$$;
revoke all on function public.comment_block_texts_row_security_check_insert() from public;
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
revoke all on function public.comment_blocks_row_security_stamp() from public;
create or replace function public.comment_blocks_row_security_check_parents(parent_ids uuid[])
returns table (id uuid, project_key text)
language plpgsql volatile as $$
begin
  perform p.id from public.comments p where p.id = any(parent_ids) order by p.id for key share;
  return query select p.id, (p.project_key)::text from public.comments p where p.id = any(parent_ids);
end
$$;
revoke all on function public.comment_blocks_row_security_check_parents(uuid[]) from public;
create or replace function public.comment_blocks_row_security_check_insert() returns trigger
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  rejected record;
begin
  select t.comment_id, t.project_key into rejected
  from offered_rows t
  left join public.comment_blocks_row_security_check_parents(array(select distinct r.comment_id from offered_rows r)) p on (p.id = t.comment_id)
  where t.project_key is distinct from case when (t.comment_id is not null) and p.id is null then '!' else p.project_key end
  limit 1;
  if found then
    if exists (
      select from (select rejected.comment_id) t(comment_id)
      left join public.comments p on (p.id = t.comment_id)
      where rejected.project_key is not distinct from case when (t.comment_id is not null) and p.id is null then '!' else p.project_key end
    ) then
      raise sqlstate '40001' using message = 'offered project key does not match', constraint = 'dispatch_offered_project_key';
    end if;
    raise sqlstate '23514' using message = 'offered project key does not match', constraint = 'dispatch_offered_project_key';
  end if;
  return null;
end
$$;
revoke all on function public.comment_blocks_row_security_check_insert() from public;
create or replace trigger zz_row_security_stamp before update of "comment_id", "project_key" on public.comment_block_texts for each row execute function public.comment_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp_insert before insert on public.comment_block_texts for each row when (new.project_key is null) execute function public.comment_block_texts_row_security_stamp();
create or replace trigger zz_row_security_check_insert after insert on public.comment_block_texts referencing new table as offered_rows for each statement execute function public.comment_block_texts_row_security_check_insert();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_block_texts for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp before update of "comment_id", "project_key" on public.comment_blocks for each row execute function public.comment_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp_insert before insert on public.comment_blocks for each row when (new.project_key is null) execute function public.comment_blocks_row_security_stamp();
create or replace trigger zz_row_security_check_insert after insert on public.comment_blocks referencing new table as offered_rows for each statement execute function public.comment_blocks_row_security_check_insert();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_blocks for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_blocks_row_security_stamp();
