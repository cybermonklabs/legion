select set_config('dispatch.migration_file', '20261211191049_refuse_missing_open.up.sql', true);
update graph_nodes set state='gone' where kind='person' and id='p';
select graph_tx_seal();
set constraints graph_transactions_close immediate;
