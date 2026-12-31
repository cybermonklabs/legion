-- replaces: 20261229080212_content_row_security_search_items.up.sql sha256:c6afbebe5f33377b9d8fb9111e83398517999008bd8510bfaa1852339c7afaf3
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '1500ms';
