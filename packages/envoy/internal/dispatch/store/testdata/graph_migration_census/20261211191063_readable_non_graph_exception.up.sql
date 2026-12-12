do $$ begin perform 1; exception when others then perform 2; end $$;
create function accounting_non_graph_exception() returns void language plpgsql as $$
begin perform 1; exception when others then perform 2; end $$;
