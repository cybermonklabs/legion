select set_config('dispatch.migration_file', '20261211191055_refuse_function_exception.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191055_refuse_function_exception.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
create function accounting_exception() returns void language plpgsql as $$
begin perform 1; exception when others then perform 2; end $$;
select graph_tx_seal();
set constraints graph_transactions_close immediate;
