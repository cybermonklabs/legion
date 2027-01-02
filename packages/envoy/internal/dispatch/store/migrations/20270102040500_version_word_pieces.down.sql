-- Takes the pieces away, and refuses while a version has some. Run the down files of 20270102040503, 20270102040502 and
-- 20270102040501 first, in this order.
do $$
begin
    if exists (select from public.artifact_version_forms f where f.word_pieces is not null) then
        raise 'a version keeps its search words in a section, and its pieces say how they are joined'
            using hint = 'Stop the fold (DISPATCH_VERSION_FOLD=off). Then run, until it gives no row: select artifact_version_unfold(artifact_id, section) from (select distinct artifact_id, section from artifact_version_sections limit 10) held';
    end if;
    lock table public.artifact_version_forms in access exclusive mode nowait;
    alter table public.artifact_version_forms drop column word_pieces, drop column word_starts;
end
$$;
delete from schema_migrations where version = 20270102040500;
