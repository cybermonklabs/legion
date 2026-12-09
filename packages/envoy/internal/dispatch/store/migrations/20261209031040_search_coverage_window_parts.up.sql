-- Window counts are repaired by fixed primary-key range, never by a full embeddings scan
-- holding the counts lock. This insert-only ledger keeps the same class effects as the original
-- delta table, with a part number as well. Writers update no shared counter row and take no
-- advisory lock. Old builds' folds and absolute recounts leave this ledger alone.
--
-- A repair replaces one part's visible ledger rows with its exact row counts at one snapshot.
-- An open writer's row changes and ledger inserts are both invisible there, so its inserts stay
-- and apply at commit. After every part has been repaired, the counts lock excludes folds while
-- the base is replaced by the ledger sum and the visible window deltas are deleted together.
-- Thus base + visible deltas stays exact for triggered writes; a completed pass also repairs
-- writes made with triggers disabled. TRUNCATE clears all three representations together.
--
-- Wait for writers that ran the old function body before installing its additive replacement.
-- Otherwise an old-body writer could commit after its part was repaired without a ledger row.
-- SHARE blocks writes, not reads; the 500 ms lock bound makes a busy migration retry rather
-- than hold new writes behind a long writer. The runner first excludes autovacuum on embeddings.
-- No existing row is read or rewritten: all statements are catalog-only or take a lock, so the
-- census's table-size exemption applies whatever embeddings holds. The census answers zero.
--
-- Bounds and the width_bucket comparison use the id column's database collation. The first and
-- last ranges have no lower and upper bound respectively, so arbitrary text ids, not only UUIDs,
-- belong to exactly one part. The arrays are literals: computing 255 thresholds per written row
-- would make the trigger's cost grow with the number of parts. The ordinary counting triggers
-- are kept, with the original delta and issue-refresh statements unchanged in each branch.
set local lock_timeout = '500ms';
lock table public.embeddings in share mode;

create table public.search_coverage_window_parts (
  kind text not null,
  part smallint not null,
  id bigint generated always as identity,
  model text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null,
  primary key (kind, part, id)
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);

