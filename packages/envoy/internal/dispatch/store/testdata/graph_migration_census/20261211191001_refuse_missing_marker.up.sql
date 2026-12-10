select graph_tx_open('{"kind":"migration","service":"migration:20261211191001_refuse_missing_marker.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
