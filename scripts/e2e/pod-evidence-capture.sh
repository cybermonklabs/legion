#!/usr/bin/env bash
# The cluster leg of c-stop's pod evidence: does a container's termination-message
# file reach the deleted Pod's final object under each runtime, when the pod is
# deleted while the container still runs?
#
# It makes one Job per runtime in namespace agent-sessions, each of which makes
# exactly one pod. The pod has one container per termination-file shape
# (pod-evidence-jobs.py names them), and each container runs the shipped writer
# (legion-harness executor write-termination-evidence) twice in one container
# start. It watches the pods, deletes each Job under a precondition on the UID
# this run created, and keeps the watch stream. It touches nothing else, and it
# deletes nothing it did not make.
#
# scripts/e2e/pod-evidence-fixture.py turns the capture into the fixtures that
# TestTerminationMessageThroughTheSandbox reads.
#
# This run needs permission: the gVisor and microVM node pools of
# theorem-us-central1 are production capacity. See
# dispatch://INFRA-9156/ask/fc6de56b-b2a3-444f-8fe1-6acaa75e670e.
#
# Usage: pod-evidence-capture.sh --image <repo@sha256:...> [--out <dir>]
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CTX="${POD_EVIDENCE_CONTEXT:-theorem-us-central1}"
NS="${POD_EVIDENCE_NAMESPACE:-agent-sessions}"
IMAGE=""
OUT=""

while [ $# -gt 0 ]; do
  case "$1" in
    --image) IMAGE="$2"; shift 2 ;;
    --out) OUT="$2"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
if [ -z "$IMAGE" ]; then
  echo "--image is required: the image that holds legion-harness and a POSIX shell." >&2
  echo "This script runs the shipped writer. It has no stand-in." >&2
  exit 2
fi

RUN_ID="$(tr -dc a-z0-9 </dev/urandom | head -c 6)"
OUT="${OUT:-${TMPDIR:-/tmp}/pod-evidence-$(date -u +%Y%m%dT%H%M%SZ)-$RUN_ID}"
mkdir -p "$OUT"
K="kubectl --context $CTX -n $NS"
SEL="legion.dev/probe=stop-evidence,legion.dev/run=$RUN_ID"
SA=/var/run/secrets/kubernetes.io/serviceaccount

python3 -I "$HERE/pod-evidence-jobs.py" --image "$IMAGE" --out "$OUT" --run-id "$RUN_ID"
date -u +%Y-%m-%dT%H:%M:%SZ > "$OUT/started-at.txt"

# Nothing of this shape may exist: another run's leftovers would make the
# readings below ambiguous, and this script deletes nothing it did not create.
if [ -n "$($K get jobs -l legion.dev/probe=stop-evidence -o name 2>/dev/null)" ] ||
   [ -n "$($K get pods -l legion.dev/probe=stop-evidence -o name 2>/dev/null)" ]; then
  echo "refusing: objects labelled legion.dev/probe=stop-evidence already exist" >&2
  exit 1
fi

# The node versions the reading belongs to. A capture says nothing without them.
kubectl --context "$CTX" get nodes -o json > "$OUT/nodes-before.json"
kubectl --context "$CTX" get runtimeclass -o json > "$OUT/runtimeclasses.json"

# The watch first, so no event of this run is missed. kubectl writes one compact
# JSON object a line in this form.
$K get pods -l "$SEL" --watch --output-watch-events -o json > "$OUT/watch.jsonl" 2>"$OUT/watch.err" &
WATCH_PID=$!
trap 'kill "$WATCH_PID" 2>/dev/null || true' EXIT
sleep 3

$K create -f "$OUT/job-gvisor.json"
$K create -f "$OUT/job-microvm.json"
GJOB="stop-evidence-gvisor-$RUN_ID"
VJOB="stop-evidence-microvm-$RUN_ID"
GUID="$($K get job "$GJOB" -o jsonpath='{.metadata.uid}')"
VUID="$($K get job "$VJOB" -o jsonpath='{.metadata.uid}')"
printf '%s %s\n%s %s\n' "$GJOB" "$GUID" "$VJOB" "$VUID" > "$OUT/job-uids.txt"

# One pod for each runtime, ever. If a second pod of a leg appears, the reading
# is void: stop and say so rather than judge the wrong pod.
one_pod_each() {
  local counts
  counts="$($K get pods -l "$SEL" -o jsonpath='{range .items[*]}{.metadata.labels.legion\.dev/sandbox}{"\n"}{end}' | sort | uniq -c || true)"
  printf '%s\n' "$counts" > "$OUT/pod-counts.txt"
  if printf '%s\n' "$counts" | awk '{ if ($1 > 1) exit 1 }'; then return 0; fi
  echo "a runtime has more than one pod: $counts" | tee -a "$OUT/warnings.txt" >&2
  return 1
}

