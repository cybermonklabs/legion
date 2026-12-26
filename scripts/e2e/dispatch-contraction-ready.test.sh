#!/usr/bin/env bash
set -euo pipefail
set +x

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/contraction-ready.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/bin" "$scratch/fixtures"
export PATH="$scratch/bin:$PATH"
export READINESS_FIXTURES="$scratch/fixtures"
export DISPATCH_CONTRACTION_DSN='postgresql://fixture:fixture-secret@127.0.0.1/isolated_readiness'
unset DISPATCH_CONTRACTION_DSN_FILE
commit=1111111111111111111111111111111111111111
image=example.invalid/dispatch@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

cat >"$scratch/bin/kubectl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[[ $# = 6 && $1 = --context && $2 = fixture && $3 = --request-timeout=5s && $4 = get && $5 = --raw ]] || exit 91
case $6 in
  /apis/apps/v1/namespaces/fixture/deployments/example) cat "$READINESS_FIXTURES/deployment.json" ;;
  /apis/apps/v1/namespaces/fixture/replicasets) cat "$READINESS_FIXTURES/replicasets.json" ;;
  /api/v1/namespaces/fixture/pods) cat "$READINESS_FIXTURES/pods.json" ;;
  *) exit 92 ;;
esac
BASH
cat >"$scratch/bin/psql" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[[ ${PGPASSWORD:-} = fixture-secret && ${PGCONNECT_TIMEOUT:-} = 5 ]] || exit 93
[[ $1 = postgresql://fixture@127.0.0.1/isolated_readiness ]] || exit 94
shift
for argument in "$@"; do
  [[ $argument != *fixture-secret* && $argument != *postgresql://* ]] || exit 95
done
cat >/dev/null
printf 'read\n' >>"$READINESS_FIXTURES/database-reads"
if [[ -f $READINESS_FIXTURES/database-error ]]; then
  printf 'connection failed: %s\n' "$DISPATCH_CONTRACTION_DSN" >&2
  exit 2
fi
cat "$READINESS_FIXTURES/database.json"
BASH
chmod +x "$scratch/bin/kubectl" "$scratch/bin/psql"

reset_fixture() {
  rm -f -- "$READINESS_FIXTURES/database-reads" "$READINESS_FIXTURES/database-error"
  jq -n --arg commit "$commit" '{source_commit:$commit,source_path:"packages/envoy/internal/dispatch/store/key_fills.go",fills:["issues","comments"]}' >"$scratch/manifest.json"
  jq -n --arg image "$image" '{
    apiVersion:"apps/v1",kind:"Deployment",
    metadata:{name:"example",namespace:"fixture",uid:"deployment-1",resourceVersion:"101",generation:4},
    spec:{replicas:1,selector:{matchLabels:{app:"example"}},template:{spec:{containers:[{name:"dispatch",image:$image,env:[{name:"PRIVATE_SECRET",value:"must-not-be-retained"}]}]}}},
    status:{observedGeneration:4,replicas:1,updatedReplicas:1,readyReplicas:1,availableReplicas:1,unavailableReplicas:0}
  }' >"$READINESS_FIXTURES/deployment.json"
  jq -n '{apiVersion:"apps/v1",kind:"ReplicaSetList",metadata:{resourceVersion:"102"},items:[{
    metadata:{name:"example-new",namespace:"fixture",uid:"rs-new",resourceVersion:"99",ownerReferences:[{kind:"Deployment",uid:"deployment-1",controller:true}]},
    spec:{replicas:1},status:{replicas:1,readyReplicas:1,availableReplicas:1}
  }]}' >"$READINESS_FIXTURES/replicasets.json"
  jq -n --arg image "$image" '{apiVersion:"v1",kind:"PodList",metadata:{resourceVersion:"103"},items:[{
    metadata:{name:"example-new-1",namespace:"fixture",uid:"pod-new",resourceVersion:"100",labels:{app:"example"},ownerReferences:[{kind:"ReplicaSet",uid:"rs-new",controller:true}]},
    spec:{containers:[{name:"dispatch",image:$image,env:[{name:"PRIVATE_SECRET",value:"must-not-be-retained"}]}]},
    status:{phase:"Running",conditions:[{type:"Ready",status:"True"}],containerStatuses:[{name:"dispatch",image:$image,imageID:("docker-pullable://"+$image),ready:true,state:{running:{startedAt:"2026-12-25T00:00:00Z"}}}]}
  }]}' >"$READINESS_FIXTURES/pods.json"
  jq -n --arg commit "$commit" '{
    observed_at:"2026-12-25T00:00:05Z",snapshot:"10:10:",
    identity:{database_name:"isolated_readiness",database_oid:"16384",server_version:"18.1",server_version_num:"180001",in_recovery:false,transaction_read_only:"on",transaction_isolation:"repeatable read"},
    schema_migrations:["20261225163000","20261225170000"],
    server_processes:[{instance:"00000000-0000-0000-0000-000000000001",commit:$commit,started_at:"2026-12-25T00:00:00Z",heartbeat_at:"2026-12-25T00:00:03Z",heartbeat_age_seconds:2}],
    server_build_announcements:[{seq:"12",commit:$commit,announced_at:"2026-12-25T00:00:01Z",published_at:"2026-12-25T00:00:02Z"}],
    key_fills:[
      {table_name:"issues",present:true,next_block:"10",stale:"0",filled:"100",done_at:"2026-12-25T00:00:01Z"},
      {table_name:"comments",present:true,next_block:"20",stale:"0",filled:"200",done_at:"2026-12-25T00:00:02Z"}
    ]
  }' >"$READINESS_FIXTURES/database.json"
}

