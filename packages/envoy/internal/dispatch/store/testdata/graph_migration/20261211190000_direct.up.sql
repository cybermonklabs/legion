select set_config('dispatch.migration_file', '20261211190000_direct.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:20261211190000_direct.up.sql","summary":"direct fixture"}'::jsonb, '{graph-probe}'::text[], '{exclusive}'::text[], '{artifact,block}'::text[], '{graph-probe,graph-probe#x#y}'::text[]);
select graph_tx_lock_nodes('{block,block}'::text[], '{graph-probe#lazy,graph-probe#lazy}'::text[]);
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values ('artifact', 'graph-probe', 'document', 'project', 'live', '{}', now(), '{"kind":"system","id":"graph-probe"}', 0);
select graph_tx_append_tuples('{artifact,block}'::text[], '{graph-probe,graph-probe#lazy}'::text[], '{title,text}'::text[], '{value,value}'::text[], '{probe,hello}'::text[], '{true,true}'::boolean[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
