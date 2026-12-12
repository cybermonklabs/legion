select set_config('dispatch.migration_file', '20261211191014_refuse_false_marker.up.sql', false);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191014_refuse_false_marker.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
