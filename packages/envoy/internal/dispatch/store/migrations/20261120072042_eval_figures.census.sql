-- Five new tables, which hold no row at this schema; three new columns of eval_figure_cuts_stale
-- (painted, held_through and marked_at), made with the table; six triggers, with their two
-- functions, that write none until a rebuild is building; a seventh, with its function, that takes
-- a project's figures lock and writes nothing; three on eval_days, with their function, that write
-- eval_rebuild_moved alone and none until a rebuild is building; one on projects, with its
-- function, that deletes a deleted project's rows of eval_rebuild_moved; the figures lock's two
-- functions; and eval_rebuilds' state check widened to take `staged` beside the three states every
-- row holds: nothing is refused or rewritten.
select 0;
