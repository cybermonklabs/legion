select set_config('dispatch.migration_file', 'another.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191002_refuse_wrong_marker.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
