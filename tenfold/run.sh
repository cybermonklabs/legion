# tenfold/run.sh: runs in the Job beside the filled database. The directory is the tree of this commit.
# LEGION_TEST_PG_DSN is the server's address. The database "filled" has production's rows of 2 January; only copy it, never connect to it.
ADMIN=$LEGION_TEST_PG_DSN
at() { python3 -I -c 'import sys, urllib.parse as u; print(u.urlunsplit(u.urlsplit(sys.argv[1])._replace(path="/" + sys.argv[2])))' "$ADMIN" "$1"; }
for name in on_main on_change; do
  psql "$(at postgres)" -Xq -c "drop database if exists $name with (force)" -c "create database $name template filled strategy file_copy"
done
go -C packages/envoy test -tags testhooks ./internal/dispatch/docs -run '^TestYours$' -count=1 -v
