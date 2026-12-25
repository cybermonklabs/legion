select set_config('dispatch.migration_file', '20261217191038_refuse_artifact_empty.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261217191038_refuse_artifact_empty.up.sql"}', '{}'::text[], '{}'::text[], '{artifact}'::text[], '{d}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
