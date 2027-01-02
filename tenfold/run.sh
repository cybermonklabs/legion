# tenfold/run.sh: a copy of $SOURCE gets this commit's migrations, is watched for $IDLE seconds without a call, and is kept as $KEEP.
source tenfold/settings
at() { echo "STEP|drive.py $*"; python3 -I -u tenfold/drive.py "$@"; code=$?; echo "STEP|done, $code"; df -h /pgdata | tail -1; return $code; }
(cd packages/envoy && CGO_ENABLED=0 go build -tags testhooks -o /work/tmp/moved ./cmd/dispatch) || { echo "STEP|no build"; exit 1; }
at copy tenfold "$SOURCE" && at migrate /work/tmp/moved "$IDLE" && { [[ -z $KEEP ]] || at keep "$KEEP"; }
