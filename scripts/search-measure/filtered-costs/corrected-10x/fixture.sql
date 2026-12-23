-- The synthetic database of scratch runs S1 to S5 (INFRA-7302): Part II's meaning_vectors with its
-- 1-bit code columns, the owner tables and search_items the document and comment arms and the
-- count pass read, and the generator functions driver.py calls. Run once per database with psql:
--   select fixture_owners();                 one session; each step answers a notice with its time
--   select fixture_windows(k, n);            n sessions at once, k = 0 .. n-1
--   select fixture_finish();                 one session: keys, indexes, filter values
-- and driver.py builds the pass's indexes and INFRA's two bit graphs. Every value is synthetic, so
-- no recall here counts.
--
-- INFRA is the measured slice: section 2's largest. LINUX, BET, OSSV, VLX and REST hold every other
-- project's windows, so a search of every project reads section 2.1's every-project totals: their
-- owners take each filter value on as many windows as that total leaves after INFRA's.
--
-- psql variables: scale, project, issues, issues_other, documents, documents_other, nondocs_other,
-- comments, comments_other, doc_windows_max, doc_windows_extra_pct, comment_windows_max,
-- comment_windows_extra_pct, other_doc_windows_max, other_comment_windows_max,
-- other_comment_windows_extra_pct, comment_body_bytes, text_chars, with_vectors (true|false),
-- deleted_permille.
\set ON_ERROR_STOP on
set client_min_messages = warning;
create extension if not exists vector;
create extension if not exists pg_prewarm;

create table fixture_params (
  scale text not null, project text not null, model text not null,
  issues int not null, issues_other int not null,
  documents int not null, documents_other int not null, nondocs_other int not null,
  comments int not null, comments_other int not null,
  doc_windows_max int not null, doc_windows_extra_pct int not null,
  comment_windows_max int not null, comment_windows_extra_pct int not null,
  other_doc_windows_max int not null, other_comment_windows_max int not null, other_comment_windows_extra_pct int not null,
  comment_body_bytes int not null, text_chars int not null, with_vectors boolean not null, deleted_permille int not null,
  base_time timestamptz not null);
insert into fixture_params values (:'scale', :'project', 'm-1', :issues, :issues_other,
  :documents, :documents_other, :nondocs_other, :comments, :comments_other,
  :doc_windows_max, :doc_windows_extra_pct, :comment_windows_max, :comment_windows_extra_pct,
  :other_doc_windows_max, :other_comment_windows_max, :other_comment_windows_extra_pct,
  :comment_body_bytes, :text_chars, :with_vectors, :deleted_permille, '2026-12-22T12:00:00Z');

