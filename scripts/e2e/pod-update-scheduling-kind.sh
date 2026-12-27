#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
selection=$(bun "$root/scripts/e2e/pod-update-scheduling-receipts.ts" select "$@") || exit $?
if [[ $selection != mode=* ]]; then
  printf '%s\n' "$selection"
  exit 0
fi
mode='' base='' standing=''
groups=() cases=() arms=()
while IFS='=' read -r name value; do
  case $name in
    mode) mode=$value ;;
    base) base=$value ;;
    standing) standing=$value ;;
    groups) read -ra groups <<<"$value" ;;
    cases) read -ra cases <<<"$value" ;;
    arms) read -ra arms <<<"$value" ;;
    *)
      printf 'the selection names %s, which this script does not read\n' "$name" >&2
      exit 1
      ;;
  esac
done <<<"$selection"
needs_arm() { [[ " ${arms[*]} " == *" $1 "* ]]; }
needs_base() { needs_arm base || needs_arm partial; }
has_group() { [[ " ${groups[*]} " == *" $1 "* ]]; }
export TMPDIR=${TMPDIR:-${RUNNER_TEMP:?set TMPDIR to a scratch directory}}
evidence=${POD_UPDATE_SCHEDULING_EVIDENCE_DIR:-$(mktemp -d "$TMPDIR/pod-update-scheduling-evidence.XXXXXXXX")}
mkdir -p "$evidence"
for group in "${groups[@]}"; do
  if [ -e "$evidence/$group/receipt.json" ]; then
    printf 'receipt already exists: %s; use a fresh evidence directory\n' "$evidence/$group/receipt.json" >&2
    exit 1
  fi
done
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
if [ "$mode" = run ]; then
  # shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
  . "$root/scripts/e2e/lib/nats-image.sh"
fi
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

work=$(mktemp -d "$TMPDIR/pod-update-scheduling.XXXXXXXX")
cluster=legion-pod-update-$$
pg=$cluster-pg
nats=$cluster-nats
driver=$cluster-driver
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
  if [ "$mode" = run ] && ! run_passed "$status"; then
    for group in "${groups[@]}"; do
      rm -f -- "$evidence/$group/receipt.json"
    done
  fi
  if [ "$mode" = run ]; then
    docker rm -f -v "$driver" "$nats" "$pg" >/dev/null 2>&1 || true
    kind_broker_logs "$evidence/fake-broker.log"
    kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  fi
  rm -rf -- "$work"
  if [ "$mode" = build ]; then exit "$status"; fi
  local label='pod update scheduling kind e2e'
  if [ "${#groups[@]}" -eq 1 ]; then label="pod update scheduling kind group ${groups[0]}"; fi
  run_verdict "$status" \
    "$label: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$label: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || fail 'amd64 Linux is required for kind and gVisor'
tools=(go git bun tar)
if [ "$mode" = run ]; then tools+=(docker kubectl curl jq zstd sha256sum sha512sum); fi
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is not installed"
done
base_image='' standing_image=''
if [ "$mode" = run ]; then
  if [ -z "$image" ]; then
    image=$(kind_sandbox_worker_image "$head_revision") ||
      fail "No worker image for $head_revision. Use the commit-matching publication route in scripts/e2e/docs/pod-update-scheduling-kind.md or set LEGION_E2E_IMAGE to that commit's image by digest."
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
  if needs_base; then
    base_image=$(kind_sandbox_worker_image "$base") || fail "No worker image for $base. Use the pinned-revision publication route in scripts/e2e/docs/pod-update-scheduling-kind.md; a different revision's image is not accepted."
    worker_image_of "$base" "$base_image" "worker-image-version-${base:0:12}.txt"
  fi
  if needs_arm standing; then
    standing_image=$(kind_sandbox_worker_image "$standing") || fail "No worker image for $standing. Use the pinned-revision publication route in scripts/e2e/docs/pod-update-scheduling-kind.md; a different revision's image is not accepted."
    worker_image_of "$standing" "$standing_image" "worker-image-version-${standing:0:12}.txt"
  fi
fi

begin drivers
if needs_arm head; then
  CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/head.test" ./internal/daemon
