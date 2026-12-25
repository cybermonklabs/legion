update graph_transactions set tuples_inserted_floor = tuples_inserted_floor + 1 where false;
insert into graph_node_heads (kind, id) select 'person', 'never' where false;
delete from graph_commit_positions where false;
merge into graph_relation_heads h using (select 1 as n where false) s on false when matched then delete;
copy graph_tuples from stdin;
