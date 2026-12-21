#!/usr/bin/env bash
# Control: a script outside the requests package that writes a record table.
psql -c "INSERT INTO credential_requests (id, body) VALUES (1, '{}')"