fi
for commit in "$base" "$standing"; do
  if [ "$commit" = "$base" ]; then needs_base || continue; else needs_arm standing || continue; fi
  if ! git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null; then
    git -C "$root" fetch --depth 1 --no-tags origin "$commit"
  fi
done
if needs_base; then mkdir "$work/base"; fi
if needs_arm partial; then mkdir "$work/partial"; fi
if needs_arm holdgate; then mkdir "$work/holdgate"; fi
if needs_arm standing; then mkdir "$work/standing"; fi
if needs_base; then
  git -C "$root" archive "$base" | tar -C "$work/base" -xf -
fi
if needs_arm standing; then
  git -C "$root" archive "$standing" | tar -C "$work/standing" -xf -
fi
for fixture in "$root"/packages/daemon/internal/daemon/pod_update_scheduling_*_test.go; do
  case "${fixture##*/}" in pod_update_scheduling_broker_test.go | pod_update_scheduling_cache_gate_test.go) continue ;; esac
  if needs_base; then
    cp "$fixture" "$work/base/packages/daemon/internal/daemon/"
  fi
  if needs_arm standing; then
    cp "$fixture" "$work/standing/packages/daemon/internal/daemon/"
  fi
done
if needs_arm partial; then
  cp -a "$work/base/." "$work/partial/"
fi
if needs_arm holdgate; then
  tar -C "$root" --exclude=.git --exclude=.jj --exclude=.codegraph --exclude=node_modules --exclude=bazel-out --exclude=bazel-bin --exclude=out -cf - . | tar -C "$work/holdgate" -xf -
fi

