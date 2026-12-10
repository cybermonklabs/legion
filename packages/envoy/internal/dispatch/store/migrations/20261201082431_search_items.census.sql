-- 20261201082431 creates search_items and search_items_fill, which are new and hold no row, and
-- inserts the fill's one row. It reads at most one row of each item table, through `exists`, to
-- decide whether that row says done: it refuses and rewrites no existing row. The rows of
-- search_items are written later, by the worker and by the fill that runs in the background
-- (store.FillSearchItems), outside every migration transaction.
select 0;
