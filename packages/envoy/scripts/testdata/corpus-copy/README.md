The 27 files in `pgdump/` stand in for Cloud SQL's export. They came from a disposable database on PostgreSQL 18.7, after `dispatch-migrate` and two synthetic inserts (project `ACME` and issue `ACME-1`). The issue's insert also queued one search update.

For each of those tables: `pg_dump --table=public.<t> --no-owner --no-privileges | gzip -n > <t>.sql.gz`.

`gcs-list.json` stands in for two pages from the Cloud Storage JSON API. It lists a whole night with one extra table, and a newer partial night.
