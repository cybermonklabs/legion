select set_config('dispatch.migration_file', '20261211191064_refuse_plpgsql_transaction_controls.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191064_refuse_plpgsql_transaction_controls.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
do $$ begin commit; rollback; end $$;
select graph_tx_seal();
set constraints graph_transactions_close immediate;
