create function hidden_marker() returns text language sql as $$select set_config('dispatch.migration_file', 'another.up.sql', true)$$;