bun - "$work/base" "$work/partial" "$work/holdgate" "$work/standing" <<'JS'
import {existsSync,readFileSync,writeFileSync} from "node:fs";
const [base,partial,holdgate,standing]=process.argv.slice(2);
function replaceOne(source,needle,replacement,label){
  if(source.split(needle).length!==2)throw new Error(label+": expected exactly one mutation anchor");
  return source.replace(needle,replacement);
}
for(const tree of [base,partial]){
  if(!existsSync(tree))continue;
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
}
for(const [tree,revision] of [[base,"b7563a82"],[partial,"b7563a82"],[standing,"9b6ba5cb"]]){
  if(!existsSync(tree))continue;
  const fixture=tree+"/packages/daemon/internal/daemon/";
  const live=fixture+"pod_update_scheduling_live_test.go";
  let source=readFileSync(live,"utf8");
  source=replaceOne(source,"supervise.RequestEnd{Claim: token, Reason: \"fixture ends its settled session\"}","supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: \"fixture ends its settled session\"}",revision+" supported process end");
  source=replaceOne(source,"return c.State == supervise.StateQueued && c.Locator == nil","return c.State == supervise.StateSuspended && c.Locator == nil",revision+" archived end state");
  source=replaceOne(source,"\tcfg.WorkerWakesPerMinute = 0","\tcfg.WorkerWakesPerMinute = 0\n\tcfg.Runtime.Kubernetes.IdleRelease.IdleMinutes = 0",revision+" fixture disables idle pod release");
  writeFileSync(live,source);
  const split=fixture+"pod_update_scheduling_split_test.go";
  source=readFileSync(split,"utf8");
  for(const claim of ["original","restored"]){
    source=replaceOne(source,"if _, err := r.st.PutClaim(r.ctx, "+claim+"); err != nil {","if err := r.st.PutClaim(r.ctx, "+claim+"); err != nil {",revision+" claim write "+claim);
  }
  writeFileSync(split,source);
  const runtime=fixture+"pod_update_scheduling_runtime_test.go";
  source=readFileSync(runtime,"utf8");
  source=replaceOne(source,"PodWorkspaceWork(ctx context.Context, issue string, heads []string)","PodWorkspaceWork(ctx context.Context, issue string, all bool, heads []string)",revision+" workspace reader signature");
  source=replaceOne(source,"r.real.PodWorkspaceWork(ctx, issue, heads)","r.real.PodWorkspaceWork(ctx, issue, all, heads)",revision+" workspace reader forwarding");
  source=replaceOne(source,"authorize func(context.Context) (bool, error), settle ...func(context.Context, runtime.ActRead) error) error {","authorize func(context.Context) (bool, error)) error {",revision+" issue suspender signature");
  source=replaceOne(source,"r.real.SuspendIssue(ctx, issue, tree, authorize, settle...)","r.real.SuspendIssue(ctx, issue, tree, authorize)",revision+" issue suspender forwarding");
  source=replaceOne(source,"func (r *schedulingRuntime) IssueSandbox(",`func (r *schedulingRuntime) IssuePodImage(issue string) runtime.PodImage {
	return r.real.IssuePodImage(issue)
}
func (r *schedulingRuntime) ReleaseIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error), writing func(context.Context) error) (bool, error) {
	return r.real.ReleaseIssue(ctx, issue, tree, authorize, writing)
}
func (r *schedulingRuntime) IssueSandbox(`,revision+" pod image and release delegates");
  writeFileSync(runtime,source);
}
if(existsSync(standing)){
  const live=standing+"/packages/daemon/internal/daemon/pod_update_scheduling_live_test.go";
  let source=readFileSync(live,"utf8");
  source=replaceOne(source,"ReadToken(ctx context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {\n\treturn (outboxTokens{}).ReadToken(ctx, app, owner)","ReadToken(ctx context.Context, app appauth.AppRole, owner string, repositories []string) (appauth.Lease, error) {\n\treturn (outboxTokens{}).ReadToken(ctx, app, owner, repositories)","standing token source signature");
  writeFileSync(live,source);
}
if(existsSync(partial)){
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
}
if(existsSync(holdgate)){
const pod=holdgate+"/packages/daemon/internal/daemon/podupdate.go";
let source=readFileSync(pod,"utf8");
const entry="func (s *supervision) reconcileIssuePodUpdate(";
const start=source.indexOf(entry), end=source.indexOf("\nfunc ",start+entry.length);
if(start<0 || end<0)throw new Error("new scheduling unread gate: entry disappeared");
const block=replaceOne(source.slice(start,end),"\tif drift.reading != podRead {","\tif drift.reading != podRead && !(drift.reading == podUnread && open != \"\" && clock.pastBound(group, open)) {","new scheduling unreadable-pod gate");
writeFileSync(pod,source.slice(0,start)+block+source.slice(end));
}
JS
if needs_arm base; then
  CGO_ENABLED=0 go -C "$work/base/packages/daemon" test -c -tags e2e -o "$work/base.test" ./internal/daemon
fi
if needs_arm partial; then
  CGO_ENABLED=0 go -C "$work/partial/packages/daemon" test -c -tags e2e -o "$work/partial.test" ./internal/daemon
fi
if needs_arm holdgate; then
  CGO_ENABLED=0 go -C "$work/holdgate/packages/daemon" test -c -tags e2e -o "$work/holdgate.test" ./internal/daemon
fi
if needs_arm standing; then
  CGO_ENABLED=0 go -C "$work/standing/packages/daemon" test -c -tags e2e -o "$work/standing.test" ./internal/daemon
fi
if [ "$mode" = build ]; then
  note "selected drivers built (evidence: $evidence)"
  exit 0
fi

begin cluster
if [ -z "${LEGION_E2E_KIND:-}" ]; then kind_sandbox_install_kind "$work"; fi
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
for named in "$image" "$base_image" "$standing_image"; do
  if [ -n "$named" ]; then kind_sandbox_load_image "$named"; fi
