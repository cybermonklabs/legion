set session_replication_role = replica;
drop index if exists embeddings_cosine, embeddings_cosine_issue, embeddings_cosine_ask_part, embeddings_cosine_message_block, embeddings_cosine_document_block;
truncate projects, issues, artifacts, artifact_versions, embeddings, search_coverage_issues, search_coverage_deltas cascade;
alter table embeddings alter column embedding set storage extended;
insert into projects (key, name, default_assignee, visibility, next_number) values ('VEC', 'V', 'a@example.invalid', 'public', 10 * :n + 1);
insert into issues (key, project_key, number, title, created_by, rank)
  select 'VEC-' || i, 'VEC', i, 'Follow VEC-' || i, '{"kind":"user","id":"a@example.invalid"}', lpad(i::text, 8, '0') from generate_series(1, 10 * :n) i;
insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
  select key, 'VEC', 'spec', 'spec.md', 'doc', true, created_by from issues;
insert into artifact_versions (artifact_id, number, markdown) select id, 1, 'See ' || issue_key || '.' from artifacts;
analyze issues, artifacts, artifact_versions;
create temporary table own as select number, issue_embedding_text(title, issue_embedding_spec(key)) as text from issues where number <= :n;
insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
  select 'issue', 'VEC-' || (o.number + r * :n), 'VEC', o.text, h.hash, h.hash, 'm', v.v, now()
  from own o cross join generate_series(0, 9) r cross join (select array_fill(0.5::real, array[1536])::vector as v) v
  cross join lateral (select encode(sha256(convert_to(o.text, 'UTF8')), 'hex') as hash) h;
create schema loadtest_copy;
create table loadtest_copy.issue_map as select 'VEC-' || i as old_key, r, 'VEC-' || i + r * :n as new_key from generate_series(1, :n) i, generate_series(1, 9) r;
alter table loadtest_copy.issue_map add primary key (old_key, r);
create table public.loadtest_copy_progress (copy_id text, step text, table_name text, replica integer, record jsonb);
insert into public.loadtest_copy_progress values ('c', 'census', '', 0, '{"multiple": 10}'), ('c', 'resume triggers', '', 0, null);
select count(search_coverage_issue_refresh(key)) from issues;
set session_replication_role = origin;
analyze projects, issues, artifacts, artifact_versions, embeddings, search_coverage_issues;
