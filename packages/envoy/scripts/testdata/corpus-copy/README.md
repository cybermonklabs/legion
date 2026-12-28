The files in `pgdump/` stand in for Cloud SQL's export. Each came from a disposable database on PostgreSQL 18.7, after `dispatch-migrate` and two synthetic inserts (project `ACME` and issue `ACME-1`). The issue's insert also queued one search update.

For each table: `pg_dump --table=public.<t> --no-owner --no-privileges | gzip -n > <t>.sql.gz`.

`gcs-list.json` stands in for two pages from the Cloud Storage JSON API. The sample nights predate the keyword export. A current whole night also needs `search_items.sql.gz`.

`scripts/search-measure/copy_run_job_test.py` checks the two inventory pages against the dump filenames. It also removes one migration from a temporary copy of `schema_migrations.sql.gz` and checks that every other row stays intact.

`corpus-copy.test.sh` uses these files to test local and paged sources. It adds synthetic keyword rows, fill progress and migration versions in a temporary directory. Run `bazel test //packages/envoy/scripts:corpus_copy_test`.