done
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
  local arm=$1 variant=$2 test=$3 db=${1}_${2} status=0 dir=$evidence/$1-$2
  local revision=$base arm_image=$base_image
  case $arm in
    head | holdgate) revision=$head_revision arm_image=$image ;;
    standing) revision=$standing arm_image=$standing_image ;;
  esac
  begin "$arm-$variant"
  mkdir -p "$dir/home" "$dir/tmp"
  local executable_hash
  local -a pipeline_status
  executable_hash=$(sha256sum "$work/$arm.test")
  printf '%s\n' "${executable_hash%% *}" >"$dir/driver-executable.sha256"
  docker exec "$pg" createdb -U postgres "$db"
  (umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/%s?sslmode=disable\n' "$pg" "$db" >"$work/driver.env")
  # shellcheck disable=SC2016
  docker run --rm --name "$driver" --network kind --cpus 2 --memory 3g --user "$(id -u):$(id -g)" \
    --entrypoint /bin/bash -v "$work:$work" -v "$evidence:$evidence" \
    -e HOME="$dir/home" -e TMPDIR="$dir/tmp" -e XDG_CACHE_HOME="$dir/tmp/cache" \
    -e LEGION_E2E_WORK="$dir" -e LEGION_E2E_ARM="$arm" -e LEGION_E2E_CASE="$variant" \
    -e LEGION_E2E_REVISION="$revision" -e LEGION_E2E_IMAGE="$arm_image" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_TEST_NATS_URL="nats://$nats:4222" -e LEGION_TEST_NATS_MONITOR_URL="http://$nats:8222" \
    --env-file "$work/driver.env" "$image" -c \
    'LEGION_E2E_STREAM_HOST=$(getent ahostsv4 "$(cat /etc/hostname)" | awk "NR==1{print \$1}"); [ -n "$LEGION_E2E_STREAM_HOST" ] || { echo "the driver container has no IPv4 address for its hostname $(cat /etc/hostname)" >&2; exit 1; }; export LEGION_E2E_STREAM_HOST; exec "$1" -test.v -test.count=1 -test.timeout=60m -test.run "^$2$"' \
    scheduling-driver "$work/$arm.test" "$test" 2>&1 | tee "$dir/driver.log" || {
      pipeline_status=("${PIPESTATUS[@]}")
      status=${pipeline_status[0]}
      if [ "${pipeline_status[1]}" -ne 0 ]; then
        note "$arm-$variant: tee could not retain the complete driver log"; failed=1
      fi
    }
  printf '%s\n' "$status" >"$dir/driver.status"
  kind_k -n legion logs --all-containers --prefix --tail=2000 --max-log-requests=50 -l legion.dev/project >"$dir/pods.log" 2>&1 ||
    note "$arm-$variant: kubectl could not read every pod's logs; $dir/pods.log keeps what it read"
  bun "$root/scripts/e2e/pod-update-scheduling-receipts.ts" validate-case "$arm-$variant" "$dir/driver.status" "$dir/driver.log" ||
    failed=1
  kind_k -n legion delete sandboxes --all --wait=true --timeout=300s
  kind_k -n legion delete persistentvolumeclaims --all --wait=true --timeout=300s
}

for selected in "${cases[@]}"; do
  IFS=: read -r arm variant test <<<"$selected"
  run_case "$arm" "$variant" "$test"
done

if has_group head-main-unanswered; then
  begin report
  if [ -f "$evidence/head-main/cohort.json" ] && [ -f "$evidence/head-unanswered/cohort.json" ]; then
    jq -s '.[0] as $main | $main + {claims: (.[0].claims + .[1].claims), rounds: (.[0].rounds + .[1].rounds), snapshots: (.[0].snapshots + .[1].snapshots), observedAt: .[1].observedAt}' \
      "$evidence/head-main/cohort.json" "$evidence/head-unanswered/cohort.json" >"$evidence/cohort.json"
    bun "$root/scripts/e2e/pod-update-scheduling-report.ts" report "$evidence/cohort.json" | tee "$evidence/report.log" ||
      { note 'the report on the captured main and U cohort did not PASS'; failed=1; }
    bun "$root/scripts/e2e/pod-update-scheduling-report.ts" controls "$evidence/cohort.json" | tee "$evidence/report-controls.log" ||
      { note 'the report controls did not PASS'; failed=1; }
  else
    note 'captured main and U cohorts are required for the report and its controls'; failed=1
  fi
fi
begin verdict
[ "$failed" -eq 0 ] || exit 1
for group in "${groups[@]}"; do
  bun "$root/scripts/e2e/pod-update-scheduling-receipts.ts" write "$evidence" "$group" "$head_revision" "$image" "$base_image" "$standing_image"
done
run_end
