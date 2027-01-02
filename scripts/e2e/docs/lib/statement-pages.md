# lib/statement-pages.ts

A relay to PostgreSQL that counts the pages each statement touches: each page of a table or an index, in memory or on disk, and each temporary page it reads or writes.
[`dispatch-references-two-builds.sh`](../dispatch-references-two-builds.md) starts one in front of each build.

It takes `DATABASE_URL`, and in `DATABASE_HOST` the loopback host that [the guard](./loopback-dsn.md) read from it, listens on a free loopback port, which its first line names, and passes every byte on.
Where the session on the other side loads `auto_explain` with `log_analyze`, `log_buffers`, `log_format=json`, `log_level=notice` and `log_min_duration=0`, PostgreSQL sends each statement's plan as a notice, and the relay writes one JSON line for it: `pages`, the 8 KiB pages the plan touched in memory or on disk, `id`, a hash of the statement's whole text, and `query`, its first 200 characters.
The database must take connections with `sslmode=disable`, since the relay reads the notices from the plain protocol.
