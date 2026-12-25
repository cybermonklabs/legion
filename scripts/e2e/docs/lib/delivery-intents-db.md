# lib/delivery-intents-db.py

The SQL transport for [`dispatch-delivery-intents.sh`](../dispatch-delivery-intents.md).
It uses libpq through Python's `ctypes`, with the loader and loopback guard of [`loopback-dsn.py`](loopback-dsn.md).
No URL parser or PostgreSQL dependency is added.

```sh
python3 scripts/e2e/lib/delivery-intents-db.py env LEGION_TEST_PG_DSN -c SQL
python3 scripts/e2e/lib/delivery-intents-db.py json dispatch-env.json -c SQL
```

`env` reads the DSN from the named environment variable, for the shell's create and drop.
`json` reads `DATABASE_URL` from the existing private Dispatch environment file, for the driver's reads and writes.
The connection string never appears in the process's arguments.
After validating the loopback host, the helper passes the original string to libpq, preserving connection options, quotes, backslashes and trailing spaces.
It clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before connecting.

The helper runs one SQL command per connection.
Rows have no header, `|` separates columns, a newline separates rows, and NULL is empty text, as the driver consumes them.
Commands without rows print nothing.
Success exits 0; a SQL or input refusal exits 1, and a connection or usage failure exits 2.
Each result and connection is released before exit.

The shell removes the credential-bearing environment file on success or failure and retains diagnostic logs on failure.
The helper writes no credential file.
