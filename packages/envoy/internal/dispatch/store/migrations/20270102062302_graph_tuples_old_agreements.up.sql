-- replaces: 20270102062302_graph_tuples_old_agreements.up.sql sha256:459ed0914f5c6cc207aeb32424e07e12abd02a6eebdb6174fa7f971915fe71cb
-- Emptied before it ran in production. A database that ran the first text has no links kept_by and no values kept_text_sum:
--   select exists (select from public.graph_tuples where kind in ('kept_by', 'kept_text_sum'));
-- The second try of this deletion follows under INFRA-10514, in new files.
select 1;
