drop trigger artifacts_question_document_removal_begin on public.artifacts;
drop trigger artifacts_question_document_removal_proof on public.artifacts;
drop trigger artifacts_question_document_removal_finish on public.artifacts;
drop function public.question_document_removal_proof();
create or replace function artifacts_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform question_owner_bump(new.issue_key, null);
    return null;
  end if;
  perform question_document_bump(old.id);
  if tg_op = 'DELETE' then
    if old.is_primary then
      perform question_owner_bump(old.issue_key, null);
    end if;
    return null;
  end if;
  perform question_document_bump(new.id);
  if old.is_primary is distinct from new.is_primary or old.issue_key is distinct from new.issue_key then
    if old.is_primary then
      perform question_owner_bump(old.issue_key, null);
    end if;
    if new.is_primary then
      perform question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;
alter function public.artifacts_question_revisions() security invoker;
alter function public.artifacts_question_revisions() reset all;
grant execute on function public.artifacts_question_revisions() to public;
alter function public.asks_question_revisions() security invoker;
alter function public.asks_question_revisions() reset all;
grant execute on function public.asks_question_revisions() to public;
alter function public.comments_question_revisions() security invoker;
alter function public.comments_question_revisions() reset all;
grant execute on function public.comments_question_revisions() to public;
do $legacy$
begin
  if to_regprocedure('public.messages_question_revisions()') is not null then
    execute $function$alter function public.messages_question_revisions() security invoker;
alter function public.messages_question_revisions() reset all;
grant execute on function public.messages_question_revisions() to public;
$function$;
  end if;
end $legacy$;
drop trigger zz_row_security_stamp on public.question_document_revisions;
drop trigger zz_row_security_stamp_unfilled on public.question_document_revisions;
drop function public.question_document_revisions_row_security_stamp();
drop trigger zz_row_security_stamp on public.question_version_revisions;
drop trigger zz_row_security_stamp_unfilled on public.question_version_revisions;
drop function public.question_version_revisions_row_security_stamp();
drop trigger zz_row_security_stamp on public.question_owner_revisions;
drop trigger zz_row_security_stamp_unfilled on public.question_owner_revisions;
drop function public.question_owner_revisions_row_security_stamp();
do $restore$
begin
  execute $function$create or replace function question_document_bump(bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_artifact_id is null then
    return;
  end if;
  -- bump:probe
  perform 1 from question_document_revisions r where r.artifact_id = $1 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_document_revisions r where r.artifact_id = $1 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_document_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_document_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_document_revisions (artifact_id, weight)
  select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end $$;$function$;
end $restore$;
do $restore$
begin
  execute $function$create or replace function question_version_bump(bump_artifact_id uuid, bump_number integer) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_artifact_id is null or bump_number is null then
    return;
  end if;
  -- bump:probe
  perform 1 from question_version_revisions r where r.artifact_id = $1 and r.number = $2 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_version_revisions r where r.artifact_id = $1 and r.number = $2 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_version_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_version_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_version_revisions (artifact_id, number, weight)
  select $1, $2, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end $$;$function$;
end $restore$;
do $restore$
begin
  execute $function$create or replace function question_owner_bump(bump_issue_key text, bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_issue_key is not null then
    -- bump:issue-probe
    perform 1 from question_owner_revisions r where r.issue_key = $1 and r.xid = pg_current_xact_id();
    -- end:issue-probe
    if found then
      return;
    end if;
    -- bump:issue-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.issue_key = $1 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (issue_key, weight)
    select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:issue-fold
  elsif bump_artifact_id is not null then
    -- bump:artifact-probe
    perform 1 from question_owner_revisions r where r.artifact_id = $2 and r.xid = pg_current_xact_id();
    -- end:artifact-probe
    if found then
      return;
    end if;
    -- bump:artifact-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.artifact_id = $2 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (artifact_id, weight)
    select $2, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:artifact-fold
  end if;
end $$;$function$;
end $restore$;
drop table public.question_document_removals;
