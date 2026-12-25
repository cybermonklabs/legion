create or replace function public.graph_tx_open(writer jsonb, documents text[], modes text[], node_kinds text[], node_ids text[]) returns uuid language plpgsql as $$
begin
  if public.graph_tx_migration_file() is null then raise exception 'migration file is absent'; end if;
  return (writer->>'id')::uuid;
end $$;
