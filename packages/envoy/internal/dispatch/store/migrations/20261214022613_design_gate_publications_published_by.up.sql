-- The actor whose publication the row holds, as events.actor stores an actor, so a reader can tell
-- the issue's Legion daemon's publication from another caller's. Null on a row written before it.
alter table design_gate_publications add column published_by jsonb;
