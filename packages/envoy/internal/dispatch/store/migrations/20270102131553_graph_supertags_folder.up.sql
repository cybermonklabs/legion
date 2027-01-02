-- 20270102131553_graph_supertags_folder.up.sql: the type of a folder of an issue's documents.
--
-- A folder is a node of the graph that stands under its issue by part_of and carries its name. A document or a folder
-- filed in a folder holds one filed_in tuple to it. Package graphstore writes a node only where the store holds a
-- supertag node with the name of its type, so the type stands before the first folder. It is no type of block, so the
-- block schema stays as it is, and it has no attribute node: graphstore.FolderAttributes names its one field.
insert into public.graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('supertag', 'folder', 'supertag', 'project', 'live', '{}', '2027-01-02 13:15:53+00', '{"id": "folder-supertag", "kind": "system"}', 0);

insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
values
  ('supertag', 'folder', 'state', 'value', 'live', '2027-01-02 13:15:53+00', '{"id": "folder-supertag", "kind": "system"}', 0, true),
  ('supertag', 'folder', 'visibility', 'value', 'project', '2027-01-02 13:15:53+00', '{"id": "folder-supertag", "kind": "system"}', 0, true);
