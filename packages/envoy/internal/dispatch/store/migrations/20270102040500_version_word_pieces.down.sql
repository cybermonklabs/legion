-- Takes the pieces away. 20270102040502 refuses while a version is folded, so run its down file first.
do $$
begin
    lock table public.artifact_version_forms in access exclusive mode nowait;
    alter table public.artifact_version_forms drop column word_pieces, drop column word_starts;
end
$$;
delete from schema_migrations where version = 20270102040500;
