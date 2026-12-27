-- squawk-ignore renaming-object
alter index if exists public.graph_tuples_current_in rename to graph_tuples_current_in_legacy;
-- squawk-ignore renaming-object
alter index public.graph_tuples_current_in_authored rename to graph_tuples_current_in;
