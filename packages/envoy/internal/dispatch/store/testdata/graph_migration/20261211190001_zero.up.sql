select set_config('dispatch.migration_file', '20261211190001_zero.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211190001_zero.up.sql"}'::jsonb, '{absent-graph-probe}'::text[], '{shared}'::text[], '{artifact}'::text[], '{absent-graph-probe}'::text[]);
update graph_nodes set state = 'gone' where kind = 'artifact' and id = 'absent-graph-probe';
select graph_tx_seal();
set constraints graph_transactions_close immediate;
