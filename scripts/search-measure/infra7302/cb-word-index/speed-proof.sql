-- What only a vector arm finds, for cb-word-index's speed rounds: a text no item holds a word of,
-- and a comment and a document of the largest project, each with a window whose copy is in the
-- project's partition with the bits its kind's graph holds. The Go measurement (speedProof) gives
-- the text each window's vector in turn. It runs once the graphs are built, since the first build
-- marks the repeated windows, which have no bits.
\set ON_ERROR_STOP on
set statement_timeout = 0;
\set text zqxvarnishkeelzq
select count(*) = 0 as unheld from search_items where search @@ websearch_to_tsquery('english', :'text') \gset
\if :unheld
\else
do $$ begin raise exception 'an item holds the text that no item is to hold'; end $$;
\endif
create temp table windows as
  select v.kind, v.id, v.owner_id
    from meaning_vectors v join embeddings e on e.kind = v.kind and e.id = v.id
   where v.project_key = (select project_key from issues group by 1 order by count(*) desc, 1 limit 1)
     and (v.document_bits is not null or v.comment_bits is not null)
     and e.embedded_hash = e.content_hash and e.model = v.model;
select jsonb_pretty(jsonb_build_object('text', :'text', 'items', jsonb_agg(jsonb_build_object(
         'kind', case kind when 'comment_block' then 'comment' else 'document' end,
         'id', owner_id, 'window_kind', kind, 'window_id', id) order by kind)))
  from (select distinct on (kind) kind, id, owner_id from windows order by kind, md5(id)) chosen;
