source tenfold/settings
at() { echo "STEP|drive.py $*"; python3 -I -u tenfold/drive.py "$@"; code=$?; echo "STEP|done, $code"; df -h /pgdata | tail -1; return $code; }
(cd packages/envoy && CGO_ENABLED=0 go build -tags testhooks -o /work/tmp/now ./cmd/dispatch) || { echo "STEP|no build"; exit 1; }
export BIN=/work/tmp/now
at copy tenfold filled && at more $MORE || exit 1
if [[ -n $KEEP ]]; then at keep "$KEEP" && at copy tenfold "$KEEP" || exit 1; fi
[[ -z $HOUR ]] || at hour $HOUR $TITLE /work/tmp/now
