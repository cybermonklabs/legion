SET session_replication_role = replica;
INSERT INTO public.projects (key, name, default_assignee) VALUES ('ACME', 'Example project', 'example');
INSERT INTO public.artifacts (id, slug, name, kind, created_by, project_key) VALUES
  ('00000000-0000-4000-8000-000000000001', 'equal.md', 'equal.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000002', 'first.md', 'first.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000003', 'later.md', 'later.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000004', 'file.bin', 'file.bin', 'file', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000005', 'unaffected.md', 'unaffected.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000006', 'demoted.md', 'demoted.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000007', 'repaired.md', 'repaired.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000008', 'chain.md', 'chain.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000009', 'bounded.md', 'bounded.md', 'doc', '{}', 'ACME');
CREATE TABLE corpus_copy_artifact_versions (LIKE public.artifact_versions INCLUDING DEFAULTS);
CREATE TABLE corpus_copy_artifact_version_forms (LIKE public.artifact_version_forms INCLUDING DEFAULTS);
INSERT INTO corpus_copy_artifact_versions (id, artifact_id, number, markdown) VALUES
  ('10000000-0000-4000-8000-000000000011', '00000000-0000-4000-8000-000000000001', 1, NULL),
  ('10000000-0000-4000-8000-000000000012', '00000000-0000-4000-8000-000000000001', 2, NULL),
  ('10000000-0000-4000-8000-000000000013', '00000000-0000-4000-8000-000000000001', 3, E'alpha\nbeta\n'),
  ('10000000-0000-4000-8000-000000000041', '00000000-0000-4000-8000-000000000004', 1, NULL),
  ('10000000-0000-4000-8000-000000000051', '00000000-0000-4000-8000-000000000005', 1, NULL),
  ('10000000-0000-4000-8000-000000000052', '00000000-0000-4000-8000-000000000005', 2, NULL),
  ('10000000-0000-4000-8000-000000000053', '00000000-0000-4000-8000-000000000005', 3, E'alpha\n'),
  ('10000000-0000-4000-8000-000000000061', '00000000-0000-4000-8000-000000000006', 1, NULL),
  ('10000000-0000-4000-8000-000000000062', '00000000-0000-4000-8000-000000000006', 2, E'alpha\n'),
  ('10000000-0000-4000-8000-000000000071', '00000000-0000-4000-8000-000000000007', 1, NULL),
  ('10000000-0000-4000-8000-000000000072', '00000000-0000-4000-8000-000000000007', 2, NULL),
  ('10000000-0000-4000-8000-000000000073', '00000000-0000-4000-8000-000000000007', 3, E'alpha\n'),
  ('10000000-0000-4000-8000-000000000081', '00000000-0000-4000-8000-000000000008', 1, NULL),
  ('10000000-0000-4000-8000-000000000082', '00000000-0000-4000-8000-000000000008', 2, NULL),
  ('10000000-0000-4000-8000-000000000083', '00000000-0000-4000-8000-000000000008', 3, NULL),
  ('10000000-0000-4000-8000-000000000084', '00000000-0000-4000-8000-000000000008', 4, E'alpha\n');
INSERT INTO corpus_copy_artifact_versions (id, artifact_id, number, markdown)
SELECT ('10000000-0000-4000-8000-' || lpad((900 + n)::text, 12, '0'))::uuid,
       '00000000-0000-4000-8000-000000000009', n, CASE WHEN n = 17 THEN E'alpha\n' END
FROM generate_series(2, 17) AS n;
INSERT INTO corpus_copy_artifact_version_forms
  (version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version, task_run_starts) VALUES
  ('10000000-0000-4000-8000-000000000011', 2, 2, '[[6,5]]', sha256(convert_to(E'beta\n', 'UTF8')), 5, 20, NULL),
  ('10000000-0000-4000-8000-000000000012', 2, 4, '[[0,11]]', sha256(convert_to(E'alpha\nbeta\n', 'UTF8')), 11, 20, '{"check": 2}'),
  ('10000000-0000-4000-8000-000000000013', 2, 4, '[[0,11]]', sha256(convert_to(E'alpha\nbeta\n', 'UTF8')), 11, 20, '{"check": 2}'),
  ('10000000-0000-4000-8000-000000000051', 2, 2, '[[0,6]]', sha256(convert_to(E'other\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000052', 2, 3, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000061', 2, 2, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000062', 2, 3, '["alpha\n"]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000071', 2, 2, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000072', 2, 4, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000081', 2, 2, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000082', 2, 3, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000083', 2, 4, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL),
  ('10000000-0000-4000-8000-000000000099', 2, 2, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6, 20, NULL);
INSERT INTO corpus_copy_artifact_version_forms
  (version_id, text_form, delta_base, delta, text_sha256, text_length)
SELECT id, 2, number + 1, '[[0,6]]', sha256(convert_to(E'alpha\n', 'UTF8')), 6
FROM corpus_copy_artifact_versions
WHERE artifact_id = '00000000-0000-4000-8000-000000000009' AND number < 17;
