-- replaces: 20261229080215_content_row_security_doc_updates.up.sql sha256:d364f77851c1200e1747e9dae0c4374f8d78de313976e38dc83f501072cde8eb
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '1500ms';
