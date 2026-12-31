-- replaces: 20261229080213_content_row_security_events.up.sql sha256:bfa1034ff3ade13bff407dd55d38806ecd52536307a136410a33736563f46233
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '1500ms';
