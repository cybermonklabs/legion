-- replaces: 20261229080216_content_row_security_document_block_versions.up.sql sha256:7f9816410b04cd5c5d05a191d3c2c1fdc1890feca7f52cab57eab6b102fee60c
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '1500ms';
