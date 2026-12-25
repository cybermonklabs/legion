create function graph_census_readable(input integer) returns integer language plpgsql as $$ begin if input is null then return 0; end if; return input + 1; end $$;
do $$ begin perform 1; end $$;
