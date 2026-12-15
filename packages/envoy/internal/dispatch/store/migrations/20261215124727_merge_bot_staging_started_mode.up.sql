-- The mode a staging started under, written at its start. Drain lands only a
-- staging started under land; a row from before this column holds no mode, and
-- drain does not land it, since it may have started under stage.
alter table merge_bot_stagings add column started_mode text;
