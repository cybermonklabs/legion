create view graph_tuple_route as select * from graph_tuples;
do $$ begin if false then insert into graph_tuple_route (from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('person','p','x','value','x',now(),'{}',0); end if; end $$;
