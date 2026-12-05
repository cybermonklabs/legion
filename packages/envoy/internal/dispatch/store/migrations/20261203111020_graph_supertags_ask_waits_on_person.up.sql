-- The server installs its block schema from the store, not from blocks.json. Mark ask as the
-- type that waits on a person's answer so the server opens, settles and carries it as an ask.
-- This is a server rule; no editor element changes, so the schema stays at version 14.
--
-- Only a migration writes a type node. Set the ask node's full attributes as left by
-- 20261201081635_graph_supertags_check_ci_repo with waits_on_person added, and append the tuple
-- that states the new value. Both are bounded writes, by primary key and as a literal row,
-- so the pre-deploy census can admit them after the graph store's backfill. As with the
-- plan_role migration, apply legion-envoy-v35.69.0 first so the pending create sequence
-- in 20261129073743_pull_request_window_facts does not take away the bounded-write exemption.
-- For the same reason, apply the first release that holds 20261202010918_pull_request_link_reads
-- first: it creates the sequence pull_request_link_read_generations.
--
-- The release before ignores the JSON field and already treats ask, and only ask, as waiting
-- on a person. Roll back the image alone: leave the new node value and tuple in the store.
-- A migration that makes another type wait on a person must also replace search_document_text,
-- which strips :::ask{…} blocks from search text by name.

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 14, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'waits_on_person', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-ask-waits-on-person"}'::jsonb, 0, null, true);
