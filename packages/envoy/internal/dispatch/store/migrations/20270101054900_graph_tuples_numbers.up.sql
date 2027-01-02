-- 20270101054900_graph_tuples_numbers.up.sql — numbers of graph_tuples left free for the moved facts.
--
-- seq numbers the facts of the graph, and priority_tuples and workflow_tuples number their own from 1.
-- A moved fact keeps its number with a distance added, so that the order of the facts and every stored
-- number still lead to it: 1,000,000,000,000 for the facts of priority_tuples and 1,500,000,000,000
-- for those of workflow_tuples. From here on a new fact of the graph has a number above both ranges,
-- so a fact that is written after the move is also newer than each moved one by its number.
--
-- The condition keeps the sequence where it is if it is above that already, as on a second run.
-- setval takes no lock on the table, and no reader walks the numbers between the two values: each
-- walk asks for the next row, or joins on rows that it has.
select setval('public.graph_tuples_seq_seq', 2000000000000)
from public.graph_tuples_seq_seq where last_value < 2000000000000;
