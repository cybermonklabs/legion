-- 20261222224943_search_items_bm25_terms.up.sql
--
-- search_items_bm25_terms holds, for each search item whose text is longer than
-- search_items_bm25_min_bytes() (4,096 bytes), the word counts pg_textsearch takes from that text:
-- each lexeme and its count, added over the chunks pg_textsearch 1.5.1 cuts the text into
-- (tp_tokenize_text), and the text's length in lexeme positions as pg_textsearch quantizes it (its
-- fieldnorm). The BM25 read scores a candidate that has them from them, with idf and the average
-- length from pg_textsearch's own scores of probe texts, where it scored the candidate's text before
-- (api.searchBM25TermsScore), within 1e-4 of the text score relatively; the Search page
-- (docs/site/src/content/docs/dispatch/server/search.md) holds what production measured of it. A
-- candidate whose counts cannot give its score (none, another stamp, a word whose idf no probe
-- solves) is scored from its text.
--
-- The counts live in a table of their own so that no write of them rewrites a search_items row:
-- pg_textsearch keeps an old row version in its bm25 indexes' document count, total length and term
-- frequencies, so rewriting every long row in place would move every score. The two triggers below
-- write them in the transaction that writes the text, and the fill (store.FillBM25CountsWhen)
-- writes them for the items written before; a delete of a search_items row deletes its counts (on
-- delete cascade). cybermonklabs/legion#9412 kept each chunk's tsvector, positions and all, in
-- search_items_bm25_counts (2,410 MB on production, dropped by 20261217064910, which shipped in
-- legion-envoy-v40.10.1); the read needs each lexeme's count alone. The tables and functions here
-- have names of their own, so no statement of that form reads or writes them.
--
-- The foreign key and the two triggers take SHARE ROW EXCLUSIVE on search_items, which waits for the
-- table's open writers (the worker's batches) and holds new ones while this transaction runs; no row
-- is read but the probe of the fill's record, which stops at the first row, and none is locked or
-- rewritten. lock_timeout bounds the wait, and the runner tries again within its budget
-- (pgmigrate.LockTimeoutRetryBudget). search_items_bm25_config() exists (20261213152844).
--
-- On production on 2026-12-18 (dispatch://INFRA-8556/artifact/infra8556-sizing-production-txt),
-- 145,483 of 1,058,357 items held more than 4,096 bytes, 4.68 GB of text, beside search_items'
-- 1.20 GiB heap (15.96 GiB with its TOAST and indexes). In a sample of 1,500 of those items (53.0 MB
-- of text), their counts came to about 0.37 bytes a byte of text before compression, so
-- search_items_bm25_terms should hold about 1.7 GB of counts before its keys, stamps, index and
-- write-ahead log. Counting that sample took 27.6 s: 0.42 ms a KB to cut the texts into chunks and
-- make their vectors, and 0.52 ms a KB for the whole statement, which grouped each text's words
-- twice where search_items_bm25_terms_of groups them once; without one grouping, the estimated rate
-- is 0.47 ms a KB. At those estimated rates, the 4.68 GB take about 37 to 41 minutes of one
-- backend's work; the fill rests after each batch but the last for as long as the batch took, so it
-- runs about twice that long, before its pauses while the server is busy and before contention.
--
-- On the CI image, on a box at a load of about 1,000, an update that changes the text of an item of
-- 1 MiB of 20,000 distinct words took 0.41 s against 0.31 s with the update trigger off, the median
-- of seven each (dispatch://INFRA-8556/artifact/infra8556-write-cost-at-the-cap-txt and its program,
-- dispatch://INFRA-8556/artifact/infra8556-write-cost-at-the-cap-program-txt). Those words count
-- faster than production's text: at the estimated 0.47 to 0.52 ms a KB, 1 MiB of production's text
-- takes about 0.5 s to count. Beside the counts fill, on an isolated build node with the counting
-- function slowed to production's 0.52 ms a KB, writes reached search_items in 1.833 s at p95 over
-- 13,904 writes, against 1.828 s over 630 with no fill, inside the 2 s at p95 within which a write
-- reaches search_items (dispatch://INFRA-8556/artifact/infra8556-counts-fill-latency-txt and its
-- program, dispatch://INFRA-8556/artifact/infra8556-counts-fill-latency-program-txt).
set local lock_timeout = '500ms';

create table public.search_items_bm25_terms (
  kind text not null,
  id text not null,
  -- Each lexeme of the text once, in byte order (collate "C"), and beside it its count: the number
  -- of its positions in each chunk's tsvector, added over the chunks.
  lexemes text[] not null,
  -- A chunk holds at most 262,144 bytes and a lexeme at most 255 positions in it, so a count and the
  -- length are far inside a 32-bit integer.
  -- squawk-ignore prefer-bigint-over-int
  counts int[] not null,
  -- The length in lexeme positions, as pg_textsearch's fieldnorm quantizes it.
  -- squawk-ignore prefer-bigint-over-int
  length int not null,
  -- What the counts were computed under (search_items_bm25_fingerprint): the read uses counts of the
  -- current stamp alone, and the fill writes again those of another.
  stamp text not null,
  constraint search_items_bm25_terms_elements check (
    cardinality(lexemes) = cardinality(counts)
    and array_position(lexemes, null) is null
    and array_position(counts, null) is null),
  primary key (kind, id),
  foreign key (kind, id) references public.search_items (kind, id) on delete cascade
);
-- The boot reads the smallest and the largest stamp through this index to learn whether any row was
-- written under another fingerprint (store.ReopenStaleBM25CountsFill).
create index search_items_bm25_terms_stamp on public.search_items_bm25_terms (stamp);

-- One stamp names what the counts were computed under: the configuration's and the parser's names,
-- the ordered mappings with their dictionaries and templates, the server's major version,
-- pg_textsearch's version, and the database's character classification (LC_CTYPE) and the version
-- of its collation, which the parser's character classes follow.
create function public.search_items_bm25_fingerprint(config regconfig) returns text
language sql stable parallel safe set search_path = pg_catalog as $$
  select md5(jsonb_build_array(
    cn.nspname, c.cfgname, pn.nspname, p.prsname,
    current_setting('server_version_num')::int / 10000,
    (select e.extversion from pg_extension e where e.extname = 'pg_textsearch'),
    d.datctype, pg_database_collation_actual_version(d.oid),
    coalesce((select jsonb_agg(jsonb_build_array(m.maptokentype, m.mapseqno,
                       dn.nspname, dc.dictname, dc.dictinitoption, tn.nspname, t.tmplname)
                       order by m.maptokentype, m.mapseqno)
                from pg_ts_config_map m
                join pg_ts_dict dc on dc.oid = m.mapdict
                join pg_namespace dn on dn.oid = dc.dictnamespace
                join pg_ts_template t on t.oid = dc.dicttemplate
                join pg_namespace tn on tn.oid = t.tmplnamespace
               where m.mapcfg = c.oid), '[]'::jsonb))::text)
    from pg_ts_config c
    join pg_namespace cn on cn.oid = c.cfgnamespace
    join pg_ts_parser p on p.oid = c.cfgparser
    join pg_namespace pn on pn.oid = p.prsnamespace
    join pg_database d on d.datname = current_database()
   where c.oid = config::oid
$$;

-- pg_textsearch 1.5.1's fieldnorm (src/segment/fieldnorm.c, FIELDNORM_DECODE_TABLE): a length is
-- kept as the largest of these 256 values at or below it.
create function public.search_items_bm25_fieldnorm(length int) returns int
language sql immutable parallel safe set search_path = pg_catalog as $$
  select max(f)::int from unnest('{0,1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30,31,32,33,34,35,36,37,38,39,40,42,44,46,48,50,52,54,56,60,64,68,72,76,80,84,88,96,104,112,120,128,136,144,152,168,184,200,216,232,248,264,280,312,344,376,408,440,472,504,536,600,664,728,792,856,920,984,1048,1176,1304,1432,1560,1688,1816,1944,2072,2328,2584,2840,3096,3352,3608,3864,4120,4632,5144,5656,6168,6680,7192,7704,8216,9240,10264,11288,12312,13336,14360,15384,16408,18456,20504,22552,24600,26648,28696,30744,32792,36888,40984,45080,49176,53272,57368,61464,65560,73752,81944,90136,98328,106520,114712,122904,131096,147480,163864,180248,196632,213016,229400,245784,262168,294936,327704,360472,393240,426008,458776,491544,524312,589848,655384,720920,786456,851992,917528,983064,1048600,1179672,1310744,1441816,1572888,1703960,1835032,1966104,2097176,2359320,2621464,2883608,3145752,3407896,3670040,3932184,4194328,4718616,5242904,5767192,6291480,6815768,7340056,7864344,8388632,9437208,10485784,11534360,12582936,13631512,14680088,15728664,16777240,18874392,20971544,23068696,25165848,27263000,29360152,31457304,33554456,37748760,41943064,46137368,50331672,54525976,58720280,62914584,67108888,75497496,83886104,92274712,100663320,109051928,117440536,125829144,134217752,150994968,167772184,184549400,201326616,218103832,234881048,251658264,268435480,301989912,335544344,369098776,402653208,436207640,469762072,503316504,536870936,603979800,671088664,738197528,805306392,872415256,939524120,1006632984,1073741848,1207959576,1342177304,1476395032,1610612760,1744830488,1879048216,2013265944}'::int8[]) f
   where f <= length
$$;

-- The counts of a text as pg_textsearch 1.5.1's tp_tokenize_text takes them: a text of at most
-- 262,144 bytes is one chunk; a longer one is cut after its last ASCII whitespace at or before
-- 262,144 bytes, or, with none, at its last character boundary there, and so on. Each chunk's
-- tsvector gives each lexeme as many as its positions, which to_tsvector holds to 255, and the
-- counts and the length are added over the chunks. Of the chunk function of
-- cybermonklabs/legion#9412, which a test held equal to pg_textsearch's text score.
create function public.search_items_bm25_terms_of(t text, out lexemes text[], out counts int[], out length int)
language plpgsql stable parallel safe set search_path = pg_catalog as $$
declare
  config regconfig := public.search_items_bm25_config();
  b bytea := convert_to(t, 'UTF8');
  n int := octet_length(t);
  off int := 0; take int; i int;
  vectors tsvector[] := '{}';
begin
  loop
    if n - off <= 262144 then
      take := n - off;
    else
      take := 0;
      for i in reverse 262144..1 loop
        if get_byte(b, off + i - 1) in (32, 9, 10, 13, 12) then take := i; exit; end if;
      end loop;
      if take = 0 then
        take := 262144;
        while (get_byte(b, off + take) & 192) = 128 loop
          take := take - 1;
        end loop;
      end if;
    end if;
    vectors := array_append(vectors, to_tsvector(config, convert_from(substring(b from off + 1 for take), 'UTF8')));
    off := off + take;
    exit when off >= n;
  end loop;
  select coalesce(array_agg(w.lexeme order by w.lexeme collate "C"), '{}'),
         coalesce(array_agg(w.count order by w.lexeme collate "C"), '{}'),
         public.search_items_bm25_fieldnorm(coalesce(sum(w.count), 0)::int)
    into lexemes, counts, length
    from (select u.lexeme, sum(coalesce(array_length(u.positions, 1), 1))::int as count
            from unnest(vectors) v cross join lateral unnest(v) u group by u.lexeme) w;
end $$;

create function public.search_items_bm25_min_bytes() returns integer
language sql immutable parallel safe as $$ select 4096 $$;

-- The count writer inside a write of search_items: the inserted or changed text's counts replace
-- the row's, and a text at or below the threshold deletes them. An upsert that leaves the row as it
-- was fires neither trigger, so an unchanged text is never tokenized, and a changed one once.
create function public.search_items_bm25_terms_write() returns trigger
language plpgsql set search_path = pg_catalog as $$
begin
  if octet_length(new.text) > public.search_items_bm25_min_bytes() then
    insert into public.search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
    select new.kind, new.id, c.lexemes, c.counts, c.length,
           public.search_items_bm25_fingerprint(public.search_items_bm25_config())
      from public.search_items_bm25_terms_of(new.text) c
    on conflict (kind, id) do update
       set lexemes = excluded.lexemes, counts = excluded.counts, length = excluded.length, stamp = excluded.stamp;
  else
    delete from public.search_items_bm25_terms where kind = new.kind and id = new.id;
  end if;
  return null;
end $$;
-- The insert trigger's WHEN reads the threshold too, so a changed threshold moves it with the
-- function and the fill; the server folds the immutable function to its constant there.
create trigger search_items_bm25_terms_insert after insert on public.search_items
  for each row when (octet_length(new.text) > public.search_items_bm25_min_bytes())
  execute function public.search_items_bm25_terms_write();
create trigger search_items_bm25_terms_update after update of text on public.search_items
  for each row when (new.text is distinct from old.text)
  execute function public.search_items_bm25_terms_write();

-- One row, in search_items_fill's shape (20261201082431): the key the fill passed last, whether it
-- has finished, whether it rewrites current counts too (force), and when it finished. It is
-- inserted after the triggers, under their lock, so a row written before them is one the probe
-- sees: a database holding no search item records the fill done here and never runs a pass.
create table public.search_items_bm25_terms_fill (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null default false,
  force boolean not null default false,
  completed_at timestamptz
);
insert into public.search_items_bm25_terms_fill (done, completed_at)
select not held.items, case when not held.items then now() end
  from (select exists (select from public.search_items) as items) held;
