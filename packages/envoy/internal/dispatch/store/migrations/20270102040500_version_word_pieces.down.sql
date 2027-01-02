-- Takes the pieces away. Run the down files of 20270102040503, 20270102040502 and 20270102040501 first: the first two refuse
-- while a version is folded.
do $$
begin
    lock table public.artifact_version_forms in access exclusive mode nowait;
    alter table public.artifact_version_forms drop column word_pieces, drop column word_starts;
end
$$;
delete from schema_migrations where version = 20270102040500;