-- Every other project's windows of each kind in section 2's slices (prefilter-numbers.md, "Documents,
-- the largest five slices and every project"; "Comments at one time"), REST the remainder of every
-- project's 4,655,474 and 2,264,005.
create table fixture_shape (project text primary key, doc_weight bigint not null, comment_weight bigint not null);
insert into fixture_shape values ('LINUX', 1202798, 471990), ('BET', 673572, 336088), ('OSSV', 577628, 244318),
  ('VLX', 33334, 48624), ('REST', 70758, 90800);
-- Section 2.1's every-project rows for each filter at 1x.
create table fixture_targets (kind text, filter text, share text, every_project bigint, primary key (kind, filter, share));
insert into fixture_targets values
  ('document', 'status', '1%', 52369), ('document', 'status', '5%', 104904), ('document', 'status', '20%', 1081843),
  ('document', 'author', '1%', 46646), ('document', 'author', '5%', 286689), ('document', 'author', '20%', 286689),
  ('document', 'written', '1%', 47779), ('document', 'written', '5%', 235279), ('document', 'written', '20%', 933853),
  ('comment', 'status', '1%', 18663), ('comment', 'status', '5%', 81671), ('comment', 'status', '20%', 385366),
  ('comment', 'author', '1%', 16575), ('comment', 'author', '5%', 16575), ('comment', 'author', '20%', 16575),
  ('comment', 'written', '1%', 23944), ('comment', 'written', '5%', 113734), ('comment', 'written', '20%', 453900);

-- A deterministic hash in [0, 2^31): every assignment below reads it, so a database built twice
-- holds the same owners, windows and filter values.
create function fixture_hash(p_salt int, p_n bigint) returns int language sql immutable parallel safe
  as $$ select hashint8(p_n * 1000003 + p_salt) & 2147483647 $$;

-- Text of n characters that pglz cannot shrink by a quarter, so it stays as long as the
-- production text it stands for: md5 digests of the key, one after another.
create function fixture_text(p_key text, p_chars int) returns text language sql immutable parallel safe
  as $$ select left(string_agg(md5(p_key || ':' || k), '' order by k), p_chars) from generate_series(1, (p_chars + 31) / 32) k $$;

-- The owner tables, with the columns the arms read (#9339 meaningVectorDocumentReads,
-- meaningVectorCommentReads, meaningVectorDocumentLive, meaningVectorCommentLive) and the indexes
-- production has on them (migrations 0001, 0009, 0040, document_search, graph_store,
-- artifact_deletions). No foreign key: no measured read uses one.
create table projects (key text primary key, name text not null, created_at timestamptz not null default now());
create table issues (
  key text primary key, project_key text not null, number integer not null, title text not null,
  status text not null, labels text[] not null default '{}', created_by jsonb not null,
  created_at timestamptz not null, updated_at timestamptz not null, closed_at timestamptz,
  last_seq integer not null default 0, unique (project_key, number));
create table artifacts (
  id uuid primary key, issue_key text, project_key text not null, slug text not null, name text not null,
  kind text not null check (kind in ('doc', 'image', 'file')), is_primary boolean not null default false,
  created_by jsonb not null, created_at timestamptz not null, session_id text,
  ref_key text generated always as (coalesce(issue_key, project_key) || '/' || slug) stored);
create table document_search (artifact_id uuid primary key, number integer not null, created_at timestamptz not null, search tsvector not null);
create table artifact_deletions (artifact_id uuid primary key, deleted_at timestamptz, deleted_by jsonb, delete_count bigint not null default 0);
-- comments_one_owner (0009_project_artifacts.up.sql:45): a comment has an issue or a document, not both.
create table comments (
  id uuid primary key, issue_key text, artifact_id uuid, author jsonb not null, body text not null,
  anchor jsonb, created_at timestamptz not null, edited_at timestamptz, deleted_at timestamptz,
  constraint comments_one_owner check ((issue_key is null) <> (artifact_id is null)));
create table graph_nodes (
  kind text not null, id text not null, supertag text not null, visibility text not null, state text not null,
  attributes jsonb not null default '{}', made_at timestamptz not null, made_by jsonb not null,
  source_event bigint not null, primary key (kind, id));
-- search_items as migration 20261201082431 makes it: one row an item, its project, its issue (none
-- for a project document or a comment on one), its author and "the time searchRowFilters reads as
-- the item's written time", its node, name, text and vector. The count pass reads it through
-- project-led indexes (spec v33 round 3, G.1), which driver.py builds. No asks or messages: the
-- pass reads documents and comments, and other kinds only widen the indexes.
create table search_items (
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  id text not null, project_key text, issue_key text, author jsonb, written_at timestamptz not null,
  node_kind text not null, node_id text not null, name text not null default '', text text not null,
  search tsvector not null, primary key (kind, id));
-- The window source rows. embedding is vector, not vector(1536): the arms read it only as
-- `is not null`, so a one-value vector keeps the row's shape without production's TOAST. Its text
-- is a window's: itemblocks.WindowTextChars, 1,200 characters (d1c6e72b
-- itemblocks/windows.go:17), where text_chars says so.
create table embeddings (
  kind text not null, id text not null, project_key text, text_snapshot text not null,
  content_hash text not null, embedded_hash text, model text, embedding public.vector,
  covers text[] not null, embedded_at timestamptz, created_at timestamptz not null default now());

-- Part II's table (doc-comment note a.1): migration 20261212052520's columns, then text_repeat and
-- one bit(1024) per kind, null on every other row and on a repeat, kept in the row (storage main).
-- Part II makes the bits a stored generated column; here the generator writes them by the same
-- rule, the signs of the vector's first 1,024 values, since only INFRA's rows at 1x carry a full
-- vector (S5 reads them). A stored generated column and a plain one are read alike.
create table meaning_vectors (
  project_key text not null, kind text not null, id text not null, owner_id text not null,
  author_kind text, model text not null,
  embedding public.halfvec(1536),
  embedding_prefix public.halfvec(1024),
  text_repeat boolean not null default false,
  document_bits bit(1024) storage main,
  comment_bits bit(1024) storage main
) partition by list (project_key);
select format('create table %I partition of meaning_vectors for values in (%L)', 'meaning_vectors_p_' || lower(k), k)
  from (select project from fixture_params union all select project from fixture_shape) p(k) \gexec
create table meaning_vectors_default partition of meaning_vectors default;

-- The owners each window belongs to, for the generator only: no measured statement reads these.
create table fixture_docs (
  seq bigint primary key, project text not null, n int not null, id uuid not null, issue_no int not null,
  asker boolean not null, windows int not null, author text, written timestamptz);
create table fixture_comments (
  seq bigint primary key, project text not null, n int not null, id uuid not null, issue_no int,
  asker boolean not null, windows int not null, author text, created_at timestamptz, edited_at timestamptz, artifact_id uuid);
create table fixture_counts (project text primary key, documents int, comments int, doc_issues int, comment_issues int,
  doc_seq0 bigint, comment_seq0 bigint);
create table fixture_cutoffs (kind text, share text, at timestamptz, primary key (kind, share));
create table fixture_other_targets (kind text, filter text, share text, infra bigint, others bigint, primary key (kind, filter, share));

