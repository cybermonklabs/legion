select set_config('dispatch.migration_file', '20261211191040_refuse_artifact_wrong.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191040_refuse_artifact_wrong.up.sql"}', '{wrong}'::text[], '{shared}'::text[], '{artifact}'::text[], '{d}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
