-- search_items_bm25_counts holds the BM25 word counts of each search item whose text is longer than
-- search_items_bm25_min_bytes(), keyed as search_items is. The counts live in a table of their own
-- so that no write of them rewrites a search_items row: pg_textsearch keeps an old row version in
-- its bm25 indexes' document count, total length and term frequencies, so rewriting every long row
-- in place would move the scores and the ranks of the read that scores from text. Only the two
-- triggers below and the fill (store.FillBM25CountsWhen) write this table, and a delete of a
-- search_items row deletes its counts (on delete cascade).
--
-- The foreign key and the two triggers take SHARE ROW EXCLUSIVE on search_items, which waits for the
-- table's open writers (the worker's and the fill's batches, older binaries' included) and holds new
-- ones while this transaction runs. No search_items row is read but by the probe of the fill's
-- record, which stops at the first row, and none is locked or rewritten. lock_timeout bounds the
-- wait, and the runner tries again.
set local lock_timeout = '500ms';

create table search_items_bm25_counts (
  kind text not null,
  id text not null,
  chunks tsvector[] not null,
  -- A chunk holds at most 262,144 bytes of text (search_items_bm25_chunks), so its length, a count
  -- of word positions, is far inside a 32-bit integer.
  -- squawk-ignore prefer-bigint-over-int
  lens int[] not null,
  stamp text not null,
  -- Each chunk has its vector and its length, and neither is missing: a read that rebuilds a
  -- chunk's text from its counts reads both, chunk by chunk.
  constraint search_items_bm25_counts_elements check (
    array_position(chunks, null) is null
    and array_position(lens, null) is null
    and cardinality(chunks) = cardinality(lens)),
  primary key (kind, id),
  foreign key (kind, id) references search_items (kind, id) on delete cascade
);
-- The boot reads the smallest and the largest stamp through this index to learn whether any row was
-- written under another fingerprint (store.ReopenStaleBM25CountsFill).
create index search_items_bm25_counts_stamp on search_items_bm25_counts (stamp);

-- The index builder, the count writers and the scorer all read this configuration.
create function search_items_bm25_config() returns regconfig
language sql immutable parallel safe as $$ select 'pg_catalog.english'::regconfig $$;

-- A missing or invalid configuration cannot establish the fast path.
create function search_items_bm25_read_config() returns regconfig
language plpgsql stable parallel safe as $$
begin
  return search_items_bm25_config();
exception when others then
  return null;
end $$;

-- One stamp describes what the counts were computed under: the configuration's and the parser's
-- names, the ordered mappings with their dictionaries and templates, the server's major version,
-- pg_textsearch's version, and the database's character classification (LC_CTYPE) and the
-- version of its collation, which the parser's character classes follow.
create function search_items_bm25_fingerprint(config regconfig) returns text
language sql stable parallel safe as $$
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

-- The scorer checks the reloption of the particular index it names. Dispatch
-- creates those indexes with the shared config; manual changes require REINDEX.
create function search_items_bm25_index_matches(index_name text) returns boolean
language plpgsql stable parallel safe as $$
declare configured regconfig; actual regconfig;
begin
  configured := search_items_bm25_read_config();
  if configured is null then return false; end if;
  select o.option_value::regconfig into actual
    from pg_class c cross join lateral pg_options_to_table(c.reloptions) o
   where c.oid = to_regclass(index_name) and c.relkind = 'i' and o.option_name = 'text_config';
  return coalesce(actual = configured, false);
exception when undefined_object or invalid_schema_name or invalid_text_representation then
  return false;
end $$;

-- Mirrors pg_textsearch 1.5.1's tp_tokenize_text, including UTF-8 boundaries
-- when the chunk contains no ASCII whitespace.
create function search_items_bm25_chunks(t text, out vecs tsvector[], out lens int[])
returns record language plpgsql stable parallel safe as $$
declare
  config regconfig; b bytea; n int; off int := 0; take int; remaining int; i int; v tsvector; l int;
begin
  n := octet_length(t);
  config := search_items_bm25_config();
  b := convert_to(t, 'UTF8');
  vecs := '{}'; lens := '{}';
  loop
    remaining := n - off;
    if remaining <= 262144 then
      take := remaining;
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
    v := to_tsvector(config, convert_from(substring(b from off + 1 for take), 'UTF8'));
    select coalesce(sum(coalesce(array_length(positions, 1), 1)), 0)::int into l from unnest(v);
    vecs := array_append(vecs, v); lens := array_append(lens, l);
    off := off + take;
    exit when off >= n;
  end loop;
end $$;

create function search_items_bm25_min_bytes() returns integer
language sql immutable parallel safe as $$ select 4096 $$;

-- The count writer inside a write of search_items: the inserted or changed text's counts replace
-- the row's, and a text at or below the threshold deletes them. An upsert that leaves the row as
-- it was fires neither trigger, so an unchanged text is never tokenized, and a changed one is
-- tokenized once.
create function search_items_bm25_counts_write() returns trigger language plpgsql as $$
begin
  if octet_length(new.text) > search_items_bm25_min_bytes() then
    insert into search_items_bm25_counts (kind, id, chunks, lens, stamp)
    select new.kind, new.id, t.vecs, t.lens, search_items_bm25_fingerprint(search_items_bm25_config())
      from search_items_bm25_chunks(new.text) t
    on conflict (kind, id) do update
       set chunks = excluded.chunks, lens = excluded.lens, stamp = excluded.stamp;
  else
    delete from search_items_bm25_counts where kind = new.kind and id = new.id;
  end if;
  return null;
end $$;
create trigger search_items_bm25_counts_insert after insert on search_items
  for each row when (octet_length(new.text) > search_items_bm25_min_bytes())
  execute function search_items_bm25_counts_write();
create trigger search_items_bm25_counts_update after update of text on search_items
  for each row when (new.text is distinct from old.text)
  execute function search_items_bm25_counts_write();

-- One row, in search_items_fill's shape (20261201082431): the key the fill passed last, whether it
-- has finished, whether it rewrites current counts too (force), and when it finished. It is
-- inserted after the triggers, under their lock, so a row written before them is one the probe
-- sees: a database holding no search item records the fill done here and never runs a pass.
create table search_items_bm25_fill (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null default false,
  force boolean not null default false,
  completed_at timestamptz
);
insert into search_items_bm25_fill (done, completed_at)
select not held.items, case when not held.items then now() end
  from (select exists (select from search_items) as items) held;
