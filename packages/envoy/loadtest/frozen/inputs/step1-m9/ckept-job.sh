# c-kept's named cases at the ref, with the base's objects fetched and the base server built from
# $RT_SECOND_ROOT with the head's node-visibility test-hook route laid over it (the base holds no
# such route). Run at the repository root. $1: the -run regex; $2: the base, whose objects are
# fetched from $RT_SECOND_ROOT.
run=$1
BASE=$2
root=$PWD
base_binary="${TEST_TMPDIR:?}/base-dispatch"
echo "STEP1 head tree: $(git rev-parse HEAD); base tree: $(git -C "$RT_SECOND_ROOT" rev-parse HEAD)"
echo "STEP1 DISPATCH_TEST_DATABASE_URL ${DISPATCH_TEST_DATABASE_URL:+set} BROKER_TEST_DATABASE_URL ${BROKER_TEST_DATABASE_URL:+set}"
git -c safe.directory='*' fetch -q --depth=1 "$RT_SECOND_ROOT" HEAD || exit 3
git cat-file -e "$BASE^{commit}" || exit 3
echo "STEP1 base objects fetched: $BASE"
overlay='packages/envoy/internal/dispatch/api/route_api_v1_~test_node-visibility+post.go'
[ ! -e "$RT_SECOND_ROOT/$overlay" ] || { echo "STEP1 base overlay: $overlay is present at the base"; exit 3; }
printf '%s  %s\n' ae65ee0464a4b546f9046c1a1be22281fa76c8226c7965a8641f7352d3ccc681 "$root/$overlay" | sha256sum -c - || exit 3
cp "$root/$overlay" "$RT_SECOND_ROOT/$overlay" || exit 3
echo "STEP1 base overlay: $overlay, absent at $BASE, sha256 ae65ee0464a4b546f9046c1a1be22281fa76c8226c7965a8641f7352d3ccc681, laid over it"
(cd "$RT_SECOND_ROOT/packages/envoy" && go build -o "$base_binary" ./cmd/dispatch) || exit 3
rm "$RT_SECOND_ROOT/$overlay" || exit 3
[ -z "$(git -c safe.directory='*' -C "$RT_SECOND_ROOT" status --porcelain)" ] || { echo "STEP1 base tree not restored"; exit 3; }
echo "STEP1 base binary: $(sha256sum "$base_binary")"
cd "$root/packages/envoy" || exit 3
echo "STEP1 pg_dump: $(pg_dump --version); pg_restore: $(pg_restore --version); psql: $(psql --version)"
pkgs="./internal/dispatch/refs/ ./internal/dispatch/api/ ./internal/dispatch/docs/ ./internal/dispatch/store/"
RT_SKIP=$(python3 /work/rt-skips.py $pkgs) || exit 3
echo "STEP1 RT_SKIP=[$RT_SKIP]"
echo "STEP1 run: go test -v -count=1 -timeout 60m $pkgs -run '$run'"
status=0
LEGION_BASE_SHA=$BASE DISPATCH_MIGRATION_BASE=$BASE DISPATCH_BASE_BINARY="$base_binary" \
	go test -v -count=1 -timeout 60m ${RT_SKIP:+-skip "$RT_SKIP"} $pkgs -run "$run" || status=1
echo "STEP1 go test status $status"
echo "STEP1 job status $status"
exit $status
