select set_config('dispatch.migration_file', '20261211191000_direct.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191000_direct.up.sql"}', '{d}'::text[], '{exclusive}'::text[], '{block}'::text[], '{d#x#y}'::text[]);
select graph_tx_append_tuples('{block}'::text[], '{d#x#y}'::text[], '{text}'::text[], '{value}'::text[], '{hello}'::text[], '{true}'::boolean[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
