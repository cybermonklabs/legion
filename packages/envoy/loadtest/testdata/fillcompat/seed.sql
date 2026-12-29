insert into projects (key, name, default_assignee) values ('FILL', 'Fill fixture', 'fixture@example.invalid');
insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
select 'FILL-' || r, 'FILL', r, 'Harbour_Crane calibration ' || r,
       '{"kind":"user","id":"fixture@example.invalid"}', lpad(r::text, 8, '0'),
       '2026-12-01T01:02:03Z', '2026-12-01T01:02:03Z'
from generate_series(1, 2) r;
insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
select ('10000000-0000-4000-8000-' || lpad(r::text, 12, '0'))::uuid,
       'FILL-' || r, 'FILL', 'spec-' || r, 'Harbour-Crane.md', 'doc', true,
       '{"kind":"user","id":"fixture@example.invalid"}', '2026-12-01T01:02:03Z'
from generate_series(1, 2) r;
insert into artifact_versions (id, artifact_id, number, markdown, authors, created_at)
select ('20000000-0000-4000-8000-' || lpad((r * 10 + n)::text, 12, '0'))::uuid,
       ('10000000-0000-4000-8000-' || lpad(r::text, 12, '0'))::uuid,
       n, case when n = 1 then 'Superseded first document.' else E'# Harbour\n\nLatest glacier calibration.\n\n:::ask{urgency="med"}\nHidden question.\n:::\n' end,
       '[]', '2026-12-01T01:02:03Z'::timestamptz + n * interval '1 minute'
from generate_series(1, 2) r cross join generate_series(1, 2) n;
insert into comments (id, issue_key, author, body, created_at, edited_at)
select ('30000000-0000-4000-8000-' || lpad(r::text, 12, '0'))::uuid,
       'FILL-' || r, '{"kind":"user","id":"fixture@example.invalid"}',
       repeat('Glacier survey comment. ', 250), '2026-12-01T01:02:03Z', '2026-12-01T02:03:04Z'
from generate_series(1, 2) r;
insert into asks (id, issue_key, author, question, options, state, answer, created_at)
select ('40000000-0000-4000-8000-' || lpad(r::text, 12, '0'))::uuid,
       'FILL-' || r, '{"kind":"session","id":"fixture-session"}', 'Which orchard first?',
       '[{"label":"north","description":"First orchard"},{"label":"south"}]', 'answered',
       '{"user":"fixture@example.invalid","selected":["north"],"text":"Prune north","at":"2026-12-01T02:00:00Z"}',
       '2026-12-01T01:02:03Z'
from generate_series(1, 2) r;
insert into messages (id, issue_key, author, body, created_at)
select ('50000000-0000-4000-8000-' || lpad(r::text, 12, '0'))::uuid,
       'FILL-' || r, '{"kind":"session","id":"fixture-session"}',
       'Violin bridge message.', '2026-12-01T01:02:03Z'
from generate_series(1, 2) r;
insert into messages (id, author, body, target, created_at)
values ('50000000-0000-4000-8000-000000000099', '{"kind":"session","id":"fixture-session"}',
        'Direct message is not an issue search item.', 'session:fixture-target', '2026-12-01T01:02:03Z');
insert into events (id, issue_key, seq, type, actor, payload, notify, created_at)
select 9000 + r, 'FILL-' || r, 1, 'issue.created',
       '{"kind":"user","id":"fixture@example.invalid"}', '{}', false, '2026-12-01T03:04:05Z'
from generate_series(1, 2) r;
insert into priority_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
select r, 'issue', 'FILL-' || r, 'advances', 'priority', 'fixture-priority', '2026-12-01T03:04:05Z',
       '{"kind":"user","id":"fixture@example.invalid"}', 9000 + r
from generate_series(1, 2) r;
delete from embeddings;
insert into embeddings (kind, id, text_snapshot, content_hash, created_at, pending_since, next_attempt_at)
select 'issue', key, 'Harbour calibration.', 'fixture-hash',
       '2026-12-01T01:02:03Z', '2026-12-01T01:02:03Z', '2026-12-01T01:02:03Z'
from issues where project_key = 'FILL';
