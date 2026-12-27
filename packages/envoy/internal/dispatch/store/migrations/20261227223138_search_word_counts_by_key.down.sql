alter function public.search_word_counts_add(text[], tsvector[], integer[])
  reset enable_seqscan
  reset enable_hashjoin
  reset enable_mergejoin
  reset enable_material;
delete from public.schema_migrations where version = 20261227223138;