change_fixture() {
  local file=$1 filter=$2
  jq "$filter" "$READINESS_FIXTURES/$file.json" >"$scratch/change.json"
  mv -- "$scratch/change.json" "$READINESS_FIXTURES/$file.json"
}

probe() {
  bash "$root/scripts/e2e/dispatch-contraction-ready.sh" \
    --context fixture --namespace fixture --resource deployment/example --container dispatch \
    --expected-commit "$commit" --expected-image "$image" --fills-manifest "$scratch/manifest.json"
}

check_case() {
  local name=$1 want_status=$2 assertion=$3 status=0
  probe >"$scratch/report.json" 2>"$scratch/stderr" || status=$?
  if [[ $status != "$want_status" ]] || ! jq -e "$assertion" "$scratch/report.json" >/dev/null; then
    printf 'FAIL %s: exit %s, expected %s\n' "$name" "$status" "$want_status" >&2
    cat "$scratch/report.json" "$scratch/stderr" >&2
    exit 1
  fi
  if [[ $(cat "$scratch/report.json" "$scratch/stderr") == *fixture-secret* || $(cat "$scratch/report.json") == *must-not-be-retained* ]]; then
    printf 'FAIL %s: secret in output\n' "$name" >&2
    exit 1
  fi
  printf 'PASS %s\n' "$name"
}

reset_fixture
check_case current-fleet-complete-fills 0 '.observed_prerequisites_satisfied == true and .authorizes_contraction == false and .database.identity.database_oid == "16384" and .database.schema_migrations == ["20261225163000","20261225170000"] and .fills_manifest.source_commit == "1111111111111111111111111111111111111111" and (.fills_manifest.sha256 | length) == 64 and (.cluster.before.pods.items | length) == 1 and .cluster.before.deployment.metadata.resourceVersion == "101"'
[[ $(cat "$READINESS_FIXTURES/database-reads") = read ]] || { printf 'FAIL expected one database snapshot\n' >&2; exit 1; }

reset_fixture
change_fixture database '.server_processes += [{instance:"00000000-0000-0000-0000-000000000002",commit:"2222222222222222222222222222222222222222",started_at:"2026-12-24T23:00:00Z",heartbeat_at:"2026-12-24T23:59:05Z",heartbeat_age_seconds:60}]'
check_case stale-serving-build 1 '.observed_prerequisites_satisfied == false and .checks.registry_builds_current == false and .checks.registry_matches_serving_count == true and .checks.required_fills_complete == true'

