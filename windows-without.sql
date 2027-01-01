\pset footer off
-- messages without a stored version: how many of them have a window by meaning, and so could be found by a search that no longer asks for the version
select count(*) as messages_without_version, count(*) filter (where w.id is not null) as of_them_with_a_window
  from public.messages m left join (select distinct split_part(e.id, '#', 1) as id from public.embeddings e where e.kind = 'message_block') w on w.id = m.id::text where not exists (select from public.search_text_versions n where n.kind = 'message' and n.id = m.id::text);
