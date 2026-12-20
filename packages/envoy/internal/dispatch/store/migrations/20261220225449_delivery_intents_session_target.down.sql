-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the answers view then finds a session's pending intents through another index or a
-- scan of delivery_intents.
drop index concurrently if exists delivery_intents_session_target;
