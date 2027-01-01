do $$
begin
    lock table public.artifact_version_forms in access exclusive mode nowait;
    alter table public.artifact_version_forms drop column schema_digest;
end
$$;
