-- owner: search
-- 20261205191306_search_items_bm25.up.sql — the projection of search_items that option O3 of
-- dispatch://INFRA-7302's S1 ranks the keyword list by (branch legion/INFRA-7302-ranking, a
-- measurement branch never merged into the issue's branch): BM25 through pg_textsearch, with
-- statistics of each project over that project's rows that are not author-only.
--
-- The canonical table keeps its global (kind, id) key and its nullable project_key
-- (20261201082431); this projection beside it is partitioned by project, as the architect accepted
-- for the measurement (dispatch://INFRA-7302/comment/1d631095-25e5-4209-9b1e-b8f9407f48e5).
-- pg_textsearch keeps the statistics of an index local to each partition (README v1.3.1,
-- "Partitioned Tables"), so each project's partition is the corpus of its own rows' scores.
--
-- search_items_bm25. One row for each row of search_items that has a project, keyed by the same
-- (kind, id) and its project_key, the partition key:
--
--   counted  whether the item's node is not reserved for its author (graph_nodes.visibility =
--            'author', read through graph_nodes_author_only), the predicate the term statistics
--            count an item by (store's countSearchItemsQuery). The bm25 index holds only the rows
--            it is true of.
--   content  the row's whole text (search_items.text), the per-item source text every writer reads
--            (store's searchItemSources), which pg_textsearch tokenizes with the configuration
--            every search column is built with, 'english'. pg_textsearch tokenizes a long text in
--            chunks and merges their term frequencies (README v1.3.1, "Large Documents and Chunked
--            Tokenization"), so no text is cut here.
--
-- A row of no project is not projected: a list partition of no default holds no null key, and
-- no default partition is made, since it would pool unrelated projects' statistics. The list
-- scores such a row, and every row the projection does not count, by O2's term saturation.
--
-- Partitions. One for each project, named search_items_bm25_<md5 of its key> and made by
-- search_items_bm25_partition: here for every project and every project search_items names, and
-- by the search table's writers (store's writeSearchItemsBM25) for each project of a batch that
-- has none yet, under the lock every writer of search_items takes, after the person's commit.
--
-- The bm25 index search_items_bm25_content is made on the partitioned parent, partial where
-- counted, after the rows: Postgres makes its child on each partition, and on each partition made
-- later, so each project has its own partial index and its own statistics. A row whose counted
-- turns false leaves the partial predicate, and pg_textsearch keeps it in the partition's corpus
-- statistics until a vacuum of the partition: the measured defect of this option, which nothing
-- here hides.
create extension if not exists pg_textsearch;

create table search_items_bm25 (
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  id text not null,
  project_key text not null,
  counted boolean not null,
  content text not null,
  primary key (kind, id, project_key)
) partition by list (project_key);

create function search_items_bm25_partition(project text) returns void
language plpgsql strict as $partition$
declare
  partition_name text := 'search_items_bm25_' || md5(project);
begin
  if to_regclass(format('public.%I', partition_name)) is null then
    execute format('create table public.%I partition of public.search_items_bm25 for values in (%L)',
                   partition_name, project);
  end if;
end
$partition$;

select search_items_bm25_partition(p.project_key)
  from (select key as project_key from projects
        union
        select project_key from search_items where project_key is not null) p;

insert into search_items_bm25 (kind, id, project_key, counted, content)
select s.kind, s.id, s.project_key,
       not exists (select from graph_nodes g
                    where g.kind = s.node_kind and g.id = s.node_id and g.visibility = 'author'),
       s.text
  from search_items s
 where s.project_key is not null;

create index search_items_bm25_content on search_items_bm25 using bm25 (content)
  with (text_config = 'english') where counted;
