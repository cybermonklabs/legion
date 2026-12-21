-- 20261221032447_issue_spec_search.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261221032447 serving. A narrowed issue's issues.search holds its key and its title alone,
-- which the release before reads as the issue's whole vector: every issue once the cutover
-- (issue_spec_search_state.cut_at) is set and the narrowing has passed it, and before it each issue
-- whose whole vector would pass the single-row bound (issue_spec_search.narrowed_before_cut), which
-- the release's boot narrows before it serves. So run envoy-dispatch issue-search-widen first, with
-- no process of the release serving: it rebuilds each row whole and swaps it in. Only where no row
-- is narrowed is an image rollback alone enough.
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
drop function issue_search_whole_rewrite_bound();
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
