-- replaces: 20261229080218_content_row_security_embedding_window_states.up.sql sha256:f1069f14cfb6bd5486e60861b76634de545c3fc85956a261ab9c0830fce26052
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '1500ms';
