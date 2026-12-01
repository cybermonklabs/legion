The 29 files in `pgdump/` stand in for Cloud SQL's export. 27 of them came from a disposable database on PostgreSQL 18.7, after `dispatch-migrate` and two synthetic inserts (project `ACME` and issue `ACME-1`). The issue's insert also queued one search update.

For each table: `pg_dump --table=public.<t> --no-owner --no-privileges | gzip -n > <t>.sql.gz`.

`search_items.sql.gz` and `search_items_fill.sql.gz`, INFRA-7142's search table and its fill record, came from another disposable database on PostgreSQL 18.7, migrated at `legion/INFRA-5537` 7c3a28b6ea26, which holds INFRA-7142's migrations. It held the rows of this directory's own `projects.sql.gz` and `issues.sql.gz`, so the two files match the other 27: the search table holds the one row of issue `ACME-1`, and the fill record reads complete, as the migration recorded it on the empty database. From the repository root, with `$tree` an empty scratch directory and `$url` the disposable database's URL (`dispatch-migrate` is this tree's, since 7c3a28b6ea26 has none):

```bash
git archive 7c3a28b6ea26 | tar -x -C "$tree"
(cd "$tree/packages/envoy" && go build -o "$tree/bin/envoy-dispatch" ./cmd/dispatch)
(cd packages/envoy && go build -o "$tree/bin/dispatch-migrate" ./cmd/dispatch-migrate)
"$tree/bin/dispatch-migrate" --database-url "$url" --migrations-dir "$tree/packages/envoy/internal/dispatch/store/migrations"
for t in projects issues; do
  gunzip -c "packages/envoy/scripts/testdata/corpus-copy/pgdump/$t.sql.gz" |
    awk -v header="COPY public.$t (" 'index($0, header) == 1 { c = 1 } c { print } c && $0 == "\\." { c = 0 }' |
    psql "$url" -XqAt --set=ON_ERROR_STOP=1
done
```

The issue's row queued one row of `search_items_queue`. A boot of that `envoy-dispatch` on the database (`DISPATCH_NATS_DISABLED=1`, a header identity, no embedder) drained it into `search_items`. Once the queue was empty, both tables were dumped with the command above.

`gcs-list.json` stands in for two pages from the Cloud Storage JSON API. It lists a whole night with one extra table, and a newer partial night. Its nights hold neither of INFRA-7142's tables.
