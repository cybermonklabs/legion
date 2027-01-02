-- Takes the pieces away, and refuses while a version has some. Run the down files of 20270102060003, 20270102060002 and
-- 20270102060001 first, in this order.
do $$
begin
    if exists (select from public.artifact_version_forms f where f.word_pieces is not null) then
        raise 'a version keeps its search words in a section, and its pieces say how they are joined'
            using hint = 'Stop the fold (DISPATCH_VERSION_FOLD=off). Then run, until it gives no row: select artifact_version_unfold(artifact_id, section) from ((select distinct artifact_id, section from artifact_version_sections limit 10) union (select distinct artifact_id, section from (select v.artifact_id, (v.number - 1) / 20 * 20 + 1 as section from artifact_version_forms f join artifact_versions v on v.id = f.version_id where f.word_pieces is not null limit 200) lost)) held';
    end if;
    lock table public.artifact_version_forms in access exclusive mode nowait;
    alter table public.artifact_version_forms drop column word_pieces, drop column word_starts;
end
$$;
delete from schema_migrations where version = 20270102060000;
