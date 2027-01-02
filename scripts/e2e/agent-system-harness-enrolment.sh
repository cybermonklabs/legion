#!/usr/bin/env bash
# Runs as COMMAND of `agent-system.ts --harness`, against the copy's real broker.
# See docs/agent-system-harness-enrolment.md.
#
#   agent-system-harness-enrolment.sh [--lease lose|keep]
#
# With no option: three pod enrolments as the harness's broker service, of which the broker must
# take one (legion/central-harness, audience agent-secrets) and refuse two (the same account in
# the namespace services; the audience cipher).
# --lease lose: after those, delete the harness's Pod object, so that the broker refuses roles'
# next renewal, and check that roles removes its ready file before it exits 1 saying the lease
# is lost. --lease keep is its control: roles keeps its ready file and runs past one renewal.
# Exit 0 when each check passes, 1 when one fails, 2 when a check could not run (UNKNOWN).
set -euo pipefail

me=agent-system-harness-enrolment
unknown() {
  echo "$me: UNKNOWN: $*" >&2
  exit 2
}

lease=""
while [ $# -gt 0 ]; do
  case "$1" in
    --lease)
      [ $# -ge 2 ] || unknown "--lease needs lose or keep"
      lease=$2
      shift 2
      ;;
    *) unknown "unknown argument $1" ;;
  esac
done
case "$lease" in "" | lose | keep) ;; *) unknown "--lease takes lose or keep, not $lease" ;; esac

if [ -z "${AGENT_SYSTEM:-}" ] || [ ! -r "$AGENT_SYSTEM" ]; then
  unknown "AGENT_SYSTEM names no readable file; run this as COMMAND of agent-system.ts --harness"
fi
[ -n "${LEGION_HARNESS_BIN:-}" ] || unknown "LEGION_HARNESS_BIN is unset: the copy ran without --harness"
for tool in jq kubectl timeout stat; do command -v "$tool" >/dev/null || unknown "$tool is required"; done

built=$(dirname "$(dirname "$(dirname "$LEGION_HARNESS_BIN")")")
secrets="$built/bin/agent-secrets"
[ -x "$secrets" ] || unknown "no agent-secrets at $secrets"
broker_url=$(jq -er '.broker.url' "$AGENT_SYSTEM") || unknown "$AGENT_SYSTEM names no broker URL"
broker_log=$(jq -er '.broker.log' "$AGENT_SYSTEM") || unknown "$AGENT_SYSTEM names no broker log"
[ -r "$broker_log" ] || unknown "the broker log $broker_log cannot be read"
out=${ENROLMENT_CASE_OUT:-$(dirname "$AGENT_SYSTEM")/enrolment-case}
mkdir -p "$out"
chmod 0700 "$out"
# The broker login that agent-system.ts gives the harness (harness.ts brokerService).
service=legion-harness
probe=enrolment-probe
results=()

# Makes a Pod object of ACCOUNT in NAMESPACE that never runs, and prints its UID, so that the API
# server binds the token to a live pod as a kubelet would.
pod_uid() {
  local namespace=$1 account=$2
  kubectl -n "$namespace" get serviceaccount "$account" >/dev/null 2>&1 ||
    kubectl -n "$namespace" create serviceaccount "$account" >/dev/null
  kubectl -n "$namespace" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $probe
spec:
  serviceAccountName: $account
  automountServiceAccountToken: false
  nodeSelector:
    agent-system.example/runs: nowhere
  containers:
    - name: probe
      image: agent-system.example/probe
EOF
  kubectl -n "$namespace" get pod "$probe" -o jsonpath='{.metadata.uid}'
}

