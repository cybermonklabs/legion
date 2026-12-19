create function hidden_graph_writer() returns void language plpgsql as $$
begin
  perform graph_tx_open('{"kind":"service","service":"hidden"}', '{}'::text[], '{}'::text[], '{person}'::text[], '{hidden}'::text[]);
  insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event) values ('person','hidden','person','project','live',now(),'{}',0);
end $$;
do $$ begin if exists (select from graph_nodes where id='row-not-on-empty-database') then perform hidden_graph_writer(); end if; end $$;
