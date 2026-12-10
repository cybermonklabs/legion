select set_config('dispatch.migration_file', '20261211191007_refuse_seal.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191007_refuse_seal.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select 1;
set constraints graph_transactions_close immediate;
