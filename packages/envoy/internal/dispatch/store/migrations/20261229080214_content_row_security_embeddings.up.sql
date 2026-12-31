-- replaces: 20261229080214_content_row_security_embeddings.up.sql sha256:a179a1a5eb2d8bc912821ba44819fa60ee393507b46cddaf34b0c45292944c45
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '1500ms';
