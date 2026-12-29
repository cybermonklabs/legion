-- Roll back the reader image before running this file. Run the projection migration's down file next.
delete from public.schema_migrations where version = 20261229120112;
