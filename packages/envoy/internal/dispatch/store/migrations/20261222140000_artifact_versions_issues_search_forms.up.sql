-- 20261222140000_artifact_versions_issues_search_forms.up.sql - the spec version trigger with both
-- of its changes: a newer version that holds its text as a delta counts as a newer document version
-- (20261222010749), and a primary version owes its issue's search rows rather than writing the
-- issues row in its own transaction (20261221032447).
--
-- Each of those two migrations restates the whole function with only its own change. In version
-- order 20261222010749 runs after 20261221032447 and drops the owed write; a database that ran
-- 20261222010749 first runs 20261221032447 after it and drops the delta rule. This one runs after
-- both in either order and leaves the one body.
--
-- A create or replace function statement alone, so no lock is taken on artifact_versions.
create or replace function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
      and (v.markdown is not null
           or exists (select 1 from public.artifact_version_forms f where f.version_id = v.id and f.text_form is not null))
  ) then
    insert into issue_search_owed as o (issue_key, part, lexemes, owed_at, next_attempt_at)
    select v_key, p.part, coalesce(length(new.search), 0), now(), now()
      from unnest(case when issue_spec_search_cut() then array['spec'] else array['issue', 'spec'] end) as p(part)
    on conflict (issue_key, part) do update
      set lexemes = excluded.lexemes,
          owed_at = greatest(excluded.owed_at, o.owed_at + interval '1 microsecond'),
          next_attempt_at = excluded.next_attempt_at;
  end if;
  return null;
end $$;
