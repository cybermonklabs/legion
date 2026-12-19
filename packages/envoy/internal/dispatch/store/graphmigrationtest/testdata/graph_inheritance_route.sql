create table graph_tuple_child () inherits (graph_tuples);
create table graph_tuple_adopted (like graph_tuples);
alter table graph_tuple_adopted inherit graph_tuples;
do $$ begin if false then
  insert into graph_tuple_child (from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('person','p','x','value','x',now(),'{}',0);
  insert into graph_tuple_adopted (from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('person','p','x','value','x',now(),'{}',0);
end if; end $$;
