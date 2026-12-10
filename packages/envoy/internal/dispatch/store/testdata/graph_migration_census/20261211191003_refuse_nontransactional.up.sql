-- pgmigrate:non-transactional
select set_config('dispatch.migration_file', '20261211191003_refuse_nontransactional.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191003_refuse_nontransactional.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
