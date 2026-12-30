-- Deletes the record of every comparison of a new question with the answered ones.
drop table if exists public.ask_comparisons;
drop function if exists public.ask_comparisons_row_security_stamp();
