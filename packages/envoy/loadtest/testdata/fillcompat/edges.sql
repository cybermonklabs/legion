update public.projects set visibility = 'private' where key = 'FILL';
update public.comments set body = '', deleted_at = '2026-12-02', deleted_by = author
 where id = '30000000-0000-4000-8000-000000000001';
update public.messages set body = '', deleted_at = '2026-12-02', deleted_by = author
 where id = '50000000-0000-4000-8000-000000000001';
update public.asks set question = '', options = '[]', answer = null, state = 'open'
 where id = '40000000-0000-4000-8000-000000000001';
insert into public.artifact_versions (id, artifact_id, number, markdown, created_at)
values ('20000000-0000-4000-8000-000000000013', '10000000-0000-4000-8000-000000000001', 3, '', '2026-12-02');
insert into public.artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
values ('10000000-0000-4000-8000-000000000002', '2026-12-02', '{"kind":"user","id":"fixture@example.invalid"}', 1)
on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by;
insert into public.artifacts (id, project_key, slug, name, kind, created_by, created_at)
values ('10000000-0000-4000-8000-000000000099', 'FILL', 'without-text', 'Without text', 'doc',
        '{"kind":"user","id":"fixture@example.invalid"}', '2026-12-02');
insert into public.artifact_versions (id, artifact_id, number, markdown, created_at)
values ('20000000-0000-4000-8000-000000000991', '10000000-0000-4000-8000-000000000099', 1, null, '2026-12-02');
