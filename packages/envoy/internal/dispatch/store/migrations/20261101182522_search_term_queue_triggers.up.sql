-- replaces: 20261101182522_search_term_queue_triggers.up.sql sha256:36932cdb24e0c16b0cfca52e05021996e9d2ffaa9df11c1d1dd5626c119025d0
-- replaces: 20261101182522_search_term_queue_triggers.up.sql sha256:12b47b98fef8bb002997eb10450c3df42c0c37f0713bce7989de1e86e15e1a02
-- replaces: 20261101182522_search_term_queue_triggers.up.sql sha256:73d0e6eb4e104ab1a0cbf84ff95216a430701eb6ef8c80b3e3dac34fe66e7c46
-- replaces: 20261101182522_search_term_queue_triggers.up.sql sha256:74edb7fbab6c8fdcffd90ff7c2a91ce5ea17a9c3c33287aef0fe53857085353c
set local lock_timeout = '500ms';

create or replace function asks_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', old.id, old.issue_key, coalesce(old.artifact_id, old.block_artifact_id), previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', new.id, new.issue_key, coalesce(new.artifact_id, new.block_artifact_id), previous);
  end if;
  return null;
end $$;

create or replace function comments_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', old.id, old.issue_key, old.artifact_id, previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', new.id, new.issue_key, new.artifact_id, previous);
  end if;
  return null;
end $$;

create or replace function issues_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, issue_key, old_search) values ('issue', old.key, previous);
  else
    insert into search_term_queue (kind, issue_key, old_search) values ('issue', new.key, previous);
  end if;
  return null;
end $$;

create or replace function messages_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, old_search)
    values ('message', old.id, old.issue_key, previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, old_search)
    values ('message', new.id, new.issue_key, previous);
  end if;
  return null;
end $$;

-- document_search has no delete path (20261101182447), so this one covers the two writes
-- 20261101182454's trigger makes: the document's first row, which queues no old vector, and
-- every later replacement of it, which queues the vector the row held.
create or replace function document_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  insert into search_term_queue (kind, artifact_id, old_search)
  values ('document', new.artifact_id, previous);
  return null;
end $$;

create trigger asks_search_term_queue after insert or delete or update of question, options, answer, search on asks
  for each row execute function asks_search_term_queue();
create trigger comments_search_term_queue after insert or delete or update of body, search on comments
  for each row execute function comments_search_term_queue();
create trigger issues_search_term_queue after insert or delete or update of key, title, search on issues
  for each row execute function issues_search_term_queue();
create trigger messages_search_term_queue after insert or delete or update of body, search on messages
  for each row execute function messages_search_term_queue();
create trigger document_search_term_queue after insert or update of search on document_search
  for each row execute function document_search_term_queue();