# Every container of both pods has to have run the writer before the delete: a
# container that never reached it proves nothing about the runtime. Each one
# prints "probe: ready" after its two writes.
SHAPES="$(python3 -I -c 'import json, sys; print(len(json.load(open(sys.argv[1]))))' "$OUT/shapes.json")"
WANT=$(( 2 * SHAPES ))
all_written() {
  local p c ok=0 total=0
  for p in $($K get pods -l "$SEL" -o name); do
    for c in $($K get "$p" -o jsonpath='{.spec.containers[*].name}'); do
      total=$(( total + 1 ))
      if $K logs "$p" -c "$c" 2>/dev/null | grep -q '^probe: ready '; then ok=$(( ok + 1 )); fi
    done
  done
  echo "$ok of $WANT containers have written" > "$OUT/written.txt"
  [ "$total" -eq "$WANT" ] && [ "$ok" -eq "$WANT" ]
}

deadline=$(( $(date +%s) + 900 ))
while :; do
  one_pod_each || break
  all_written && break
  if [ "$(date +%s)" -ge "$deadline" ]; then
    echo "WARNING: not every container wrote within 15 minutes: $(cat "$OUT/written.txt")" | tee -a "$OUT/warnings.txt" >&2
    break
  fi
  sleep 10
done

$K get pods -l "$SEL" -o json > "$OUT/pods-running.json"
$K get pods -l "$SEL" -o wide > "$OUT/pods-running.txt" || true
$K get pods -l "$SEL" -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.metadata.uid}{" "}{.metadata.labels.legion\.dev/sandbox}{"\n"}{end}' > "$OUT/pod-uids.txt"
for p in $($K get pods -l "$SEL" -o name); do
  for c in $($K get "$p" -o jsonpath='{.spec.containers[*].name}'); do
    $K logs "$p" -c "$c" > "$OUT/logs-${p#pod/}-$c.txt" 2>&1 || true
  done
done

# Delete each Job under a precondition on the UID this run made, so a Job of the
# same name that somebody else created can never be the one that goes. Foreground
# propagation has the garbage collector delete the pod with the pod's own grace
# period, so the container takes SIGTERM while it runs.
delete_job_by_uid() {
  local name="$1" uid="$2" code
  code="$(curl -sS -o "$OUT/delete-$name.json" -w '%{http_code}' \
    --cacert "$SA/ca.crt" -H "Authorization: Bearer $(cat "$SA/token")" \
    -X DELETE -H 'Content-Type: application/json' \
    --data-binary "{\"apiVersion\":\"meta.k8s.io/v1\",\"kind\":\"DeleteOptions\",\"preconditions\":{\"uid\":\"$uid\"},\"propagationPolicy\":\"Foreground\"}" \
    "https://${KUBERNETES_SERVICE_HOST}:${KUBERNETES_SERVICE_PORT}/apis/batch/v1/namespaces/$NS/jobs/$name")"
  echo "delete $name: HTTP $code"
  case "$code" in 200|202) return 0 ;; esac
  echo "the delete of $name was refused with HTTP $code" | tee -a "$OUT/warnings.txt" >&2
  return 1
}

date -u +%Y-%m-%dT%H:%M:%SZ > "$OUT/deleted-at.txt"
delete_job_by_uid "$GJOB" "$GUID" || true
delete_job_by_uid "$VJOB" "$VUID" || true

deadline=$(( $(date +%s) + 300 ))
while :; do
  deleted="$(grep -c '"type":"DELETED"' "$OUT/watch.jsonl" 2>/dev/null || true)"
  [ "${deleted:-0}" -ge 2 ] && break
  [ "$(date +%s)" -ge "$deadline" ] && break
  sleep 5
done
sleep 5
kill "$WATCH_PID" 2>/dev/null || true
wait "$WATCH_PID" 2>/dev/null || true

$K get jobs -l legion.dev/probe=stop-evidence -o json > "$OUT/jobs-after.json" || true
$K get pods -l legion.dev/probe=stop-evidence -o json > "$OUT/pods-after.json" || true
date -u +%Y-%m-%dT%H:%M:%SZ > "$OUT/finished-at.txt"

echo "capture in $OUT"
echo "make the fixtures with: python3 -I $HERE/pod-evidence-fixture.py --capture $OUT"
