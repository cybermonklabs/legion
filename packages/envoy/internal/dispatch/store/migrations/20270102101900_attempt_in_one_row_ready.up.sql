-- replaces: 20270102101900_attempt_in_one_row_ready.up.sql sha256:6d6a6889de0662fc3150ed654511499a61092b6aedd50b315a9a72fa58c84231
-- 20270102101900_attempt_in_one_row_ready.up.sql
--
-- Empty: its change was taken back. The second try follows under INFRA-10517, in new files with new numbers.
-- The first text only reads, so a database that ran it keeps nothing of it, and no statement tells such a database
-- from another one.
select 1;