-- Three centres, and the queries: 30 random vectors (uncorrelated cells, S5) and 30 noisy copies
-- of the centres (the correlated cells). The asker's windows are noisy copies of the same centres.
select setseed(0.25);
create table fixture_centers as
  select k, (select array_agg((random() - 0.5)::real) from generate_series(1, 1536 + 0 * k)) as v
    from generate_series(0, 2) k;
create table fixture_queries (qset text not null, n int not null, vec public.halfvec(1536) not null, bits bit(1024), primary key (qset, n));
select setseed(0.5);
insert into fixture_queries (qset, n, vec)
  select 'random', n, (select array_agg((random() - 0.5)::real) from generate_series(1, 1536 + 0 * n))::public.halfvec(1536)
    from generate_series(1, 30) n;
insert into fixture_queries (qset, n, vec)
  select 'center', n, (select array_agg((c.x + 0.3 * (random() - 0.5))::real order by c.i)
                         from unnest(f.v) with ordinality c(x, i) where c.i > 0 * n)::public.halfvec(1536)
    from generate_series(1, 30) n join fixture_centers f on f.k = (n - 1) % 3;
update fixture_queries set bits = public.binary_quantize(public.subvector(vec, 1, 1024))::bit(1024);

-- The filter values each INFRA cell binds: status, author and written time at 1%, 5% and 20% of the
-- slice's windows, and the correlated set (the asker as author, written in the last day).
create table fixture_filters (
  kind text not null, filter text not null, share text not null,
  status_filter text not null default '', author_filter text not null default '', updated_since timestamptz,
  primary key (kind, filter, share));

create function fixture_owners() returns void language plpgsql as $f$
declare
  p fixture_params;
  doc_mult float8;
  comment_mult float8;
  t timestamptz := clock_timestamp();
