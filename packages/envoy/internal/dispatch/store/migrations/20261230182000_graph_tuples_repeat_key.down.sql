-- Run by hand outside a transaction, and only while graph_tuples_once and graph_tuples_value_once
-- both stand and are valid: without all three, a write that says a thing of an event again stores it
-- twice. Where the store has dropped the two, build them again first, with the statements of
-- 20261109013400_graph_store.up.sql and `concurrently`. The migration's version stays recorded, so the
-- index is owed again, and the background job of a release that declares it builds it at its next round
-- (store/background-index-builds.md).
drop index concurrently if exists public.graph_tuples_repeat_key;
