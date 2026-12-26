#!/usr/bin/env bash
set +x
set -euo pipefail

usage() {
  cat <<'USAGE'
Usage: dispatch-contraction-ready.sh --context CONTEXT --namespace NAMESPACE
  --resource deployment/NAME --container NAME --expected-commit FULL_COMMIT
  --expected-image REPOSITORY@sha256:DIGEST --fills-manifest FILE

Set exactly one of DISPATCH_CONTRACTION_DSN_FILE or DISPATCH_CONTRACTION_DSN.
The database must be the application's primary, never the shared sessions database.
The manifest is JSON: {"source_commit":"FULL_COMMIT","source_path":"PATH","fills":["TABLE",...]}
Prints JSON observations and checks. Exit 0 means the observed prerequisites hold,
not that contraction is authorized. Exit 1 refuses; exit 2 rejects the input.
USAGE
}

input_error() { printf 'FAIL inputs: %s\n' "$1" >&2; exit 2; }
observation_error() {
  local label=$1 log=${2:-}
  if [[ -n $log && -s $log ]]; then
    sed -E 's#postgres(ql)?://[^[:space:]]*#<database-url>#g' -- "$log" >&2
  fi
  printf 'FAIL %s: observation unavailable; contraction is not authorized\n' "$label" >&2
  exit 1
}

context='' namespace='' resource='' container='' expected_commit='' expected_image='' manifest_path=''
while (( $# )); do
  if [[ $1 = --help ]]; then usage; exit 0; fi
  (( $# >= 2 )) || input_error 'each option needs a value'
  case $1 in
    --context) [[ -z $context ]] || input_error 'duplicate --context'; context=$2 ;;
    --namespace) [[ -z $namespace ]] || input_error 'duplicate --namespace'; namespace=$2 ;;
    --resource) [[ -z $resource ]] || input_error 'duplicate --resource'; resource=$2 ;;
    --container) [[ -z $container ]] || input_error 'duplicate --container'; container=$2 ;;
    --expected-commit) [[ -z $expected_commit ]] || input_error 'duplicate --expected-commit'; expected_commit=$2 ;;
    --expected-image) [[ -z $expected_image ]] || input_error 'duplicate --expected-image'; expected_image=$2 ;;
    --fills-manifest) [[ -z $manifest_path ]] || input_error 'duplicate --fills-manifest'; manifest_path=$2 ;;
    *) input_error 'unknown option' ;;
  esac
  shift 2