begin
  select * into p from fixture_params;
  -- driver.py adds the deleted owners on top of the live counts a scale names; targets scale by the live ones.
  -- bigint: at 10x, 4,219,306 comments times 980 is 4,134,919,880, past int's 2,147,483,647.
  doc_mult := p.documents::bigint * (1000 - p.deleted_permille) / 1000.0 / 52815.0;
  comment_mult := p.comments::bigint * (1000 - p.deleted_permille) / 1000.0 / 413492.0;
  insert into projects (key, name) select project, project from fixture_params union all select project, project from fixture_shape;

  -- Each other project's documents, comments and issues, by its weight; half of the other issues
  -- hold their documents and half their comments, so each kind's status shares can be set apart.
  insert into fixture_counts (project, documents, comments, doc_issues, comment_issues, doc_seq0, comment_seq0)
  select s.project, s.d_hi - s.d_lo, s.c_hi - s.c_lo,
         greatest(1, round(p.issues_other / 2.0 * s.doc_weight / s.d_total)::int),
         greatest(1, round(p.issues_other / 2.0 * s.comment_weight / s.c_total)::int),
         p.documents + s.d_lo, p.comments + s.c_lo
    from (select f.*, sum(f.doc_weight) over () as d_total, sum(f.comment_weight) over () as c_total,
                 round(p.documents_other * (sum(f.doc_weight) over (order by f.project) - f.doc_weight)::numeric / sum(f.doc_weight) over ())::int as d_lo,
                 round(p.documents_other * (sum(f.doc_weight) over (order by f.project))::numeric / sum(f.doc_weight) over ())::int as d_hi,
                 round(p.comments_other * (sum(f.comment_weight) over (order by f.project) - f.comment_weight)::numeric / sum(f.comment_weight) over ())::int as c_lo,
                 round(p.comments_other * (sum(f.comment_weight) over (order by f.project))::numeric / sum(f.comment_weight) over ())::int as c_hi
            from fixture_shape f) s;

  -- INFRA's documents: authors at 1%, 5% and 20% of them and the asker at 1%, by the rank of a
  -- hash; the asker's written in the last day, every other one over 30 days.
  insert into fixture_docs (seq, project, n, id, issue_no, asker, windows, author, written)
  select s.n, p.project, s.n, md5(p.project || ':doc:' || s.n)::uuid, 1 + fixture_hash(6, s.n) % p.issues,
         s.f >= 0.26 and s.f < 0.27,
         1 + fixture_hash(3, s.n) % p.doc_windows_max + (fixture_hash(4, s.n) % 100 < p.doc_windows_extra_pct)::int,
         case when s.f < 0.01 then 'author-1pct' when s.f < 0.06 then 'author-5pct' when s.f < 0.26 then 'author-20pct'
              when s.f < 0.27 then 'asker' else 'author-' || s.n % 500 end,
         p.base_time - (case when s.f >= 0.26 and s.f < 0.27 then fixture_hash(8, s.n) % 1440
                             else fixture_hash(8, s.n) % 43200 end) * interval '1 minute'
    from (select g.n, (row_number() over (order by fixture_hash(5, g.n), g.n) - 1)::float8 / count(*) over () as f
            from generate_series(1, p.documents) g(n)) s;
  insert into fixture_docs (seq, project, n, id, issue_no, asker, windows)
  select c.doc_seq0 + g.n, c.project, g.n, md5(c.project || ':doc:' || g.n)::uuid, 1 + fixture_hash(7, c.doc_seq0 + g.n) % c.doc_issues,
         false, 1 + fixture_hash(3, c.doc_seq0 + g.n) % p.other_doc_windows_max
    from fixture_counts c cross join lateral generate_series(1, c.documents) g(n);

  -- INFRA's comments, as its documents. Production holds 1,356 comments of no issue in 922,612
  -- (prefilter-numbers.md:46, from q10.sql), so 0.15% sit on a document and have no issue.
  insert into fixture_comments (seq, project, n, id, issue_no, asker, windows, author, created_at, edited_at, artifact_id)
  select s.n, p.project, s.n, md5(p.project || ':comment:' || s.n)::uuid,
         case when not s.on_doc then 1 + fixture_hash(13, s.n) % p.issues end,
         s.f >= 0.26 and s.f < 0.27,
         1 + fixture_hash(10, s.n) % p.comment_windows_max + (fixture_hash(11, s.n) % 100 < p.comment_windows_extra_pct)::int,
         case when s.f < 0.01 then 'author-1pct' when s.f < 0.06 then 'author-5pct' when s.f < 0.26 then 'author-20pct'
              when s.f < 0.27 then 'asker' else 'author-' || s.n % 500 end,
         t.created_at,
         case when not (s.f >= 0.26 and s.f < 0.27) and fixture_hash(16, s.n) % 10 = 0
              then least(p.base_time, t.created_at + (fixture_hash(17, s.n) % 4320) * interval '1 minute') end,
         case when s.on_doc then md5(p.project || ':doc:' || (1 + fixture_hash(15, s.n) % p.documents))::uuid end
    from (select g.n, (row_number() over (order by fixture_hash(12, g.n), g.n) - 1)::float8 / count(*) over () as f,
                 fixture_hash(14, g.n) % 10000 < 15 as on_doc
            from generate_series(1, p.comments) g(n)) s
    cross join lateral (select p.base_time - (case when s.f >= 0.26 and s.f < 0.27 then fixture_hash(18, s.n) % 1440
                                                   else fixture_hash(18, s.n) % 43200 end) * interval '1 minute' as created_at) t;
  insert into fixture_comments (seq, project, n, id, issue_no, asker, windows)
  select c.comment_seq0 + g.n, c.project, g.n, md5(c.project || ':comment:' || g.n)::uuid,
         c.doc_issues + 1 + fixture_hash(19, c.comment_seq0 + g.n) % c.comment_issues, false,
         1 + fixture_hash(10, c.comment_seq0 + g.n) % p.other_comment_windows_max
           + (fixture_hash(11, c.comment_seq0 + g.n) % 100 < p.other_comment_windows_extra_pct)::int
    from fixture_counts c cross join lateral generate_series(1, c.comments) g(n);
  -- deleted_permille of the documents and comments of every project are deleted: their owner and
  -- search_items rows stay, with the deletion marked, and they have no window (windows = 0 marks
  -- them below), so the item read reads rows it does not count and no share counts them.
  update fixture_docs set windows = 0 where fixture_hash(40, seq) % 1000 < p.deleted_permille;
  update fixture_comments set windows = 0 where fixture_hash(41, seq) % 1000 < p.deleted_permille;
  raise notice 's-costs step|owners: documents and comments|%', round(extract(epoch from clock_timestamp() - t)::numeric, 3);
  t := clock_timestamp();

  -- INFRA's issues take 'retro', 'testing' and 'in_progress' at 1%, 5% and 20% of them by rank.
  insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at)
  select p.project || '-' || s.n, p.project, s.n, 'issue ' || s.n,
         case when s.f < 0.01 then 'retro' when s.f < 0.06 then 'testing' when s.f < 0.26 then 'in_progress'
              else (array['todo', 'backlog', 'done', 'triage', 'in_review'])[1 + s.n % 5] end,
         jsonb_build_object('id', 'author-' || s.n % 500, 'kind', 'person'),
         p.base_time - interval '60 days', p.base_time - (fixture_hash(1, s.n) % 43200) * interval '1 minute'
    from (select g.n, (row_number() over (order by fixture_hash(2, g.n), g.n) - 1)::float8 / count(*) over () as f
            from generate_series(1, p.issues) g(n)) s;

  -- INFRA's written cut-offs: the times above which 1%, 5% and 20% of its windows were written.
  insert into fixture_cutoffs (kind, share, at)
  select 'document', s.share, (select x.written from (select d.written, sum(d.windows) over (order by d.written desc, d.seq) as cum
                                                        from fixture_docs d where d.project = p.project) x
                                where x.cum >= s.frac * (select sum(windows) from fixture_docs where project = p.project)
                                order by x.cum limit 1)
    from (values ('1%', 0.01), ('5%', 0.05), ('20%', 0.20)) s(share, frac);
  insert into fixture_cutoffs (kind, share, at)
  select 'comment', s.share, (select x.w from (select coalesce(c.edited_at, c.created_at) as w,
                                                      sum(c.windows) over (order by coalesce(c.edited_at, c.created_at) desc, c.seq) as cum
                                                 from fixture_comments c where c.project = p.project) x
                               where x.cum >= s.frac * (select sum(windows) from fixture_comments where project = p.project)
                               order by x.cum limit 1)
    from (values ('1%', 0.01), ('5%', 0.05), ('20%', 0.20)) s(share, frac);

  -- What INFRA passes for each filter, and what every other project must pass to reach section
  -- 2.1's every-project rows at this scale: one pass over INFRA's owners, each window counted
  -- under every filter value it meets. A comment on a document has no issue, so no status.
  insert into fixture_other_targets (kind, filter, share, infra, others)
  select t.kind, t.filter, t.share, coalesce(i.windows, 0),
         greatest(0, round(t.every_project * case t.kind when 'document' then doc_mult else comment_mult end) - coalesce(i.windows, 0))
    from fixture_targets t
    left join (
      select w.kind, v.filter, v.share, sum(w.windows) as windows
        from (select 'document' as kind, d.windows, iss.status, d.author, d.written as at
                from fixture_docs d left join issues iss on iss.key = p.project || '-' || d.issue_no
               where d.project = p.project
              union all
              select 'comment', c.windows, iss.status, c.author, coalesce(c.edited_at, c.created_at)
                from fixture_comments c left join issues iss on iss.key = p.project || '-' || c.issue_no
               where c.project = p.project) w
        cross join (values ('1%', 'retro', 'author-1pct'), ('5%', 'testing', 'author-5pct'), ('20%', 'in_progress', 'author-20pct')) s(share, status, author)
        join fixture_cutoffs cut on cut.kind = w.kind and cut.share = s.share
        cross join lateral (values ('status', s.share, w.status = s.status), ('author', s.share, w.author = s.author),
                                   ('written', s.share, w.at >= cut.at)) v(filter, share, passes)
       where v.passes
       group by 1, 2, 3) i on i.kind = t.kind and i.filter = t.filter and i.share = t.share;
  raise notice 's-costs step|owners: INFRA issues, cut-offs and every-project targets|%', round(extract(epoch from clock_timestamp() - t)::numeric, 3);
  t := clock_timestamp();

  -- Every other project's authors and written times: owners in hash order take each value until
  -- their windows reach its target. Written targets nest (a time past the 1% cut-off passes 5%
  -- and 20% too), so each band holds what its share adds.
  update fixture_docs d set author = x.author, written = x.written
    from (select o.seq,
                 case when o.cum <= a.a1 then 'author-1pct' when o.cum <= a.a1 + a.a5 then 'author-5pct'
                      when o.cum <= a.a1 + a.a5 + a.a20 then 'author-20pct' else 'author-' || o.seq % 500 end as author,
                 case when o.cum2 <= a.w1 then c1.at + (p.base_time - c1.at) * (fixture_hash(30, o.seq) % 1000) / 1000.0
                      when o.cum2 <= a.w5 then c5.at + (c1.at - c5.at) * (fixture_hash(30, o.seq) % 1000) / 1000.0
                      when o.cum2 <= a.w20 then c20.at + (c5.at - c20.at) * (fixture_hash(30, o.seq) % 1000) / 1000.0
                      else p.base_time - interval '60 days' + (c20.at - (p.base_time - interval '60 days')) * (fixture_hash(30, o.seq) % 1000) / 1000.0 end as written
            from (select seq, sum(windows) over (order by fixture_hash(31, seq), seq) as cum,
                         sum(windows) over (order by fixture_hash(32, seq), seq) as cum2
                    from fixture_docs where project <> p.project) o
            cross join (select max(others) filter (where filter = 'author' and share = '1%') as a1,
                               max(others) filter (where filter = 'author' and share = '5%') as a5,
                               max(others) filter (where filter = 'author' and share = '20%') as a20,
                               max(others) filter (where filter = 'written' and share = '1%') as w1,
                               greatest(max(others) filter (where filter = 'written' and share = '1%'), max(others) filter (where filter = 'written' and share = '5%')) as w5,
                               greatest(max(others) filter (where filter = 'written' and share = '5%'), max(others) filter (where filter = 'written' and share = '20%')) as w20
                          from fixture_other_targets where kind = 'document') a
            cross join (select at from fixture_cutoffs where kind = 'document' and share = '1%') c1
            cross join (select at from fixture_cutoffs where kind = 'document' and share = '5%') c5
            cross join (select at from fixture_cutoffs where kind = 'document' and share = '20%') c20) x
   where d.seq = x.seq;
  update fixture_comments d set author = x.author, created_at = x.written
    from (select o.seq,
                 case when o.cum <= a.a1 then 'author-1pct' when o.cum <= a.a1 + a.a5 then 'author-5pct'
                      when o.cum <= a.a1 + a.a5 + a.a20 then 'author-20pct' else 'author-' || o.seq % 500 end as author,
                 case when o.cum2 <= a.w1 then c1.at + (p.base_time - c1.at) * (fixture_hash(30, o.seq) % 1000) / 1000.0
                      when o.cum2 <= a.w5 then c5.at + (c1.at - c5.at) * (fixture_hash(30, o.seq) % 1000) / 1000.0
                      when o.cum2 <= a.w20 then c20.at + (c5.at - c20.at) * (fixture_hash(30, o.seq) % 1000) / 1000.0
                      else p.base_time - interval '60 days' + (c20.at - (p.base_time - interval '60 days')) * (fixture_hash(30, o.seq) % 1000) / 1000.0 end as written
            from (select seq, sum(windows) over (order by fixture_hash(31, seq), seq) as cum,
                         sum(windows) over (order by fixture_hash(32, seq), seq) as cum2
                    from fixture_comments where project <> p.project) o
            cross join (select max(others) filter (where filter = 'author' and share = '1%') as a1,
                               max(others) filter (where filter = 'author' and share = '5%') as a5,
                               max(others) filter (where filter = 'author' and share = '20%') as a20,
                               max(others) filter (where filter = 'written' and share = '1%') as w1,
                               greatest(max(others) filter (where filter = 'written' and share = '1%'), max(others) filter (where filter = 'written' and share = '5%')) as w5,
                               greatest(max(others) filter (where filter = 'written' and share = '5%'), max(others) filter (where filter = 'written' and share = '20%')) as w20
                          from fixture_other_targets where kind = 'comment') a
            cross join (select at from fixture_cutoffs where kind = 'comment' and share = '1%') c1
            cross join (select at from fixture_cutoffs where kind = 'comment' and share = '5%') c5
            cross join (select at from fixture_cutoffs where kind = 'comment' and share = '20%') c20) x
   where d.seq = x.seq;
  raise notice 's-costs step|owners: other projects'' authors and written times|%', round(extract(epoch from clock_timestamp() - t)::numeric, 3);
  t := clock_timestamp();

  -- Every other project's issues: its document issues and its comment issues each take the status
  -- values, in hash order, until their documents' or comments' windows reach the targets. Each
  -- issue's windows come from one grouped read of each owner table, joined in.
  insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at)
  select i.project || '-' || i.number, i.project, i.number, 'issue ' || i.number,
         case when i.cum <= t.s1 then 'retro' when i.cum <= t.s1 + t.s5 then 'testing'
              when i.cum <= t.s1 + t.s5 + t.s20 then 'in_progress'
              else (array['todo', 'backlog', 'done', 'triage', 'in_review'])[1 + i.number % 5] end,
         jsonb_build_object('id', 'author-' || i.number % 500, 'kind', 'person'),
         p.base_time - interval '60 days', p.base_time - (fixture_hash(1, i.number) % 43200) * interval '1 minute'
    from (select x.project, x.number, x.kind,
                 sum(x.windows) over (partition by x.kind order by fixture_hash(33, x.number * 7 + length(x.project)), x.project, x.number) as cum
            from (select c.project, g.number, 'document' as kind, coalesce(dw.windows, 0) as windows
                    from fixture_counts c cross join lateral generate_series(1, c.doc_issues) g(number)
                    left join (select project, issue_no, sum(windows) as windows from fixture_docs
                                where project <> p.project group by project, issue_no) dw
                      on dw.project = c.project and dw.issue_no = g.number
                  union all
                  select c.project, g.number, 'comment', coalesce(cw.windows, 0)
                    from fixture_counts c cross join lateral generate_series(c.doc_issues + 1, c.doc_issues + c.comment_issues) g(number)
                    left join (select project, issue_no, sum(windows) as windows from fixture_comments
                                where project <> p.project group by project, issue_no) cw
                      on cw.project = c.project and cw.issue_no = g.number) x) i
    join (select kind, max(others) filter (where filter = 'status' and share = '1%') as s1,
                 max(others) filter (where filter = 'status' and share = '5%') as s5,
                 max(others) filter (where filter = 'status' and share = '20%') as s20
            from fixture_other_targets group by kind) t on t.kind = i.kind;
  raise notice 's-costs step|owners: other projects'' issues and their status (grouped read)|%', round(extract(epoch from clock_timestamp() - t)::numeric, 3);
  t := clock_timestamp();

  insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
  select d.id, d.project || '-' || d.issue_no, d.project, 'doc-' || d.n, 'Document ' || d.n, 'doc',
         jsonb_build_object('id', d.author, 'kind', 'person'), p.base_time - interval '60 days'
    from fixture_docs d;
  -- Images and files: production's artifacts hold 222,557 beside its 118,486 documents.
  insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
  select md5('REST:art:' || g.n)::uuid, 'REST-' || (1 + fixture_hash(7, g.n) % (select doc_issues from fixture_counts where project = 'REST')),
         'REST', 'art-' || g.n, 'Artifact ' || g.n, case when g.n % 2 = 0 then 'image' else 'file' end,
         jsonb_build_object('id', 'author-' || g.n % 500, 'kind', 'person'), p.base_time - interval '60 days'
    from generate_series(1, p.nondocs_other) g(n);
  insert into document_search (artifact_id, number, created_at, search)
  select d.id, 1, d.written, to_tsvector('simple', 'document ' || d.seq || ' ' || repeat('w ', 40)) from fixture_docs d;
  insert into comments (id, issue_key, artifact_id, author, body, created_at, edited_at, deleted_at)
  select c.id, c.project || '-' || c.issue_no, c.artifact_id, jsonb_build_object('id', c.author, 'kind', 'person'),
         repeat('c', p.comment_body_bytes), c.created_at, c.edited_at,
         case when c.windows = 0 then p.base_time - interval '2 days' end
    from fixture_comments c;
  insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
  select d.id, p.base_time - interval '2 days', jsonb_build_object('id', 'deleter', 'kind', 'person'), 1
    from fixture_docs d where d.windows = 0;

  -- One node per document and comment, as the store records them; no block has a node, so each
  -- covered block's visibility probe finds no row, which reads as visible.
  insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
  select 'artifact', a.ref_key, a.kind, 'project', 'live', a.created_at, a.created_by, 0 from artifacts a;
  insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
  select 'comment', c.id::text, 'comment', 'project', 'live', c.created_at, c.author, 0 from comments c;

  -- search_items' rows of the issues, documents and comments, as the fill writes them: a document's
  -- written time is its version's, a comment's its edit's or its creation's, and a comment's project
  -- is its issue's or its document's. Where text_chars is set, a document's text is long enough to
  -- sit out of line, as a whole document's markdown does [INFERENCE: its length not read].
  insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
  select 'issue', i.key, i.project_key, i.key, i.created_by, i.updated_at, 'issue', i.key, i.key || ' ' || i.title, i.title,
         to_tsvector('simple', i.title)
    from issues i;
  insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
  select 'document', a.id::text, a.project_key, a.issue_key, a.created_by, ds.created_at, 'artifact', a.ref_key, a.name || ' ' || a.slug,
         case when p.text_chars > 0 then fixture_text(a.id::text, 2100) else a.name end, to_tsvector('simple', a.name)
    from artifacts a join document_search ds on ds.artifact_id = a.id where a.kind = 'doc';
  insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
  select 'comment', c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author, coalesce(c.edited_at, c.created_at),
         'comment', c.id::text, '', case when p.text_chars > 0 then c.body else 'comment' end, to_tsvector('simple', 'comment')
    from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id;
  raise notice 's-costs step|owners: owner rows, nodes and search_items|%', round(extract(epoch from clock_timestamp() - t)::numeric, 3);
