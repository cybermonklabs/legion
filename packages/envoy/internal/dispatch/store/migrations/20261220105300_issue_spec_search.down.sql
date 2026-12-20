-- 20261220105300_issue_spec_search.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261220105300 serving. After the cutover (issue_spec_search_state.cut_at set) issues.search
-- holds the key and the title alone for every narrowed issue, which the release before reads as the
-- issue's whole vector, so run envoy-dispatch issue-search-widen first: it rebuilds each row whole
-- and swaps it in. Before the cutover every row is whole and an image rollback alone is enough; an
-- issue whose spec passed the single-row bound (store.IssueSearchWholeRewriteBound) and changed
-- since the migration holds its earlier spec's words until its next title write or spec version.
create or replace function issues_search() returns trigger language plpgsql as $$
begin
  new.search := issue_search_vector(new.key, new.title, issue_embedding_spec(new.key));
  new.title_lexemes := title_lexemes(new.title);
  return new;
end $$;

create or replace function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number and v.markdown is not null
  ) then
    update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $$;

create or replace function embeddings_enqueue_issue() returns trigger language plpgsql as $$
begin
  perform embeddings_enqueue('issue', new.key, issue_embedding_text(new.title, issue_embedding_spec(new.key)));
  return new;
end;
$$;

drop function issue_search_widening();
drop function issue_spec_search_cut();
drop function issue_search_effective(tsvector, tsvector);
drop function issue_search_whole(tsvector);
drop function issue_spec_vector(text);
drop function issue_head_vector(text, text);
alter table search_term_queue drop column part;
drop table server_process_issue_spec_search;
drop table issue_search_owed;
drop table issue_spec_search_state;
drop table issue_spec_search;
drop function issue_spec_search_queue();
