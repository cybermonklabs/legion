-- replaces: 20261203111020_graph_supertags_ask_waits_on_person.up.sql sha256:3d8bda40777c8adcc12a6c28a1c3943539d3fc3d0a7477d4a127eca2ae050c84
-- replaces: 20261203111020_graph_supertags_ask_waits_on_person.up.sql sha256:3a34a090cfadac3c0c59702da2b5f1fa96d9515d67fda8a237384f73a2dbb9e4
-- replaces: 20261203111020_graph_supertags_ask_waits_on_person.up.sql sha256:629cc3cff47ac78e63b8679334a2152f46af305bd98cd8e63239a29604251aee
-- The release before ignores the JSON field and already treats ask, and only ask, as waiting
-- on a person. Roll back the image alone: leave the new node value and tuple in the store.
-- A migration that makes another type wait on a person must also replace search_document_text,
-- which strips :::ask{…} blocks from search text by name.
-- It requires 20261201193844_graph_supertags_version_15 applied first. The server applies it
-- before it installs the store's block schema. Before it applies, the sizing census takes the
-- embedded manifest's waiting types for ask_copy where the store marks none.
update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 15, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'waits_on_person', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-ask-waits-on-person"}'::jsonb, 0, null, true);
