# c-same's named cases at the ref, with the base server built from $RT_SECOND_ROOT. Run at the repository root.
# $1: the -run regex.
run=$1
root=$PWD
base_binary="${TEST_TMPDIR:?}/base-dispatch"
echo "STEP1 head tree: $(git rev-parse HEAD); base tree: $(git -C "$RT_SECOND_ROOT" rev-parse HEAD)"
echo "STEP1 DISPATCH_TEST_DATABASE_URL ${DISPATCH_TEST_DATABASE_URL:+set} BROKER_TEST_DATABASE_URL ${BROKER_TEST_DATABASE_URL:+set}"
(cd "$RT_SECOND_ROOT/packages/envoy" && go build -o "$base_binary" ./cmd/dispatch) || exit 3
echo "STEP1 base binary: $(sha256sum "$base_binary")"
cd "$root/packages/envoy" || exit 3
pkgs="./internal/dispatch/refs/ ./internal/dispatch/api/ ./internal/dispatch/accesslog/"
RT_SKIP=$(python3 /work/rt-skips.py $pkgs) || exit 3
echo "STEP1 RT_SKIP=[$RT_SKIP]"
echo "STEP1 run: go test -v -count=1 -timeout 60m $pkgs -run '$run'"
DISPATCH_BASE_BINARY="$base_binary" go test -v -count=1 -timeout 60m ${RT_SKIP:+-skip "$RT_SKIP"} $pkgs -run "$run"
status=$?
echo "STEP1 go test status $status"
exit $status
