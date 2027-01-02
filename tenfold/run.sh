# tenfold/run.sh: HOUR (seconds uploads edits title) at this commit, then the control with a limit of 50 ms, each on a fresh copy of the filled database.
source tenfold/settings; export PASS
at() { echo "STEP|drive.py $*"; python3 -I -u tenfold/drive.py "$@"; code=$?; echo "STEP|done, $code"; df -h /pgdata | tail -1; return $code; }
build() { (cd packages/envoy && CGO_ENABLED=0 go build -tags testhooks -o "$1" ./cmd/dispatch) || { echo "STEP|no build"; exit 1; }; }
build /work/tmp/now; f=packages/envoy/internal/dispatch/store/turn_queue.go
[[ $(grep -c 'Hold: *5 \* time.Second' $f) == 1 ]] || { echo "STEP|the limit is not in one place"; grep -n 'Hold:' $f; exit 1; }
sed -i 's/Hold: *5 \* time.Second/Hold: 50 * time.Millisecond/' $f; build /work/tmp/fifty
for run in $RUNS; do case $run in
  hour) at copy tenfold ${SOURCE:-filled} && at hour $HOUR $TITLE /work/tmp/now;;
  control) at copy tenfold ${SOURCE:-filled} && at hour $CONTROL $TITLE-50ms /work/tmp/fifty a-step;;
esac; done