create function public.search_coverage_part_bounds(p_kind text) returns text[]
language sql immutable parallel safe as $$
  select case p_kind
    when 'document_block' then '{01,02,03,04,05,06,07,08,09,0a,0b,0c,0d,0e,0f,10,11,12,13,14,15,16,17,18,19,1a,1b,1c,1d,1e,1f,20,21,22,23,24,25,26,27,28,29,2a,2b,2c,2d,2e,2f,30,31,32,33,34,35,36,37,38,39,3a,3b,3c,3d,3e,3f,40,41,42,43,44,45,46,47,48,49,4a,4b,4c,4d,4e,4f,50,51,52,53,54,55,56,57,58,59,5a,5b,5c,5d,5e,5f,60,61,62,63,64,65,66,67,68,69,6a,6b,6c,6d,6e,6f,70,71,72,73,74,75,76,77,78,79,7a,7b,7c,7d,7e,7f,80,81,82,83,84,85,86,87,88,89,8a,8b,8c,8d,8e,8f,90,91,92,93,94,95,96,97,98,99,9a,9b,9c,9d,9e,9f,a0,a1,a2,a3,a4,a5,a6,a7,a8,a9,aa,ab,ac,ad,ae,af,b0,b1,b2,b3,b4,b5,b6,b7,b8,b9,ba,bb,bc,bd,be,bf,c0,c1,c2,c3,c4,c5,c6,c7,c8,c9,ca,cb,cc,cd,ce,cf,d0,d1,d2,d3,d4,d5,d6,d7,d8,d9,da,db,dc,dd,de,df,e0,e1,e2,e3,e4,e5,e6,e7,e8,e9,ea,eb,ec,ed,ee,ef,f0,f1,f2,f3,f4,f5,f6,f7,f8,f9,fa,fb,fc,fd,fe,ff}'::text[]
    when 'comment_block' then '{comment/01,comment/02,comment/03,comment/04,comment/05,comment/06,comment/07,comment/08,comment/09,comment/0a,comment/0b,comment/0c,comment/0d,comment/0e,comment/0f,comment/10,comment/11,comment/12,comment/13,comment/14,comment/15,comment/16,comment/17,comment/18,comment/19,comment/1a,comment/1b,comment/1c,comment/1d,comment/1e,comment/1f,comment/20,comment/21,comment/22,comment/23,comment/24,comment/25,comment/26,comment/27,comment/28,comment/29,comment/2a,comment/2b,comment/2c,comment/2d,comment/2e,comment/2f,comment/30,comment/31,comment/32,comment/33,comment/34,comment/35,comment/36,comment/37,comment/38,comment/39,comment/3a,comment/3b,comment/3c,comment/3d,comment/3e,comment/3f,comment/40,comment/41,comment/42,comment/43,comment/44,comment/45,comment/46,comment/47,comment/48,comment/49,comment/4a,comment/4b,comment/4c,comment/4d,comment/4e,comment/4f,comment/50,comment/51,comment/52,comment/53,comment/54,comment/55,comment/56,comment/57,comment/58,comment/59,comment/5a,comment/5b,comment/5c,comment/5d,comment/5e,comment/5f,comment/60,comment/61,comment/62,comment/63,comment/64,comment/65,comment/66,comment/67,comment/68,comment/69,comment/6a,comment/6b,comment/6c,comment/6d,comment/6e,comment/6f,comment/70,comment/71,comment/72,comment/73,comment/74,comment/75,comment/76,comment/77,comment/78,comment/79,comment/7a,comment/7b,comment/7c,comment/7d,comment/7e,comment/7f,comment/80,comment/81,comment/82,comment/83,comment/84,comment/85,comment/86,comment/87,comment/88,comment/89,comment/8a,comment/8b,comment/8c,comment/8d,comment/8e,comment/8f,comment/90,comment/91,comment/92,comment/93,comment/94,comment/95,comment/96,comment/97,comment/98,comment/99,comment/9a,comment/9b,comment/9c,comment/9d,comment/9e,comment/9f,comment/a0,comment/a1,comment/a2,comment/a3,comment/a4,comment/a5,comment/a6,comment/a7,comment/a8,comment/a9,comment/aa,comment/ab,comment/ac,comment/ad,comment/ae,comment/af,comment/b0,comment/b1,comment/b2,comment/b3,comment/b4,comment/b5,comment/b6,comment/b7,comment/b8,comment/b9,comment/ba,comment/bb,comment/bc,comment/bd,comment/be,comment/bf,comment/c0,comment/c1,comment/c2,comment/c3,comment/c4,comment/c5,comment/c6,comment/c7,comment/c8,comment/c9,comment/ca,comment/cb,comment/cc,comment/cd,comment/ce,comment/cf,comment/d0,comment/d1,comment/d2,comment/d3,comment/d4,comment/d5,comment/d6,comment/d7,comment/d8,comment/d9,comment/da,comment/db,comment/dc,comment/dd,comment/de,comment/df,comment/e0,comment/e1,comment/e2,comment/e3,comment/e4,comment/e5,comment/e6,comment/e7,comment/e8,comment/e9,comment/ea,comment/eb,comment/ec,comment/ed,comment/ee,comment/ef,comment/f0,comment/f1,comment/f2,comment/f3,comment/f4,comment/f5,comment/f6,comment/f7,comment/f8,comment/f9,comment/fa,comment/fb,comment/fc,comment/fd,comment/fe,comment/ff}'::text[]
    when 'message_block' then '{message/01,message/02,message/03,message/04,message/05,message/06,message/07,message/08,message/09,message/0a,message/0b,message/0c,message/0d,message/0e,message/0f,message/10,message/11,message/12,message/13,message/14,message/15,message/16,message/17,message/18,message/19,message/1a,message/1b,message/1c,message/1d,message/1e,message/1f,message/20,message/21,message/22,message/23,message/24,message/25,message/26,message/27,message/28,message/29,message/2a,message/2b,message/2c,message/2d,message/2e,message/2f,message/30,message/31,message/32,message/33,message/34,message/35,message/36,message/37,message/38,message/39,message/3a,message/3b,message/3c,message/3d,message/3e,message/3f,message/40,message/41,message/42,message/43,message/44,message/45,message/46,message/47,message/48,message/49,message/4a,message/4b,message/4c,message/4d,message/4e,message/4f,message/50,message/51,message/52,message/53,message/54,message/55,message/56,message/57,message/58,message/59,message/5a,message/5b,message/5c,message/5d,message/5e,message/5f,message/60,message/61,message/62,message/63,message/64,message/65,message/66,message/67,message/68,message/69,message/6a,message/6b,message/6c,message/6d,message/6e,message/6f,message/70,message/71,message/72,message/73,message/74,message/75,message/76,message/77,message/78,message/79,message/7a,message/7b,message/7c,message/7d,message/7e,message/7f,message/80,message/81,message/82,message/83,message/84,message/85,message/86,message/87,message/88,message/89,message/8a,message/8b,message/8c,message/8d,message/8e,message/8f,message/90,message/91,message/92,message/93,message/94,message/95,message/96,message/97,message/98,message/99,message/9a,message/9b,message/9c,message/9d,message/9e,message/9f,message/a0,message/a1,message/a2,message/a3,message/a4,message/a5,message/a6,message/a7,message/a8,message/a9,message/aa,message/ab,message/ac,message/ad,message/ae,message/af,message/b0,message/b1,message/b2,message/b3,message/b4,message/b5,message/b6,message/b7,message/b8,message/b9,message/ba,message/bb,message/bc,message/bd,message/be,message/bf,message/c0,message/c1,message/c2,message/c3,message/c4,message/c5,message/c6,message/c7,message/c8,message/c9,message/ca,message/cb,message/cc,message/cd,message/ce,message/cf,message/d0,message/d1,message/d2,message/d3,message/d4,message/d5,message/d6,message/d7,message/d8,message/d9,message/da,message/db,message/dc,message/dd,message/de,message/df,message/e0,message/e1,message/e2,message/e3,message/e4,message/e5,message/e6,message/e7,message/e8,message/e9,message/ea,message/eb,message/ec,message/ed,message/ee,message/ef,message/f0,message/f1,message/f2,message/f3,message/f4,message/f5,message/f6,message/f7,message/f8,message/f9,message/fa,message/fb,message/fc,message/fd,message/fe,message/ff}'::text[]
    when 'ask_part' then '{ask/01,ask/02,ask/03,ask/04,ask/05,ask/06,ask/07,ask/08,ask/09,ask/0a,ask/0b,ask/0c,ask/0d,ask/0e,ask/0f,ask/10,ask/11,ask/12,ask/13,ask/14,ask/15,ask/16,ask/17,ask/18,ask/19,ask/1a,ask/1b,ask/1c,ask/1d,ask/1e,ask/1f,ask/20,ask/21,ask/22,ask/23,ask/24,ask/25,ask/26,ask/27,ask/28,ask/29,ask/2a,ask/2b,ask/2c,ask/2d,ask/2e,ask/2f,ask/30,ask/31,ask/32,ask/33,ask/34,ask/35,ask/36,ask/37,ask/38,ask/39,ask/3a,ask/3b,ask/3c,ask/3d,ask/3e,ask/3f,ask/40,ask/41,ask/42,ask/43,ask/44,ask/45,ask/46,ask/47,ask/48,ask/49,ask/4a,ask/4b,ask/4c,ask/4d,ask/4e,ask/4f,ask/50,ask/51,ask/52,ask/53,ask/54,ask/55,ask/56,ask/57,ask/58,ask/59,ask/5a,ask/5b,ask/5c,ask/5d,ask/5e,ask/5f,ask/60,ask/61,ask/62,ask/63,ask/64,ask/65,ask/66,ask/67,ask/68,ask/69,ask/6a,ask/6b,ask/6c,ask/6d,ask/6e,ask/6f,ask/70,ask/71,ask/72,ask/73,ask/74,ask/75,ask/76,ask/77,ask/78,ask/79,ask/7a,ask/7b,ask/7c,ask/7d,ask/7e,ask/7f,ask/80,ask/81,ask/82,ask/83,ask/84,ask/85,ask/86,ask/87,ask/88,ask/89,ask/8a,ask/8b,ask/8c,ask/8d,ask/8e,ask/8f,ask/90,ask/91,ask/92,ask/93,ask/94,ask/95,ask/96,ask/97,ask/98,ask/99,ask/9a,ask/9b,ask/9c,ask/9d,ask/9e,ask/9f,ask/a0,ask/a1,ask/a2,ask/a3,ask/a4,ask/a5,ask/a6,ask/a7,ask/a8,ask/a9,ask/aa,ask/ab,ask/ac,ask/ad,ask/ae,ask/af,ask/b0,ask/b1,ask/b2,ask/b3,ask/b4,ask/b5,ask/b6,ask/b7,ask/b8,ask/b9,ask/ba,ask/bb,ask/bc,ask/bd,ask/be,ask/bf,ask/c0,ask/c1,ask/c2,ask/c3,ask/c4,ask/c5,ask/c6,ask/c7,ask/c8,ask/c9,ask/ca,ask/cb,ask/cc,ask/cd,ask/ce,ask/cf,ask/d0,ask/d1,ask/d2,ask/d3,ask/d4,ask/d5,ask/d6,ask/d7,ask/d8,ask/d9,ask/da,ask/db,ask/dc,ask/dd,ask/de,ask/df,ask/e0,ask/e1,ask/e2,ask/e3,ask/e4,ask/e5,ask/e6,ask/e7,ask/e8,ask/e9,ask/ea,ask/eb,ask/ec,ask/ed,ask/ee,ask/ef,ask/f0,ask/f1,ask/f2,ask/f3,ask/f4,ask/f5,ask/f6,ask/f7,ask/f8,ask/f9,ask/fa,ask/fb,ask/fc,ask/fd,ask/fe,ask/ff}'::text[]
  end
