-- An image rollback leaves this additive schema in place. Run the arrival down script first.
-- Run this script only after rolling back all processes and when the graph metadata can be discarded.
drop trigger graph_transactions_close on public.graph_transactions;
drop function public.graph_tx_close();
drop function public.graph_tx_seal();
drop function public.graph_tx_append_tuples(text[], text[], text[], text[], text[], boolean[]);
drop function public.graph_tx_lock_nodes(text[], text[]);
drop function public.graph_tx_open(jsonb, text[], text[], text[], text[]);
drop function public.graph_tx_migration_file();
drop table public.graph_transaction_events;
drop table public.graph_read_epochs;
drop table public.graph_legacy_arrivals;
drop table public.graph_horizon;
drop table public.graph_head_state;
drop table public.graph_value_heads;
drop table public.graph_relation_heads;
drop table public.graph_node_heads;
drop table public.graph_document_gates;
drop table public.graph_tuple_transactions;
drop table public.graph_commit_positions;
drop table public.graph_transactions;
