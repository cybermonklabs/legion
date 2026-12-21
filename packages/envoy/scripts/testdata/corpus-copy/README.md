The 29 files in `pgdump/` stand in for Cloud SQL's export. 27 of them came from a disposable database on PostgreSQL 18.7, after `dispatch-migrate` and two synthetic inserts (project `ACME` and issue `ACME-1`). The issue's insert also queued one search update.

For each of those tables: `pg_dump --table=public.<t> --no-owner --no-privileges | gzip -n > <t>.sql.gz`.

`search_items.sql.gz` and `search_items_fill.sql.gz` were written by hand in `pg_dump`'s format: `search_items` with no row, and `search_items_fill` with its one row marked done, as a real export holds it.

`gcs-list.json` stands in for two pages from the Cloud Storage JSON API. It lists a whole night with one extra table, and a newer partial night.
