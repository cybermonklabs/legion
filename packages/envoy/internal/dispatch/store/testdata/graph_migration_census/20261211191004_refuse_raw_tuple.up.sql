select set_config('dispatch.migration_file', '20261211191004_refuse_raw_tuple.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191004_refuse_raw_tuple.up.sql"}', '{}'::text[], '{}'::text[], '{person}'::text[], '{p}'::text[]);
insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('person','p','x','value','x',now(),'{}',0);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
