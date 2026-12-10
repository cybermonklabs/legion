select set_config('dispatch.migration_file', '20261211191042_refuse_last_hash.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191042_refuse_last_hash.up.sql"}', '{d#x}'::text[], '{shared}'::text[], '{block}'::text[], '{d#x#y}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
