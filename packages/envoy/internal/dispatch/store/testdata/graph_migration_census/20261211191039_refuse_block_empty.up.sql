select set_config('dispatch.migration_file', '20261211191039_refuse_block_empty.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191039_refuse_block_empty.up.sql"}', '{}'::text[], '{}'::text[], '{block}'::text[], '{d#b}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