$$;

create function public.search_coverage_part(p_kind text, p_id text) returns smallint
language sql immutable parallel safe as $$
  select pg_catalog.width_bucket(p_id, public.search_coverage_part_bounds(p_kind))::smallint
$$;

create or replace function public.search_coverage_count_embeddings() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    insert into public.search_coverage_window_parts (kind, part, model, matched, dead, items)
    select w.kind, w.part, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.count(*)
    from (select r.kind, public.search_coverage_part(r.kind, r.id) as part, r.model, r.dead,
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4, 5;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from new_rows r where r.kind = 'issue') k
    order by k.id;
  elsif tg_op = 'UPDATE' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.sum(w.items)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched, -1 as items
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]'
          union all
          select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), 1
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4
    having pg_catalog.sum(w.items) <> 0;
    insert into public.search_coverage_window_parts (kind, part, model, matched, dead, items)
    select w.kind, w.part, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.sum(w.items)
    from (select r.kind, public.search_coverage_part(r.kind, r.id) as part, r.model, r.dead,
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched, -1 as items
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]'
          union all
          select r.kind, public.search_coverage_part(r.kind, r.id), r.model, r.dead,
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), 1
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4, 5
    having pg_catalog.sum(w.items) <> 0;
    perform public.search_coverage_issue_refresh(k.id)
    from (select coalesce(o.id, n.id) as id
          from (select r.id, r.embedding is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                from old_rows r where r.kind = 'issue') o
          full join (select r.id, r.embedding is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                     from new_rows r where r.kind = 'issue') n on n.id = o.id
          where (o.id, o.unembedded, o.embedded_hash, o.model, o.dead, o.pending_since)
            is distinct from (n.id, n.unembedded, n.embedded_hash, n.model, n.dead, n.pending_since)) k
    order by k.id;
  else
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, -pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    insert into public.search_coverage_window_parts (kind, part, model, matched, dead, items)
    select w.kind, w.part, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, -pg_catalog.count(*)
    from (select r.kind, public.search_coverage_part(r.kind, r.id) as part, r.model, r.dead,
                 coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4, 5;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from old_rows r where r.kind = 'issue') k
    order by k.id;
  end if;
  return null;
end $$;

create or replace function public.search_coverage_truncated() returns trigger
language plpgsql as $$
begin
  if tg_nargs > 0 then
    update public.search_coverage_counts set items = 0 where kind = any (tg_argv) and items <> 0;
    delete from public.search_coverage_deltas where kind = any (tg_argv);
    delete from public.search_coverage_window_parts where kind = any (tg_argv);
  end if;
  if tg_table_name = 'issues' then
    delete from public.search_coverage_issues;
  elsif tg_table_name in ('embeddings', 'artifacts', 'artifact_versions') then
    perform public.search_coverage_issue_refresh(i.key) from public.issues i order by i.key;
  end if;
  return null;
end $$;
