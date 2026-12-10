select set_config('dispatch.migration_file', '20261211191005_refuse_nonliteral.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191005_refuse_nonliteral.up.sql"}', '{}'::text[], '{}'::text[], '{person}'::text[], array(select id from graph_nodes));
select graph_tx_seal();
set constraints graph_transactions_close immediate;