# Asks the broker for one pod enrolment as the service legion-harness, with a token of ACCOUNT in
# NAMESPACE for AUDIENCE, and records what the broker answered and logged.
attempt() {
  local name=$1 namespace=$2 account=$3 audience=$4 want=$5
  local dir="$out/$name" uid from code enrolled id verdict
  mkdir -p "$dir/key"
  chmod 0700 "$dir" "$dir/key"
  uid=$(pod_uid "$namespace" "$account") || unknown "$name: no Pod object in $namespace"
  [ -n "$uid" ] || unknown "$name: the Pod object in $namespace has no UID"
  kubectl -n "$namespace" create token "$account" --audience "$audience" --duration 1h \
    --bound-object-kind Pod --bound-object-name "$probe" --bound-object-uid "$uid" \
    >"$dir/pod-token" || unknown "$name: the API server gave no token"
  chmod 0600 "$dir/pod-token"
  from=$(stat -c %s "$broker_log")
  set +e
  AGENT_SECRETS_URL=$broker_url timeout 60 "$secrets" enroll --pod --service "$service" \
    --pod-token-file "$dir/pod-token" --out "$dir/key" >"$dir/stdout" 2>"$dir/stderr"
  code=$?
  set -e
  tail -c +"$((from + 1))" "$broker_log" >"$dir/broker.log"
  rm -f "$dir/pod-token"
  [ "$code" -ne 124 ] || unknown "$name: agent-secrets enroll did not end within 60 s"
  enrolled=false
  id=""
  if [ -s "$dir/key/enrollment" ]; then
    enrolled=true
    id=$(tr -d '[:space:]' <"$dir/key/enrollment")
  fi
  # The key of a throwaway broker is no secret, but it is no evidence either.
  rm -f "$dir/key/key.pem"
  if [ "$want" = taken ]; then
    if [ "$code" -eq 0 ] && $enrolled; then verdict=PASS; else verdict=FAIL; fi
  elif [ "$code" -ne 0 ] && ! $enrolled; then
    verdict=PASS
  else
    verdict=FAIL
  fi
  echo "$name $verdict: $namespace/$account, audience $audience, want $want; agent-secrets exited $code${id:+, enrolment $id}"
  echo "  agent-secrets said: $(tail -c 600 "$dir/stderr" | tr '\n' ' ')"
  echo "  the broker logged $(wc -l <"$dir/broker.log") lines meanwhile:"
  sed -n '1,20s/^/    /p' "$dir/broker.log"
  results+=("$(jq -nc --arg name "$name" --arg namespace "$namespace" --arg account "$account" \
    --arg audience "$audience" --arg want "$want" --arg verdict "$verdict" --argjson exit "$code" \
    --argjson enrolled "$enrolled" --arg id "$id" --arg said "$(tail -c 600 "$dir/stderr")" \
    --arg log "$dir/broker.log" \
    '{name: $name, namespace: $namespace, account: $account, audience: $audience, want: $want,
      verdict: $verdict, exit: $exit, enrolled: $enrolled, enrollment: $id, said: $said,
      brokerLog: $log}')")
}

attempt valid-enrolment legion central-harness agent-secrets taken
attempt wrong-namespace services central-harness agent-secrets refused
attempt wrong-audience legion central-harness cipher refused

# The lease check reads roles' ready file and status in the harness's log directory.
lease_check() {
  local logs=${LEGION_HARNESS_LOG_DIR:?} ready status wait=${LEASE_WAIT_SECONDS:-960}
  ready="$logs/ready.json"
  status=$(find "$logs" -maxdepth 1 -name 'roles-*.status' -print -quit)
  [ -s "$ready" ] || unknown "the lease check needs the roles form: $ready is absent"
  [ -z "$status" ] || unknown "roles had ended before the lease check: $status"
  local gone="" ended="" started=$SECONDS verdict line
  if [ "$lease" = lose ] && ! kubectl -n legion delete pod central-harness --wait=false >/dev/null; then
    unknown "the harness's Pod object could not be deleted"
  fi
  while [ $((SECONDS - started)) -lt "$wait" ]; do
    [ -n "$gone" ] || [ -e "$ready" ] || gone=$((SECONDS - started))
    status=$(find "$logs" -maxdepth 1 -name 'roles-*.status' -print -quit)
    if [ -n "$status" ]; then
      ended=$((SECONDS - started))
      break
    fi
    sleep 1
  done
  line=$(find "$logs" -maxdepth 1 -name 'roles-*.err' -exec tail -n 1 {} + 2>/dev/null | tail -n 1)
  local file="the ready file stayed" run="roles still ran after $wait s"
  [ -z "$gone" ] || file="the ready file went at $gone s"
  [ -z "$ended" ] || run="roles ended at $ended s ($(cat "$status"))"
  if [ "$lease" = keep ]; then
    if [ -z "$gone" ] && [ -z "$ended" ]; then verdict=PASS; else verdict=FAIL; fi
  elif [ -n "$gone" ] && [ -n "$ended" ] && [ "$gone" -le "$ended" ] &&
    jq -e '.exit == 1' "$status" >/dev/null && [[ "$line" == *"the broker lease is lost"* ]]; then
    verdict=PASS
  else
    verdict=FAIL
  fi
  echo "lease-$lease $verdict: $file; $run"
  echo "  roles' last line: $line"
  results+=("$(jq -nc --arg name "lease-$lease" --arg verdict "$verdict" --arg gone "$gone" \
    --arg ended "$ended" --arg line "$line" \
    '{name: $name, verdict: $verdict, readyGoneAfter: $gone, rolesEndedAfter: $ended, lastLine: $line}')")
}

[ -z "$lease" ] || lease_check

printf '%s\n' "${results[@]}" | jq -s '{checks: ., broker: $url}' --arg url "$broker_url" >"$out/summary.json"
echo "$me: the summary is $out/summary.json"
if jq -e 'all(.checks[]; .verdict == "PASS")' "$out/summary.json" >/dev/null; then exit 0; fi
exit 1
