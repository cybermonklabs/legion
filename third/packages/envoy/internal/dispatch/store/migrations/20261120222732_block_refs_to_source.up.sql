-- replaces: 20261120222732_block_refs_to_source.up.sql sha256:5ea47ad00d7f3fc69fc7a783131d90b85509c6eafc8085190e665dad9c8b70b0
-- replaces: 20261120222732_block_refs_to_source.up.sql sha256:1eece8e30b75f12483d33d93e45abefe3f14d593e7b7c8d1cede3d4c3367d28d
-- replaces: 20261120222732_block_refs_to_source.up.sql sha256:de3a5c25895abafa0b5173630fbefb674cb40ff6e1be6774c77a24bcaa7004a6
create index block_refs_to_source on block_refs (to_kind, to_id, ((artifact_id)::text));