end
$f$;

-- One share of the windows: the owners whose seq is k modulo n, each owner's windows together, as
-- production keeps an item's windows. 0.38% of document windows and 0.09% of comment windows are
-- repeats (the waste count), so their bits are null and no graph holds them. INFRA's windows carry
-- a random full vector where with_vectors holds (the asker's near a centre) and its signs as bits;
-- every other window carries random bits alone.
create function fixture_windows(p_chunk int, p_chunks int) returns bigint language plpgsql as $f$
declare
  p fixture_params;
  made bigint;
  rows_now bigint;
begin
  select * into p from fixture_params;
  perform setseed(((p_chunk + 1) * 0.6180339887) - floor((p_chunk + 1) * 0.6180339887));
  insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat, document_bits)
  select d.project, 'document_block', w.id, d.id::text, 'person', p.model, g.vec, w.repeat,
         case when w.repeat then null
              when g.vec is not null then public.binary_quantize(public.subvector(g.vec, 1, 1024))::bit(1024)
              when d.asker
              then public.binary_quantize((select array_agg((c.x + 0.5 * (random() - 0.5))::real order by c.i)
                                             from fixture_centers f cross join unnest(f.v[1:1024]) with ordinality c(x, i)
                                            where f.k = fixture_hash(21, d.seq * 1000 + j) % 3 and c.i > 0 * j)::public.halfvec(1024))::bit(1024)
              else ('x' || md5(w.id || ':1') || md5(w.id || ':2') || md5(w.id || ':3') || md5(w.id || ':4')
                        || md5(w.id || ':5') || md5(w.id || ':6') || md5(w.id || ':7') || md5(w.id || ':8'))::bit(1024) end
    from (select * from fixture_docs where seq % p_chunks = p_chunk order by seq) d
    cross join generate_series(1, d.windows) j
    cross join lateral (select d.id::text || '#b' || j as id, fixture_hash(22, d.seq * 1000 + j) % 10000 < 38 as repeat) w
    cross join lateral (
      select case when not p.with_vectors or d.project <> p.project then null
                  when d.asker then (select array_agg((c.x + 0.5 * (random() - 0.5))::real order by c.i)
                                       from fixture_centers f cross join unnest(f.v) with ordinality c(x, i)
                                      where f.k = fixture_hash(21, d.seq * 1000 + j) % 3 and c.i > 0 * j)::public.halfvec(1536)
                  else (select array_agg((random() - 0.5)::real) from generate_series(1, 1536 + 0 * j))::public.halfvec(1536) end as vec) g;
  get diagnostics made = row_count;
  insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat, comment_bits)
  select c.project, 'comment_block', w.id, c.id::text, 'person', p.model, g.vec, w.repeat,
         case when w.repeat then null
              when g.vec is not null then public.binary_quantize(public.subvector(g.vec, 1, 1024))::bit(1024)
              when c.asker
              then public.binary_quantize((select array_agg((x.x + 0.5 * (random() - 0.5))::real order by x.i)
                                             from fixture_centers f cross join unnest(f.v[1:1024]) with ordinality x(x, i)
                                            where f.k = fixture_hash(23, c.seq * 100 + j) % 3 and x.i > 0 * j)::public.halfvec(1024))::bit(1024)
              else ('x' || md5(w.id || ':1') || md5(w.id || ':2') || md5(w.id || ':3') || md5(w.id || ':4')
                        || md5(w.id || ':5') || md5(w.id || ':6') || md5(w.id || ':7') || md5(w.id || ':8'))::bit(1024) end
    from (select * from fixture_comments where seq % p_chunks = p_chunk order by seq) c
    cross join generate_series(1, c.windows) j
    cross join lateral (select 'comment/' || c.id || '#b' || j as id, fixture_hash(24, c.seq * 100 + j) % 10000 < 9 as repeat) w
    cross join lateral (
      select case when not p.with_vectors or c.project <> p.project then null
                  when c.asker then (select array_agg((x.x + 0.5 * (random() - 0.5))::real order by x.i)
                                       from fixture_centers f cross join unnest(f.v) with ordinality x(x, i)
                                      where f.k = fixture_hash(23, c.seq * 100 + j) % 3 and x.i > 0 * j)::public.halfvec(1536)
                  else (select array_agg((random() - 0.5)::real) from generate_series(1, 1536 + 0 * j))::public.halfvec(1536) end as vec) g;
  get diagnostics rows_now = row_count;
  made := made + rows_now;

  insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, model, embedding, covers, embedded_at)
  select 'document_block', w.id, d.project, case when p.text_chars > 0 then fixture_text(w.id, p.text_chars) else 'window ' || j end,
         left(md5(w.id), 16), left(md5(w.id), 16), p.model, '[1]', array['b' || j, 'b' || (j + 1)], p.base_time - interval '30 days'
    from (select * from fixture_docs where seq % p_chunks = p_chunk order by seq) d cross join generate_series(1, d.windows) j
    cross join lateral (select d.id::text || '#b' || j as id) w;
  insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, model, embedding, covers, embedded_at)
  select 'comment_block', w.id, c.project, case when p.text_chars > 0 then fixture_text(w.id, p.text_chars) else 'window ' || j end,
         left(md5(w.id), 16), left(md5(w.id), 16), p.model, '[1]', array['b' || j, 'b' || (j + 1)], p.base_time - interval '30 days'
    from (select * from fixture_comments where seq % p_chunks = p_chunk order by seq) c cross join generate_series(1, c.windows) j
    cross join lateral (select 'comment/' || c.id || '#b' || j as id) w;
  return made;
