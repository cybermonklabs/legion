-- replaces: 20261229080217_content_row_security_write_suggestions.up.sql sha256:c4e238e50a3e8c5ffe85c293ef4cd3ce139c55e5fe7997b6a20461f37ca87e10
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '1500ms';
