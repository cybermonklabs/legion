-- 20270101054900_graph_tuples_numbers.down.sql
--
-- The sequence stays where it is: facts above the two ranges can be stored already, and a number given
-- out twice would refuse a write. The one statement deletes the migration's version row.
delete from schema_migrations where version = 20270101054900;
