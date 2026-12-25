#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export TMPDIR=${TMPDIR:-${RUNNER_TEMP:?set TMPDIR to a scratch directory}}
evidence=${POD_UPDATE_SCHEDULING_EVIDENCE_DIR:-$(mktemp -d "$TMPDIR/pod-update-scheduling-evidence.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

work=$(mktemp -d "$TMPDIR/pod-update-scheduling.XXXXXXXX")
cluster=legion-pod-update-$$
pg=$cluster-pg
nats=$cluster-nats
driver=$cluster-driver
base=b7563a8277b6f7c0f422231635dc920d5f053ce0
standing=9b6ba5cb924b896dee803de008261bf209a4629a
head_revision=$(git -C "$root" rev-parse HEAD)
image=${LEGION_E2E_IMAGE:-}
failed=0
check=prerequisites
started=$SECONDS
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
export GOCACHE=$work/cache/go-build GOMODCACHE=$work/cache/go-mod
export GOFLAGS=-modcacherw
mkdir -p "$GOCACHE" "$GOMODCACHE"
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
begin() { check=$1; printf '== %s\n' "$check"; }
cleanup() {
  local status=$?
  docker rm -f -v "$driver" "$nats" "$pg" >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  rm -rf -- "$work"
  run_verdict "$status" \
    "pod update scheduling kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "pod update scheduling kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || fail 'amd64 Linux is required for kind and gVisor'
for tool in docker go git kubectl curl jq bun tar zstd sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not installed"
done
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$head_revision") ||
    fail "No worker image for $head_revision. Dispatch worker-image-build.yaml on a ref at that commit or set LEGION_E2E_IMAGE to its image by digest."
fi
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail 'LEGION_E2E_IMAGE must be <worker image>@sha256:<64 hex>'
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail 'GNU tar with --zstd is required'
if [ -n "${LEGION_E2E_KIND:-}" ]; then command -v "$kind_bin" >/dev/null || fail "$kind_bin is not installed"; fi
worker_image_of() {
  local revision=$1 named=$2 file=$3 version build
  docker pull "$named" >/dev/null
  version=$(docker run --rm --entrypoint /opt/legion/bin/legion "$named" version)
  IFS= read -r build <<<"$version"
  [[ $build == "legion "*" commit $revision" ]] ||
    fail "the worker image $named must be built from $revision; it reports: $build"
  printf '%s\n' "$version" >"$evidence/$file"
}
worker_image_of "$head_revision" "$image" worker-image-version.txt
base_image=$(kind_sandbox_worker_image "$base") || fail "No worker image for $base. Dispatch worker-image-build.yaml on a ref at that commit."
standing_image=$(kind_sandbox_worker_image "$standing") || fail "No worker image for $standing. Dispatch worker-image-build.yaml on a ref at that commit."
worker_image_of "$base" "$base_image" "worker-image-version-${base:0:12}.txt"
worker_image_of "$standing" "$standing_image" "worker-image-version-${standing:0:12}.txt"

begin drivers
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/head.test" ./internal/daemon
for commit in "$base" "$standing"; do
  if ! git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null; then
    git -C "$root" fetch --depth 1 --no-tags origin "$commit"
  fi
done
mkdir "$work/base" "$work/partial" "$work/holdgate" "$work/standing"
git -C "$root" archive "$base" | tar -C "$work/base" -xf -
git -C "$root" archive "$standing" | tar -C "$work/standing" -xf -
for fixture in "$root"/packages/daemon/internal/daemon/pod_update_scheduling_*_test.go; do
  case "${fixture##*/}" in pod_update_scheduling_broker_test.go | pod_update_scheduling_cache_gate_test.go) continue ;; esac
  cp "$fixture" "$work/base/packages/daemon/internal/daemon/"
  cp "$fixture" "$work/standing/packages/daemon/internal/daemon/"
done
cp -a "$work/base/." "$work/partial/"
tar -C "$root" --exclude=.git --exclude=.jj --exclude=.codegraph --exclude=node_modules --exclude=bazel-out --exclude=bazel-bin --exclude=out -cf - . | tar -C "$work/holdgate" -xf -

bun - "$work/base" "$work/partial" "$work/holdgate" "$work/standing" <<'JS'
import {readFileSync,writeFileSync} from "node:fs";
const [base,partial,holdgate,standing]=process.argv.slice(2);
function replaceOne(source,needle,replacement,label){
  if(source.split(needle).length!==2)throw new Error(label+": expected exactly one mutation anchor");
  return source.replace(needle,replacement);
}
for(const tree of [base,partial]){
  const daemon=tree+"/packages/daemon/internal/daemon/daemon.go";
  let source=readFileSync(daemon,"utf8");
  source=replaceOne(source,"type overrides struct {",`type overrides struct {
    sandboxOptions func(*sandbox.Options)
    wrapRuntime func(runtime.Runtime) runtime.Runtime`,"base override seams");
  source=replaceOne(source,"\ts.reportCapabilities()\n\tif workflow != nil {",`\tif o.wrapRuntime != nil {
    s.runtime = o.wrapRuntime(s.runtime)
    s.supervisor.deps.Runtime = s.runtime
  }
\ts.reportCapabilities()
\tif workflow != nil {`,"post-probe wrapper seam");
  writeFileSync(daemon,source);
  const kube=tree+"/packages/daemon/internal/daemon/kubernetes.go";
  source=readFileSync(kube,"utf8");
  source=replaceOne(source,"\topts := reads.opts",`\topts := reads.opts
  if o.sandboxOptions != nil { o.sandboxOptions(&opts) }`,"Sandbox agent seam");
  source=replaceOne(source,"\t\treturn sandboxed.ProbeImage(ctx, boot.probe)\n\t}\n\treturn nil\n}",`\t\treturn sandboxed.ProbeImage(ctx, boot.probe)
\t}
\tif o.probe != nil { p.probe = o.probe }
\treturn nil
}`,"image probe stand-in seam");
  writeFileSync(kube,source);
  const fixture=tree+"/packages/daemon/internal/daemon/pod_update_scheduling_holds_test.go";
  source=readFileSync(fixture,"utf8");
  source=replaceOne(source,"r.st.PausePodHoldsSince(r.ctx, r.cfg.Project, since, now, []string{issue})","r.st.PausePodHoldsSince(r.ctx, r.cfg.Project, since, now, nil, []string{issue})","base store read signature");
  writeFileSync(fixture,source);
}
const live=standing+"/packages/daemon/internal/daemon/pod_update_scheduling_live_test.go";
let tokens=readFileSync(live,"utf8");
tokens=replaceOne(tokens,"ReadToken(ctx context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {\n\treturn (outboxTokens{}).ReadToken(ctx, app, owner)","ReadToken(ctx context.Context, app appauth.AppRole, owner string, repositories []string) (appauth.Lease, error) {\n\treturn (outboxTokens{}).ReadToken(ctx, app, owner, repositories)","standing token source signature");
writeFileSync(live,tokens);
const daemon=partial+"/packages/daemon/internal/daemon/daemon.go";
let source=readFileSync(daemon,"utf8");
source=replaceOne(source,"\t\ts.reconcilePodUpdates(ctx, claims)","", "remove shared-sweep scheduling");
source=replaceOne(source,"func (s *supervision) reconcileOrphans(ctx context.Context) {",`func (s *supervision) reconcileOrphans(ctx context.Context) {
  worker := store.ForConcurrentWorker(ctx)
  s.wg.Add(1)
  go func() {
    defer s.wg.Done()
    ticker := time.NewTicker(s.plan.orphanSweep)
    defer ticker.Stop()
    for {
      select { case <-worker.Done(): return; case <-ticker.C: }
      claims, err := s.sweepClaims(worker)
      if err == nil { s.reconcilePodUpdates(worker, claims) }
    }
  }()`,"partial-fix scheduling loop");
writeFileSync(daemon,source);
const pod=holdgate+"/packages/daemon/internal/daemon/podupdate.go";
source=readFileSync(pod,"utf8");
for(const name of ["completePodUpdate","replacePodForRound"]){
  const entry="func (s *supervision) "+name+"(";
  const start=source.indexOf(entry), end=source.indexOf("\nfunc ",start+entry.length);
  if(start<0 || end<0)throw new Error("new scheduling hold gate: "+name+" entry disappeared");
  const gate="\treading := readReplacement(live, round, clock)";
  const block=replaceOne(source.slice(start,end),gate,gate+`
  if clock.pastBound(live, round) && len(heldClaims(live, round, clock)) > 0 {
    reading.wait = replacementReady
    reading.through, _ = podProcess(live, round)
  }`,name+" preserved hold gate");
  source=source.slice(0,start)+block+source.slice(end);
}
writeFileSync(pod,source);
JS
CGO_ENABLED=0 go -C "$work/base/packages/daemon" test -c -tags e2e -o "$work/base.test" ./internal/daemon
CGO_ENABLED=0 go -C "$work/partial/packages/daemon" test -c -tags e2e -o "$work/partial.test" ./internal/daemon
CGO_ENABLED=0 go -C "$work/holdgate/packages/daemon" test -c -tags e2e -o "$work/holdgate.test" ./internal/daemon
CGO_ENABLED=0 go -C "$work/standing/packages/daemon" test -c -tags e2e -o "$work/standing.test" ./internal/daemon

begin cluster
if [ -z "${LEGION_E2E_KIND:-}" ]; then kind_sandbox_install_kind "$work"; fi
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
for named in "$image" "$base_image" "$standing_image"; do kind_sandbox_load_image "$named"; done
kind_broker_start "$root" "$work" "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
docker run -d --name "$pg" --network kind --cpus 2 --memory 2g --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" >/dev/null
docker run -d --name "$nats" --network kind --cpus 1 --memory 512m "$nats_image" -js -m 8222 >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null || fail 'Postgres did not become ready'

run_case() {
  local arm=$1 variant=$2 test=$3 db=${1}_${2} status=0 dir=$evidence/$1-$2 missing
  local revision=$base arm_image=$base_image
  case $arm in
    head | holdgate) revision=$head_revision arm_image=$image ;;
    standing) revision=$standing arm_image=$standing_image ;;
  esac
  begin "$arm-$variant"
  mkdir -p "$dir/home" "$dir/tmp"
  docker exec "$pg" createdb -U postgres "$db"
  (umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/%s?sslmode=disable\n' "$pg" "$db" >"$work/driver.env")
  # shellcheck disable=SC2016
  docker run --rm --name "$driver" --network kind --cpus 2 --memory 3g --user "$(id -u):$(id -g)" \
    --entrypoint /bin/bash -v "$work:$work" -v "$evidence:$evidence" \
    -e HOME="$dir/home" -e TMPDIR="$dir/tmp" -e XDG_CACHE_HOME="$dir/tmp/cache" \
    -e LEGION_E2E_WORK="$dir" -e LEGION_E2E_CASE="$variant" \
    -e LEGION_E2E_REVISION="$revision" -e LEGION_E2E_IMAGE="$arm_image" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_TEST_NATS_URL="nats://$nats:4222" -e LEGION_TEST_NATS_MONITOR_URL="http://$nats:8222" \
    --env-file "$work/driver.env" "$image" -c \
    'LEGION_E2E_STREAM_HOST=$(getent ahostsv4 "$(cat /etc/hostname)" | awk "NR==1{print \$1}"); [ -n "$LEGION_E2E_STREAM_HOST" ] || { echo "the driver container has no IPv4 address for its hostname $(cat /etc/hostname)" >&2; exit 1; }; export LEGION_E2E_STREAM_HOST; exec "$1" -test.v -test.count=1 -test.timeout=60m -test.run "^$2$"' \
    scheduling-driver "$work/$arm.test" "$test" 2>&1 | tee "$dir/driver.log" || status=$?
  kind_k -n legion logs --all-containers --prefix --tail=2000 --max-log-requests=50 -l legion.dev/project >"$dir/pods.log" 2>&1 ||
    note "$arm-$variant: kubectl could not read every pod's logs; $dir/pods.log keeps what it read"
  grep -Fq 'IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime' "$dir/driver.log" ||
    { note "$arm-$variant: the driver log shows no run of the image-probe stand-in"; failed=1; }
  if [ "$arm" = head ]; then
    if [ "$status" -ne 0 ]; then
      note "the head driver exited $status"; failed=1
    elif ! missing=$(go_tests_passed "$dir/driver.log" "$test"); then
      note "the head driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test"; failed=1
    fi
  else
    if [ "$status" -eq 0 ] || ! grep -Fq 'OBSERVATIONS-COMPLETE' "$dir/driver.log"; then
      note "$arm control failed to reach its assertion boundary (status $status)"; failed=1
    fi
    case $arm in
      holdgate)
        grep -Fq 'FAIL hold-crossed/holding:' "$dir/driver.log" || { note 'hold control did not reject crossing H'; failed=1; }
        ;;
      standing)
        grep -Eq 'FAIL within-30s/ask/.*sched-40-tester:' "$dir/driver.log" || { note "standing control did not miss C's ask deadline by 30 s"; failed=1; }
        grep -Fq 'FAIL within-30s/call/SCHED-40:' "$dir/driver.log" || { note "standing control did not miss Q's decision deadline by 30 s"; failed=1; }
        ;;
      *)
        grep -Fq 'Q-BOUND-OBSERVED' "$dir/driver.log" || { note 'control omitted Q bound observation'; failed=1; }
        grep -Eq 'FAIL ask-(row|deadline)/.*sched-2-tester:' "$dir/driver.log" || { note 'control did not reject missing or late Q C enqueue'; failed=1; }
        grep -Fq 'FAIL decided-by-deadline/SCHED-2:' "$dir/driver.log" || { note 'control did not reject Q decision deadline'; failed=1; }
        if [ "$arm" = base ]; then
          grep -Eq 'FAIL ask-(row|deadline)/.*sched-1-tester:' "$dir/driver.log" || { note 'base did not reject missing or late P C enqueue'; failed=1; }
          grep -Fq 'FAIL decided-before-bound/SCHED-1:' "$dir/driver.log" || { note 'base did not reject missing or late P decision'; failed=1; }
        fi
        ;;
    esac
  fi
  kind_k -n legion delete sandboxes --all --wait=true --timeout=300s
  kind_k -n legion delete persistentvolumeclaims --all --wait=true --timeout=300s
}

