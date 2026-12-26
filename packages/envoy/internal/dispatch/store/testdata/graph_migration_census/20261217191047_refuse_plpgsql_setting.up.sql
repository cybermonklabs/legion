create function hidden_plpgsql_marker() returns text language plpgsql as $$begin return set_config('dispatch.migration_file', 'forged.up.sql', true); end$$;
