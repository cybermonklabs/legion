lock table "public"."comment_block_texts",
  "public"."comment_blocks"
  in share row exclusive mode nowait;
create or replace function public.comment_block_texts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  cached text;
begin
  if tg_op = 'INSERT' then
    cached := current_setting('dispatch.stamp_comment', true);
    if left(cached, 36) = new.comment_id::text then
      new.project_key := case when substr(cached, 37, 1) = ':' then substr(cached, 38) end;
      return new;
    end if;
    perform 1 from public.comments p where (p.id = new.comment_id) order by p.id for key share;
    select (p.project_key)::text into new.project_key from public.comments p where (p.id = new.comment_id);
    new.project_key := case when (new.comment_id is not null) and not found then '!' else new.project_key end;
    perform set_config('dispatch.stamp_comment', new.comment_id::text || coalesce(':' || new.project_key, ''), true);
    return new;
  end if;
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
end;
end
$$;
create or replace function public.comment_block_texts_row_security_check_insert() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  perform 1 from public.comments p
    join (select distinct comment_id from stamped_rows) t on (p.id = t.comment_id)
    order by p.id for key share of p;
  if exists (
    select from (select distinct comment_id, project_key from stamped_rows) t
    left join public.comments p on (p.id = t.comment_id)
    where t.project_key is distinct from case when (t.comment_id is not null) and not (p.id is not null) then '!' else (p.project_key)::text end
  ) then
    raise check_violation using message = 'comment block project key differs from its comment',
      constraint = 'comment_block_project_key_matches_parent';
  end if;
  perform set_config('dispatch.stamp_comment', '', true);
  return null;
end
$$;
revoke all on function public.comment_block_texts_row_security_check_insert() from public;
do $$ begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.comment_block_texts_row_security_check_insert() from dispatch_reader;
  end if;
end $$;
create or replace function public.comment_blocks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  cached text;
begin
  if tg_op = 'INSERT' then
    cached := current_setting('dispatch.stamp_comment', true);
    if left(cached, 36) = new.comment_id::text then
      new.project_key := case when substr(cached, 37, 1) = ':' then substr(cached, 38) end;
      return new;
    end if;
    perform 1 from public.comments p where (p.id = new.comment_id) order by p.id for key share;
    select (p.project_key)::text into new.project_key from public.comments p where (p.id = new.comment_id);
    new.project_key := case when (new.comment_id is not null) and not found then '!' else new.project_key end;
    perform set_config('dispatch.stamp_comment', new.comment_id::text || coalesce(':' || new.project_key, ''), true);
    return new;
  end if;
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
end;
end
$$;
create or replace function public.comment_blocks_row_security_check_insert() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  perform 1 from public.comments p
    join (select distinct comment_id from stamped_rows) t on (p.id = t.comment_id)
    order by p.id for key share of p;
  if exists (
    select from (select distinct comment_id, project_key from stamped_rows) t
    left join public.comments p on (p.id = t.comment_id)
    where t.project_key is distinct from case when (t.comment_id is not null) and not (p.id is not null) then '!' else (p.project_key)::text end
  ) then
    raise check_violation using message = 'comment block project key differs from its comment',
      constraint = 'comment_block_project_key_matches_parent';
  end if;
  perform set_config('dispatch.stamp_comment', '', true);
  return null;
end
$$;
revoke all on function public.comment_blocks_row_security_check_insert() from public;
do $$ begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.comment_blocks_row_security_check_insert() from dispatch_reader;
  end if;
end $$;
create or replace trigger zz_row_security_check_insert after insert on public.comment_block_texts
  referencing new table as stamped_rows for each statement execute function public.comment_block_texts_row_security_check_insert();
create or replace trigger zz_row_security_check_insert after insert on public.comment_blocks
  referencing new table as stamped_rows for each statement execute function public.comment_blocks_row_security_check_insert();
