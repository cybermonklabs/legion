select set_config('dispatch.migration_file', '20261211190002_document_free.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211190002_document_free.up.sql"}'::jsonb, '{}'::text[], '{}'::text[], '{supertag,attribute}'::text[], '{graph-probe-type,graph-probe-value}'::text[]);
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values ('supertag', 'graph-probe-type', 'supertag', 'project', 'live', '{}', now(), '{"kind":"system","id":"graph-probe"}', 0), ('attribute', 'graph-probe-value', 'attribute', 'project', 'live', '{}', now(), '{"kind":"system","id":"graph-probe"}', 0);
select graph_tx_append_tuples('{supertag,attribute}'::text[], '{graph-probe-type,graph-probe-value}'::text[], '{title,title}'::text[], '{value,value}'::text[], '{type,value}'::text[], '{true,true}'::boolean[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
