-- 20261220105300_issue_spec_search.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261220105300 serving. After the cutover (issue_spec_search_state.cut_at set) issues.search
-- holds the key and the title alone for every narrowed issue, which the release before reads as the
-- issue's whole vector, so run envoy-dispatch issue-search-widen first: it writes each narrowed row
-- whole again. Before the cutover every row is whole and an image rollback alone is enough.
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