end
$f$;

-- Keys and indexes after the load, then INFRA's filter values. The count pass's indexes are
-- driver.py's, built and timed after these.
create function fixture_finish() returns void language plpgsql as $f$
begin
  alter table meaning_vectors add primary key (project_key, kind, id);
  create index meaning_vectors_owner_idx on meaning_vectors (kind, owner_id);
  alter table embeddings add primary key (kind, id);
  create index artifacts_issue_key on artifacts (issue_key) where issue_key is not null;
  create index artifacts_id_text on artifacts ((id::text));
  create index comments_issue on comments (issue_key, created_at, id);
  create index comments_artifact_id on comments (artifact_id) where artifact_id is not null;
  create index comments_id_text on comments ((id::text));

  insert into fixture_filters (kind, filter, share, status_filter, author_filter, updated_since)
  select k.kind, f.filter, f.share,
         case f.filter when 'status' then f.status else '' end,
         case f.filter when 'author' then f.author when 'correlated' then 'asker' else '' end,
         case f.filter when 'correlated' then (select base_time from fixture_params) - interval '1 day'
                       when 'written' then (select at from fixture_cutoffs c where c.kind = k.kind and c.share = f.share) end
    from (values ('document'), ('comment')) k(kind)
    cross join (values ('status', '1%', 'retro', ''), ('status', '5%', 'testing', ''), ('status', '20%', 'in_progress', ''),
                       ('author', '1%', '', 'author-1pct'), ('author', '5%', '', 'author-5pct'), ('author', '20%', '', 'author-20pct'),
                       ('written', '1%', '', ''), ('written', '5%', '', ''), ('written', '20%', '', ''),
                       ('correlated', 'correlated', '', '')) f(filter, share, status, author);
end
$f$;
