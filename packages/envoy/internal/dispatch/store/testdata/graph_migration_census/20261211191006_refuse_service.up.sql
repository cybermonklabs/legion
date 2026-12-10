select set_config('dispatch.migration_file', '20261211191006_refuse_service.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:another.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
