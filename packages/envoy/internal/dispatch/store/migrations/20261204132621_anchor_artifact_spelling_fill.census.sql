-- A new table, anchor_artifact_spelling_fill, whose one row this migration inserts: it writes
-- no comments or asks row, reads no other table, and refuses and rewrites nothing already
-- stored. The rewrite of the legacy document spellings whose counts that row holds runs at boot,
-- in committed transactions of one row each outside every migration transaction
-- (docs.Service.FillAnchorArtifactSpellings).
select 0;
