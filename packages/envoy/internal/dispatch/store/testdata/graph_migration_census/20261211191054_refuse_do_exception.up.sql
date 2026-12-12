select set_config('dispatch.migration_file', '20261211191054_refuse_do_exception.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191054_refuse_do_exception.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
do $$ begin perform 1; exception when others then perform 2; end $$;
select graph_tx_seal();
set constraints graph_transactions_close immediate;
