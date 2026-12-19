drop function public.graph_tx_open(jsonb, text[], text[], text[], text[]);
alter function public.graph_tx_lock_nodes(text[], text[]) volatile;
alter function public.graph_tx_append_tuples(text[], text[], text[], text[], text[], boolean[]) rename to another_append;
alter function public.graph_tx_seal() set schema elsewhere;
alter function public.graph_tx_close() owner to accounting_reader;
alter function public.graph_tx_migration_file() stable;
