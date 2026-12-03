-- 20261201082432 creates search_items_queue, which is new and holds no row, and adds four
-- functions and six triggers, which run only on later writes and write at most one queue row each:
-- it reads no row, refuses none and rewrites none. Nothing is owed for the writes made before it:
-- the fill (store.FillSearchItems) reads every item that is there when it runs.
select 0;
