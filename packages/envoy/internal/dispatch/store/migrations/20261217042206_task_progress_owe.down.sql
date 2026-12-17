-- The rollback an operator runs by hand after 20261217042208's and 20261217042207's: it drops the
-- function their triggers run. While either trigger stands, Postgres refuses the drop because the
-- trigger depends on the function, so it cannot run out of order. task_progress_owed and its rows
-- stay: no earlier build reads them, and a build that carries these migrations counts every row
-- left there at its next boot. It leaves the migration's version row; before a build that carries
-- it serves once more, run its .up.sql statement by hand, before the triggers' .up.sql statements.
drop function if exists task_progress_owe();
