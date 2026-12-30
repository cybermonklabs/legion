SET session_replication_role = replica;
INSERT INTO public.projects (key, name, default_assignee) VALUES ('ACME', 'Example project', 'example');
INSERT INTO public.artifacts (id, slug, name, kind, created_by, project_key) VALUES
  ('00000000-0000-4000-8000-000000000001', 'equal.md', 'equal.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000002', 'first.md', 'first.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000003', 'later.md', 'later.md', 'doc', '{}', 'ACME'),
  ('00000000-0000-4000-8000-000000000004', 'file.bin', 'file.bin', 'file', '{}', 'ACME');
CREATE TABLE corpus_copy_artifact_versions (LIKE public.artifact_versions INCLUDING DEFAULTS);
CREATE TABLE corpus_copy_artifact_version_forms (LIKE public.artifact_version_forms INCLUDING DEFAULTS);
INSERT INTO corpus_copy_artifact_versions (id, artifact_id, number, markdown) VALUES
  ('10000000-0000-4000-8000-000000000011', '00000000-0000-4000-8000-000000000001', 1, NULL),
  ('10000000-0000-4000-8000-000000000012', '00000000-0000-4000-8000-000000000001', 2, NULL),
  ('10000000-0000-4000-8000-000000000013', '00000000-0000-4000-8000-000000000001', 3, E'alpha\nbeta\n'),
  ('10000000-0000-4000-8000-000000000041', '00000000-0000-4000-8000-000000000004', 1, NULL);
INSERT INTO corpus_copy_artifact_version_forms
  (version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version, task_run_starts) VALUES
  ('10000000-0000-4000-8000-000000000011', 2, 2, '[[6,5]]', sha256(convert_to(E'beta\n', 'UTF8')), 5, 20, NULL),
  ('10000000-0000-4000-8000-000000000012', 2, 4, '[[0,11]]', sha256(convert_to(E'alpha\nbeta\n', 'UTF8')), 11, 20, '{"check": 2}'),
  ('10000000-0000-4000-8000-000000000013', 2, 4, '[[0,11]]', sha256(convert_to(E'alpha\nbeta\n', 'UTF8')), 11, 20, '{"check": 2}');
