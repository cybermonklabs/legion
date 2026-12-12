select set_config('dispatch.migration_file', '20261211191008_refuse_after_firing.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191008_refuse_after_firing.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
select 1;
