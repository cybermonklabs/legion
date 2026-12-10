select set_config('dispatch.migration_file', '20261211191009_refuse_copied_ask.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191009_refuse_copied_ask.up.sql"}', '{}'::text[], '{}'::text[], '{person}'::text[], '{p}'::text[]);
select graph_tx_append_tuples('{person}'::text[], '{p}'::text[], '{copied_from}'::text[], '{ask}'::text[], '{q}'::text[], '{true}'::boolean[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
