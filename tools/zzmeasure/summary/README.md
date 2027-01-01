# Measure the statements of an issue's reference summary

These tools run the summary's own statements on a seeded database, each from an empty and from a full buffer cache.
They print the rows, a checksum of the answer, the pages by table and index, and the time.

1. Choose an empty directory as `ZZ_HOME` and copy these files into it.
2. `server.sh start` starts a PostgreSQL server of its own on port 55784.
   Create the database `zz_base` there, run the migrations on it and seed it with `seedReferencesShape(t, pool, "SHAPE-1", 1, linkedShape)` of `packages/envoy/internal/dispatch/refs`.
   The server needs the extension `pg_buffercache`.
3. Copy the two `.go.txt` files to `packages/envoy/internal/dispatch/refs` as `.go` files, and build them: `go test -c -tags testhooks -o "$ZZ_HOME/refs.test" ./internal/dispatch/refs`.
   `zz_a_test.go` needs a commit that has `mentions=false`.
4. Run one of these:
   - `way.sh <name> zz_base [replacements.json]`: the links in, with words of the statement replaced.
   - `hold.sh`: with and without the join to the block that holds a link, and with the covering indexes.
   - `way1d.sh`: the covering indexes, with the old ones beside them and hidden.
   - `a3.sh`: the links set on purpose, with each set of partial indexes.
   - `python3 -I writecost2.py out.json`: the write-ahead log of comment writes under five sets of indexes.

A replacements file is a list of pairs: words of the statement, and what to put in their place.
A run fails when the statement does not hold the words, so a changed statement needs a new file.
Cold times do not compare between setups, because the host's own file cache stays warm. Compare the pages.
