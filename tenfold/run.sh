source tenfold/settings
at() { echo "STEP|drive.py $*"; python3 -I -u tenfold/drive.py "$@"; code=$?; echo "STEP|done, $code"; df -h /pgdata | tail -1; return $code; }
(cd packages/envoy && CGO_ENABLED=0 go build -tags testhooks -o /work/tmp/now ./cmd/dispatch) || { echo "STEP|no build"; exit 1; }
export BIN=/work/tmp/now
at copy tenfold filled && at more $MORE || exit 1
if [[ -n $KEEP ]]; then at keep "$KEEP" && at copy tenfold "$KEEP" || exit 1; fi
[[ -z $HOUR ]] || at hour $HOUR $TITLE /work/tmp/now
q() { python3 -I -c 'import sys, urllib.parse as u; print(u.urlunsplit(u.urlsplit(sys.argv[1])._replace(path="/" + sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
export PGOPTIONS='-c statement_timeout=0'
psql "$(q tenfold)" -XAtq -F'|' -c "select 'NODES', kind, left(id, 4) = 'FILL', made_by, count(*), min(id) from graph_nodes where made_at > now() - interval '12 minutes' group by 1, 2, 3, 4 order by 5 desc limit 20" -c "select 'TUPLES', from_kind, kind, to_kind, left(from_id, 4) = 'FILL', source_event <= 0, count(*), min(from_id) from graph_tuples where at > now() - interval '12 minutes' group by 1, 2, 3, 4, 5, 6 order by 7 desc limit 30"