reset_fixture
change_fixture database '.server_processes += [{instance:"old",commit:"2222222222222222222222222222222222222222",started_at:"2026-12-24T23:00:00Z",heartbeat_at:"2026-12-24T23:50:05Z",heartbeat_age_seconds:600}]'
check_case stale-serving-build-legacy-boundary 1 '.checks.registry_builds_current == false'

reset_fixture
change_fixture pods '.items[0].spec.containers[0].image = "example.invalid/dispatch@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" | .items[0].status.containerStatuses[0].imageID = "containerd://sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"'
check_case stale-pod-image 1 '.checks.pod_images_current == false and .checks.registry_builds_current == true and .checks.required_fills_complete == true'

reset_fixture
change_fixture pods '.items += [.items[0] | .metadata.name="example-old-1" | .metadata.uid="pod-old" | .metadata.deletionTimestamp="2026-12-25T00:00:04Z" | .spec.containers[0].image="example.invalid/dispatch:old"]'
check_case terminating-old-ready-pod 1 '.checks.pod_images_current == false and .checks.pods_fully_serving == false'

reset_fixture
change_fixture pods '.items += [.items[0] | .metadata.name="example-old-pending" | .metadata.uid="pod-old" | .status.phase="Pending" | .spec.containers[0].image="example.invalid/dispatch:old"]'
check_case pending-old-ready-pod 1 '.checks.pod_images_current == false and .checks.pods_fully_serving == false'

reset_fixture
change_fixture database '.key_fills[1].done_at = null'
check_case unfinished-fill 1 '.checks.required_fills_complete == false and .checks.registry_builds_current == true and .checks.pod_images_current == true'

reset_fixture
change_fixture database '.key_fills[1] = {table_name:"comments",present:false,next_block:null,stale:null,filled:null,done_at:null}'
check_case missing-fill 1 '.checks.required_fills_complete == false and (.database.key_fills | length) == 2'

reset_fixture
change_fixture database '.server_processes = []'
check_case unknown-serving-builds 1 '.checks.registry_nonempty == false'

reset_fixture
change_fixture database '.server_build_announcements[-1].commit = "2222222222222222222222222222222222222222"'
check_case stale-build-announcement 1 '.checks.latest_build_announced == false'

reset_fixture
change_fixture deployment '.status.observedGeneration = 3'
check_case unobserved-deployment-generation 1 '.checks.deployment_converged == false'

reset_fixture
change_fixture pods '.items = []'
check_case empty-serving-pods 1 '.checks.pods_fully_serving == false'

reset_fixture
printf 'error\n' >"$READINESS_FIXTURES/database-error"
status=0
probe >"$scratch/report.json" 2>"$scratch/stderr" || status=$?
[[ $status = 1 && $(cat "$scratch/stderr") != *fixture-secret* ]] || { printf 'FAIL database-error-redaction\n' >&2; exit 1; }
printf 'PASS database-error-redaction\n'

for control in empty-fill-list duplicate-fill-list; do
  reset_fixture
  if [[ $control = empty-fill-list ]]; then fills='[]'; else fills='["issues","issues"]'; fi
  jq --argjson fills "$fills" '.fills=$fills' "$scratch/manifest.json" >"$scratch/manifest-changed.json"
  mv -- "$scratch/manifest-changed.json" "$scratch/manifest.json"
  status=0
  probe >"$scratch/report.json" 2>"$scratch/stderr" || status=$?
  [[ $status = 2 && ! -f $READINESS_FIXTURES/database-reads ]] || { printf 'FAIL %s\n' "$control" >&2; exit 1; }
  printf 'PASS %s\n' "$control"
done
printf 'dispatch contraction readiness fixtures: PASS (fake Kubernetes and PostgreSQL responses; no live rollout proof)\n'