run_case head main TestPodUpdateSchedulingLive
run_case head records TestPodUpdateSchedulingRecordsLive
for variant in gone fallback restart nearbound holding noprocess unread split pause; do
  run_case head "$variant" TestPodUpdateSchedulingHoldsLive
done
run_case base main TestPodUpdateSchedulingLive
run_case partial main TestPodUpdateSchedulingLive
run_case holdgate holding TestPodUpdateSchedulingHoldsLive
run_case standing records TestPodUpdateSchedulingRecordsLive

begin report
if [ -f "$evidence/head-main/cohort.json" ] && [ -f "$evidence/head-holding/cohort.json" ]; then
  jq -s '.[0] as $main | $main + {claims: (.[0].claims + .[1].claims), rounds: (.[0].rounds + .[1].rounds), observedAt: .[1].observedAt}' \
    "$evidence/head-main/cohort.json" "$evidence/head-holding/cohort.json" >"$evidence/cohort.json"
  bun "$root/scripts/e2e/pod-update-scheduling-report.ts" report "$evidence/cohort.json" | tee "$evidence/report.log" ||
    { note 'the report on the captured main and H cohort did not PASS'; failed=1; }
  bun "$root/scripts/e2e/pod-update-scheduling-report.ts" controls "$evidence/cohort.json" | tee "$evidence/report-controls.log" ||
    { note 'the report controls did not PASS'; failed=1; }
else
  note 'captured main and H cohorts are required for the report and its controls'; failed=1
fi
begin verdict
[ "$failed" -eq 0 ] || exit 1
run_end
