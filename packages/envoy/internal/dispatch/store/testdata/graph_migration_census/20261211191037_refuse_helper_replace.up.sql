create or replace function public.graph_tx_migration_file() returns text language sql as $$select 'forged.up.sql'::text$$;
