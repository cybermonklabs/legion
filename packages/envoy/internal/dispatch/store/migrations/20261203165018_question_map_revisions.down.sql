-- 20261203165018_question_map_revisions.down.sql
--
-- The rollback an operator runs by hand. It works on a database that ran either text of the
-- migration: the first, which the up file's replaces line names and which created two triggers on
-- messages and their function messages_question_revisions(), and the second, which creates neither
-- and replaces the body of messages_search_items_queue() (20261201082432) instead. The triggers go
-- first, in the reverse of the order they were made in, so nothing writes the revisions while they
-- go; the two on messages are dropped with `if exists`, since only the first text made them. Then
-- messages_search_items_queue() takes back the body 20261201082432 created, byte for byte, so that
-- it calls no bump once the bumps are gone; on a database that ran the first text that body is
-- already the one it holds. Then the functions go, messages_question_revisions() with `if exists`
-- for the same reason as its triggers, and then the tables. A build that reads the revisions
-- answers every question-map poll from the validator a missing table cannot give, so this is run
-- only with that build gone.
drop trigger projects_question_revisions_changed on projects;
drop trigger project_access_question_revisions_changed on project_access;
drop trigger project_access_question_revisions_written on project_access;
drop trigger if exists messages_question_revisions_deleted on messages;
drop trigger if exists messages_question_revisions_changed on messages;
drop trigger graph_tuples_question_revisions_deleted on graph_tuples;
drop trigger graph_tuples_question_revisions_changed on graph_tuples;
drop trigger graph_tuples_question_revisions_inserted on graph_tuples;
drop trigger graph_nodes_question_revisions_deleted on graph_nodes;
drop trigger graph_nodes_question_revisions_changed on graph_nodes;
drop trigger graph_nodes_question_revisions_inserted on graph_nodes;
drop trigger document_blocks_question_revisions_deleted on document_blocks;
drop trigger document_blocks_question_revisions_changed on document_blocks;
drop trigger document_blocks_question_revisions_inserted on document_blocks;
drop trigger comments_question_revisions_deleted on comments;
drop trigger comments_question_revisions_changed on comments;
drop trigger asks_question_revisions_changed on asks;
drop trigger asks_question_revisions_written on asks;
drop trigger artifacts_question_revisions_deleted on artifacts;
drop trigger artifacts_question_revisions_changed on artifacts;
drop trigger artifacts_question_revisions_inserted on artifacts;
drop trigger artifact_versions_question_revisions_changed on artifact_versions;
drop trigger artifact_versions_question_revisions_written on artifact_versions;
create or replace function messages_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', old.id::text);
    end if;
  elsif tg_op = 'INSERT' then
    if new.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', new.id::text);
    end if;
  elsif old.issue_key is not null or new.issue_key is not null then
    insert into search_items_queue (kind, item_id) values ('message', new.id::text);
  end if;
  return null;
end $$;
drop function projects_question_revisions();
drop function project_access_question_revisions();
drop function if exists messages_question_revisions();
drop function graph_tuples_question_revisions();
drop function graph_nodes_question_revisions();
drop function document_blocks_question_revisions();
drop function comments_question_revisions();
drop function asks_question_revisions();
drop function artifacts_question_revisions();
drop function artifact_versions_question_revisions();
drop function question_version_bump(uuid, integer);
drop function question_project_bump(text);
drop function question_owner_bump(text, uuid);
drop function question_document_bump(uuid);
drop table question_version_revisions;
drop table question_project_revisions;
drop table question_owner_revisions;
drop table question_document_revisions;
