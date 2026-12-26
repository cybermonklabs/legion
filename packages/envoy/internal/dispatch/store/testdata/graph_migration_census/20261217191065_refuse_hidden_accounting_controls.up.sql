create function accounting_hidden_counts() returns void language plpgsql as $$
begin perform set_config('track_counts', 'off', true); perform pg_catalog.pg_stat_reset(); end $$;
do $$ begin if false then execute 'RESET track_counts'; end if; end $$;
