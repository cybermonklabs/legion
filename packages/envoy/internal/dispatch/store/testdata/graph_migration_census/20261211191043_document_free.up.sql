select set_config('dispatch.migration_file', '20261211191043_document_free.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211191043_document_free.up.sql"}', '{}'::text[], '{}'::text[], '{supertag,attribute}'::text[], '{example-type,example-attribute}'::text[]);
select graph_tx_append_tuples('{attribute}'::text[], '{example-attribute}'::text[], '{title}'::text[], '{value}'::text[], '{attribute}'::text[], '{true}'::boolean[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
