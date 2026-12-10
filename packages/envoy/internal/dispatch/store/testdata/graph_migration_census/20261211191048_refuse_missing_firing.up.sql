select set_config('dispatch.migration_file', '20261211191048_refuse_missing_firing.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191048_refuse_missing_firing.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select graph_tx_seal();
select 1;
