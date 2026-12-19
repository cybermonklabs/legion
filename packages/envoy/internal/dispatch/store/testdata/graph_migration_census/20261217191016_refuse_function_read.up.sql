create function hidden_read() returns text language sql as $$select current_setting('dispatch.migration_file', true)$$;
