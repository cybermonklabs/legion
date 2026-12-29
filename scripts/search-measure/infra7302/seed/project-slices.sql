-- Prints, for each kind of vector, how many projects hold copies of it, and in how many of those a
-- search by the head's vector arms reads the project's copies exactly, or walks their graph since
-- they are more than the kind's bound. :source names the table counted: meaning_vectors, or
-- embeddings, whose vectors a fill would copy, where the copies are not filled.
\set ON_ERROR_STOP on
\pset footer off
set statement_timeout = 0;
-- Each bound is that kind's ExactBound in store/meaning_graph_kinds.go. The first three kinds'
-- graphs have a predicate, and for them a slice of the bound's own size is already walked
-- (meaningSliceExact in store/meaning_vectors_residency.go).
with kinds(place, kind, bound, most_exact) as (
  values (1, 'issue', 5100, 5099), (2, 'ask_part', 6590, 6589), (3, 'message_block', 11669, 11668),
         (4, 'document_block', 10000, 10000), (5, 'comment_block', 10000, 10000)
), slices as (
  select kind, project_key, count(*) as copies from :"source"
   where embedding is not null and model is not null and project_key is not null group by 1, 2
)
select k.kind, k.bound as "exact bound", (select count(*) from projects) as projects,
       count(s.copies) as "with copies",
       count(*) filter (where s.copies <= k.most_exact) as "read exactly",
       count(*) filter (where s.copies > k.most_exact) as "above the bound",
       coalesce(max(s.copies), 0) as "largest", coalesce(sum(s.copies), 0) as copies
  from kinds k left join slices s using (kind)
 group by k.place, k.kind, k.bound order by k.place;