done
[[ -n $context && $context != -* && -n $namespace && -n $resource && -n $container && -n $manifest_path ]] || input_error 'context, namespace, resource, container and fills manifest are required'
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ && $container =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ && $resource =~ ^deployment/[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || input_error 'expected a namespace, container and deployment/NAME'
[[ $expected_commit =~ ^[0-9a-f]{40}$ ]] || input_error 'expected commit must be a full lowercase Git commit'
[[ $expected_image =~ ^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[0-9a-f]{64}$ ]] || input_error 'expected image must name a repository and immutable sha256 digest'
for tool in kubectl psql jq sha256sum date mktemp sed; do
  command -v "$tool" >/dev/null || input_error 'a required tool is absent; see --help and the script guide'
done
[[ -f $manifest_path && -r $manifest_path ]] || input_error 'fills manifest must be a readable file'
[[ -z ${DISPATCH_CONTRACTION_DSN_FILE:-} || -z ${DISPATCH_CONTRACTION_DSN:-} ]] || input_error 'set only one database input'
if [[ -n ${DISPATCH_CONTRACTION_DSN_FILE:-} ]]; then
  [[ -f $DISPATCH_CONTRACTION_DSN_FILE && -r $DISPATCH_CONTRACTION_DSN_FILE ]] || input_error 'database input file must be readable'
  dsn=$(<"$DISPATCH_CONTRACTION_DSN_FILE")
else
  dsn=${DISPATCH_CONTRACTION_DSN:-}
fi
[[ -n $dsn ]] || input_error 'an explicit application database input is required'
[[ $dsn != "${OMP_SESSION_SQL_DSN:-}" ]] || input_error 'the shared sessions database is forbidden'
if [[ -n ${OMP_SESSION_SQL_DSN_FILE:-} && -r $OMP_SESSION_SQL_DSN_FILE ]]; then
  session_dsn=$(<"$OMP_SESSION_SQL_DSN_FILE")
  [[ $dsn != "$session_dsn" ]] || input_error 'the shared sessions database is forbidden'
  unset session_dsn
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR/../../packages/envoy/scripts/lib source=../../packages/envoy/scripts/lib/pg-url.sh
. "$root/packages/envoy/scripts/lib/pg-url.sh"
pg_url_without_password "$dsn" >/dev/null || input_error 'database input must be a valid PostgreSQL URL'

umask 077
scratch=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-contraction-ready.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
cp -- "$manifest_path" "$scratch/fills-manifest.json"
jq -e '
  type == "object" and
  (.source_commit | type == "string" and test("^[0-9a-f]{40}$")) and
  (.source_path | type == "string" and length > 0) and
  (.fills | type == "array" and length > 0 and
    all(.[]; type == "string" and test("^[a-z][a-z0-9_]*$")) and (unique | length) == length)
' "$scratch/fills-manifest.json" >/dev/null 2>&1 ||
  input_error 'manifest needs source provenance and a nonempty, duplicate-free table list'
manifest=$(jq -c '{source_commit,source_path,fills}' "$scratch/fills-manifest.json")
manifest_sha=$(sha256sum "$scratch/fills-manifest.json")
manifest_sha=${manifest_sha%% *}
fills=$(jq -c '.fills' <<<"$manifest")
live_window=$(sed -n 's/^[[:space:]]*LiveWindow = \([0-9]\{1,\}\) \* time\.Second$/\1/p' \
  "$root/packages/envoy/internal/dispatch/processes/processes.go")
legacy_minutes=$(sed -n 's/^const OwnerLockLegacyWindow = \([0-9]\{1,\}\) \* time\.Minute$/\1/p' \
  "$root/packages/envoy/internal/dispatch/store/ownerlock.go")
[[ $live_window =~ ^[1-9][0-9]*$ && $legacy_minutes =~ ^[1-9][0-9]*$ ]] ||
  input_error 'could not read processes.LiveWindow and store.OwnerLockLegacyWindow from the Dispatch source'
legacy_window=$((legacy_minutes * 60))
started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
started_seconds=$SECONDS

kube_read() {
  local label=$1 kind=$2 path=$3 filter=$4 began ended
  shift 4
  local log="$scratch/$label-$kind.err"
  : >"$log"
  began=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  if ! kubectl --context "$context" --request-timeout=5s get --raw "$path" 2>>"$log" |
    jq -e "$@" "$filter" >"$scratch/$label-$kind.json" 2>>"$log"; then observation_error "$kind" "$log"; fi
  ended=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  jq -n --arg start "$began" --arg end "$ended" '{started_at:$start,completed_at:$end}' >"$scratch/$label-$kind-read.json"
}

observe_cluster() {
  local label=$1 deployment_uid
  kube_read "$label" deployment "/apis/apps/v1/namespaces/$namespace/deployments/${resource#deployment/}" '{
      apiVersion,kind,metadata:(.metadata | {name,namespace,uid,resourceVersion,generation,deletionTimestamp}),
      spec:{replicas:.spec.replicas,selector:.spec.selector,template:{spec:{containers:[.spec.template.spec.containers[]? | select(.name == $container) | {name,image}]}}},
      status:(.status | {observedGeneration,replicas,updatedReplicas,readyReplicas,availableReplicas,unavailableReplicas})
    }' --arg container "$container"
  deployment_uid=$(jq -er '.metadata.uid | select(type == "string" and length > 0)' "$scratch/$label-deployment.json") || observation_error deployment-identity
  kube_read "$label" replicasets "/apis/apps/v1/namespaces/$namespace/replicasets" '{
      apiVersion,kind,metadata:{resourceVersion:.metadata.resourceVersion},
      items:[.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Deployment" and .uid == $uid and .controller == true)) | {
        metadata:(.metadata | {name,namespace,uid,resourceVersion,ownerReferences}),
        spec:{replicas:.spec.replicas,containers:[.spec.template.spec.containers[]? | select(.name == $container) | {name,image}]},
        status:(.status | {replicas,readyReplicas,availableReplicas})
      }]} | .items |= sort_by(.metadata.uid)
    ' --arg uid "$deployment_uid" --arg container "$container"
  kube_read "$label" pods "/api/v1/namespaces/$namespace/pods" '
      def matches($selector; $labels):
        all(($selector.matchLabels // {} | to_entries)[]; . as $label | $labels[$label.key] == $label.value) and
        all(($selector.matchExpressions // [])[]; . as $expression |
          if .operator == "In" then ($labels | has($expression.key)) and any(.values[]; . == $labels[$expression.key])
          elif .operator == "NotIn" then all(.values[]; . != $labels[$expression.key])
          elif .operator == "Exists" then $labels | has($expression.key)
          elif .operator == "DoesNotExist" then $labels | has($expression.key) | not
          else false end);
      [$replicasets[0].items[].metadata.uid] as $owners |
      {apiVersion,kind,metadata:{resourceVersion:.metadata.resourceVersion},items:[.items[] |
        select(matches($deployment[0].spec.selector; .metadata.labels // {}) or
          any(.metadata.ownerReferences[]?; .kind == "ReplicaSet" and .controller == true and (.uid as $uid | $owners | index($uid)) != null)) |
        {metadata:(.metadata | {name,namespace,uid,resourceVersion,deletionTimestamp,labels,ownerReferences}),
         spec:{containers:[.spec.containers[]? | select(.name == $container) | {name,image}]},
         status:{phase:.status.phase,conditions:[.status.conditions[]? | select(.type == "Ready" or .type == "ContainersReady") | {type,status}],
           containerStatuses:[.status.containerStatuses[]? | select(.name == $container) | {name,image,imageID,ready,restartCount,state}]}}
      ]} | .items |= sort_by(.metadata.uid)
    ' --arg container "$container" --slurpfile deployment "$scratch/$label-deployment.json" --slurpfile replicasets "$scratch/$label-replicasets.json"
  jq -n --slurpfile d "$scratch/$label-deployment.json" --slurpfile r "$scratch/$label-replicasets.json" --slurpfile p "$scratch/$label-pods.json" \
    --slurpfile dr "$scratch/$label-deployment-read.json" --slurpfile rr "$scratch/$label-replicasets-read.json" --slurpfile pr "$scratch/$label-pods-read.json" \
    '{deployment:$d[0],replicasets:$r[0],pods:$p[0],reads:{deployment:$dr[0],replicasets:$rr[0],pods:$pr[0]}}' >"$scratch/$label.json"
}

observe_cluster before
if ! PGCONNECT_TIMEOUT=5 PGAPPNAME=dispatch-contraction-ready pg_url_run "$dsn" psql -X -q -t -A -v ON_ERROR_STOP=1 -v required_fills="$fills" -f - >"$scratch/database.json" 2>"$scratch/database.err" <<'SQL'
begin transaction isolation level repeatable read read only;
set local statement_timeout = '5s';
set local lock_timeout = '1s';
set local idle_in_transaction_session_timeout = '5s';
set local search_path = pg_catalog, public;
set local timezone = 'UTC';
with required as (
  select jsonb_array_elements_text(:'required_fills'::jsonb) as table_name
)
select jsonb_build_object(
  'observed_at', to_char(transaction_timestamp() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
  'snapshot', pg_current_snapshot()::text,
  'identity', jsonb_build_object(
    'database_name', current_database(),
    'database_oid', (select oid::text from pg_database where datname = current_database()),
    'server_version', current_setting('server_version'),
    'server_version_num', current_setting('server_version_num'),
    'in_recovery', pg_is_in_recovery(),
    'transaction_read_only', current_setting('transaction_read_only'),
    'transaction_isolation', current_setting('transaction_isolation')
  ),
  'schema_migrations', coalesce((select jsonb_agg(version::text order by version) from public.schema_migrations), '[]'::jsonb),
  'server_processes', coalesce((select jsonb_agg(jsonb_build_object(
    'instance', instance::text, 'commit', commit, 'started_at', started_at, 'heartbeat_at', heartbeat_at,
    'heartbeat_age_seconds', extract(epoch from clock_timestamp() - heartbeat_at)
  ) order by started_at, instance) from public.server_processes), '[]'::jsonb),
  'server_build_announcements', coalesce((select jsonb_agg(jsonb_build_object(
    'seq', seq::text, 'commit', commit, 'announced_at', announced_at, 'published_at', published_at
  ) order by seq) from public.server_build_announcements), '[]'::jsonb),
  'key_fills', (select jsonb_agg(jsonb_build_object(
    'table_name', required.table_name, 'present', fills.table_name is not null,
    'next_block', fills.next_block::text, 'stale', fills.stale::text, 'filled', fills.filled::text, 'done_at', fills.done_at
  ) order by required.table_name) from required left join public.key_fills fills using (table_name))
);
commit;
SQL
then observation_error database "$scratch/database.err"; fi
unset dsn
observe_cluster after
completed_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
elapsed=$((SECONDS - started_seconds))

if ! jq -n --arg context "$context" --arg namespace "$namespace" --arg resource "$resource" --arg container "$container" \
  --arg commit "$expected_commit" --arg image "$expected_image" --arg started "$started_at" --arg completed "$completed_at" \
  --argjson elapsed "$elapsed" --argjson manifest "$manifest" --arg manifest_sha "$manifest_sha" \
  --argjson live_window "$live_window" --argjson legacy_window "$legacy_window" \
  --slurpfile before "$scratch/before.json" --slurpfile after "$scratch/after.json" --slurpfile database "$scratch/database.json" '
  def candidates: [.pods.items[] | select(
    (.status.phase != "Succeeded" and .status.phase != "Failed") or
    any(.status.conditions[]; .type == "Ready" and .status == "True") or
    any(.status.containerStatuses[]; .state.running != null))];
  def nonempty: type == "string" and length > 0;
  def ready: .status.phase == "Running" and .metadata.deletionTimestamp == null and
    any(.status.conditions[]; .type == "Ready" and .status == "True") and
    (.status.containerStatuses | length == 1 and all(.[]; .ready == true and .state.running != null));
  def converged:
    .deployment as $d | $d.spec.replicas as $n |
    ($n | type == "number" and . > 0 and floor == .) and
    $d.metadata.deletionTimestamp == null and
    $d.status.observedGeneration == $d.metadata.generation and
    $d.status.replicas == $n and $d.status.updatedReplicas == $n and
    $d.status.readyReplicas == $n and $d.status.availableReplicas == $n and
    ($d.status.unavailableReplicas // 0) == 0;
  def inventory_known:
    [.replicasets.items[].metadata.uid] as $owners |
    .deployment.kind == "Deployment" and .deployment.metadata.namespace == $namespace and
    .deployment.metadata.name == ($resource | ltrimstr("deployment/")) and
    (.deployment.metadata.uid | nonempty) and (.deployment.metadata.resourceVersion | nonempty) and
    (.replicasets.metadata.resourceVersion | nonempty) and (.pods.metadata.resourceVersion | nonempty) and
    (.replicasets.items | length > 0) and
    all(.replicasets.items[]; .metadata.namespace == $namespace and (.metadata.resourceVersion | nonempty)) and
    all(candidates[]; .metadata.namespace == $namespace and (.metadata.uid | nonempty) and (.metadata.resourceVersion | nonempty) and
      ([.metadata.ownerReferences[]? | select(.controller == true and .kind == "ReplicaSet") | .uid] |
        length == 1 and all(.[]; . as $uid | $owners | index($uid) != null)));
  def images_current:
    (.deployment.spec.template.spec.containers | length == 1 and all(.[]; .image == $image)) and
    all(candidates[];
      (.spec.containers | length == 1 and all(.[]; .image == $image)) and
      (.status.containerStatuses | length == 1 and all(.[];
        (.imageID | type == "string") and
        (.imageID | sub("^[a-z-]+://"; "") | split("@") | last) == ($image | split("@") | last))));
  def serving:
    .deployment.spec.replicas as $n | candidates | length > 0 and length == $n and all(.[]; ready);
  def replica_counts:
    .deployment.spec.replicas as $n |
    ([.replicasets.items[].spec.replicas // 0] | add) == $n and
    ([.replicasets.items[].status.replicas // 0] | add) == $n;
  def stable_inventory: {deployment,replicasets:.replicasets.items,pods:.pods.items};
  $before[0] as $b | $after[0] as $a | $database[0] as $db |
  [$db.server_processes[] | select(.heartbeat_age_seconds >= 0 and .heartbeat_age_seconds < $live_window)] as $live |
  [$db.server_processes[] | select(.heartbeat_age_seconds >= 0 and .heartbeat_age_seconds <= $legacy_window)] as $legacy |
  {
    observation_bounded:($elapsed <= 45),
    database_primary:($db.identity.in_recovery == false),
    database_read_only:($db.identity.transaction_read_only == "on" and $db.identity.transaction_isolation == "repeatable read"),
    database_identity_known:(($db.identity.database_name | nonempty) and ($db.identity.database_oid | nonempty) and ($db.identity.server_version | nonempty)),
    schema_versions_known:($db.schema_migrations | type == "array" and length > 0),
    workload_inventory_known:(($b | inventory_known) and ($a | inventory_known)),
    deployment_converged:(($b | converged) and ($a | converged)),
    replicasets_converged:(($b | replica_counts) and ($a | replica_counts)),
    pods_fully_serving:(($b | serving) and ($a | serving)),
    pod_images_current:(($b | images_current) and ($a | images_current)),
    cluster_inventory_stable:(($b | stable_inventory) == ($a | stable_inventory)),
    registry_nonempty:($live | length > 0),
    registry_timestamps_valid:($db.server_processes | all(.[]; (.heartbeat_age_seconds | type == "number" and . >= 0))),
    registry_builds_current:($legacy | all(.[]; .commit == $commit)),
    registry_matches_serving_count:(($live | length) == ($b | candidates | length) and ($live | length) == ($a | candidates | length)),
    latest_build_announced:(($db.server_build_announcements | length > 0) and $db.server_build_announcements[-1].commit == $commit),
    required_fills_complete:(($db.key_fills | map(.table_name) | sort) == ($manifest.fills | sort) and
      ($db.key_fills | all(.[]; .present == true and (.done_at | nonempty))))
  } as $checks |
  {format_version:1,observed_prerequisites_satisfied:($checks | all(.[]; . == true)),authorizes_contraction:false,
   started_at:$started,observed_at:$completed,elapsed_seconds:$elapsed,
   expected:{deployed_cutover_commit:$commit,image:$image},
   target:{context:$context,namespace:$namespace,resource:$resource,container:$container},
   fills_manifest:($manifest + {sha256:$manifest_sha}),
   registry_windows_seconds:{live:$live_window,legacy:$legacy_window},database:$db,cluster:{before:$b,after:$a},checks:$checks,
   evidence_limits:[
     "The caller must qualify the cutover commit, image mapping and complete source-derived fill list independently.",
     "These sequential observations are not an atomic Kubernetes/database snapshot or a fence against a later rollout or rollback.",
     "Registry instance IDs do not identify Pods; matching counts do not prove a process-to-Pod mapping or exclude servers outside this workload.",
     "This probe does not prove pin workflow, Git ancestry, compatibility, original cutover facts or either required production zero-count comparison.",
     "Contraction requires independently qualified deployment, fills, older-build retirement and both production zero counts; this output does not authorize a migration."
   ]}
' >"$scratch/report.json" 2>/dev/null; then observation_error evidence; fi
cat "$scratch/report.json"
if jq -e '.observed_prerequisites_satisfied' "$scratch/report.json" >/dev/null; then
  exit 0
fi
printf 'FAIL observed-prerequisites: one or more checks refused; see JSON checks\n' >&2
exit 1
