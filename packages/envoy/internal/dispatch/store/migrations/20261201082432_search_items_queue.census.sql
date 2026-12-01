-- 20261201082432 creates search_items_queue, which is new and holds no row, and adds six
-- functions and six triggers, which run only on later writes: it reads no row, refuses none and
-- rewrites none. Nothing is owed for the writes made before it: the fill
-- (store.FillSearchItems) reads every item that is there when it runs.
select 0;
