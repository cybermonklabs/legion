#!/usr/bin/env bash
# Runs as COMMAND of `agent-system.ts --harness`, against the copy's real broker.
# See docs/agent-system-harness-enrolment.md.
#
#   agent-system-harness-enrolment.sh [--lease lose|keep]
#
# Two groups of checks, reported apart:
# - legacy: pod enrolments by `agent-secrets enroll --pod` (POST /v1/enrollments, after its login
#   at POST /v1/launcher-credentials/token). The broker must take one (legion/central-harness,
#   audience agent-secrets) and refuse two, each with its own status and code in the broker's log:
#   the namespace services with 403 ACCOUNT_NOT_LISTED, the audience cipher with 401 TOKEN_INVALID.
# - harness: enrolments by `legion-harness roles` itself (POST /v1/harness-enrollments), in the
#   roles form alone: roles' first enrolment and readiness, and the same two refusals by roles
#   processes of this script's own; with --lease keep, one renewal; with --lease lose, a refused
#   renewal, after which roles removes its ready file before it exits 1.
# Each check is PASS, FAIL or INCONCLUSIVE. A refusal passes only with the broker's own status and
# code for it in the broker's log; a refusal without that record (a reset connection, a client
# error) is INCONCLUSIVE. Exit 0 when every check passes, 1 when one fails, 2 when none failed
# and one is INCONCLUSIVE or could not run (UNKNOWN).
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
# Raw client output, broker log lines and tokens stay here, outside the evidence, and go at exit.
raw=$(mktemp -d)
trap 'rm -rf "$raw"' EXIT
# The broker login that agent-system.ts gives the harness (harness.ts brokerService).
service=legion-harness
probe=enrolment-probe
results=()

# Reads broker log lines on stdin and prints one {route, status, code} record for each line that
# names a status, from a JSON line's fields or from a text line's words. No other text is kept.
broker_records() {
  jq -Rc '
    . as $line
    | (try fromjson catch null) as $o
    | (if ($o | type) == "object" then
         {route: ($o.path // $o.route // $o.uri // $o.url // ""),
          status: ($o.status // $o.status_code // $o.http_status),
          code: ($o.code // $o.error_code // ($o.error | objects | .code) // null)}
       else
         {route: ([$line | capture("(?<v>/v1/[A-Za-z0-9/_.{}-]+)")][0].v // ""),
          status: ([$line | capture("status[=: \"]+(?<v>[0-9]{3})")][0].v),
          code: ([$line | capture("code[=: \"]+(?<v>[A-Z][A-Z0-9_]+)")][0].v)}
       end)
    | select(.status != null)
    | {route: (.route | tostring), status: ((.status | tonumber?) // .status), code}'
}

# Prints the verdict of a refusal from the broker's records (a JSON array on stdin): PASS with the
# expected status and code on a route that matches ROUTE, FAIL with another refusal there,
# INCONCLUSIVE with none.
refusal_verdict() {
  local route=$1 status=$2 code=$3
  jq -r --arg route "$route" --argjson status "$status" --arg code "$code" '
    [.[] | select(.route | test($route)) | select(.status >= 400)] as $refused
    | if any($refused[]; .status == $status and .code == $code) then "PASS"
      elif ($refused | length) > 0 then "FAIL"
      else "INCONCLUSIVE" end'
}

# The broker log written since byte FROM, as records.
records_since() {
  tail -c +"$(($1 + 1))" "$broker_log" | broker_records | jq -sc .
}

# Masks anything shaped as a JSON Web Token in a line that the evidence keeps.
masked() {
  sed -E 's/[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}/[token]/g'
}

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

# Writes to FILE a token of ACCOUNT in NAMESPACE for AUDIENCE, bound to the probe Pod there.
probe_token() {
  local namespace=$1 account=$2 audience=$3 file=$4 uid
  uid=$(pod_uid "$namespace" "$account") || return 1
  [ -n "$uid" ] || return 1
  (umask 077 && kubectl -n "$namespace" create token "$account" --audience "$audience" \
    --duration 1h --bound-object-kind Pod --bound-object-name "$probe" \
    --bound-object-uid "$uid" >"$file")
}

record() {
  results+=("$1")
  jq -r '"\(.group) \(.name) \(.verdict): \(.why)"' <<<"$1"
}

# One legacy pod enrolment as the service legion-harness, with a token of ACCOUNT in NAMESPACE
# for AUDIENCE; WANT is taken, or the status and code of the refusal.
legacy() {
  local name=$1 namespace=$2 account=$3 audience=$4 want=$5 status=${6:-0} code=${7:-}
  local dir="$raw/$name" from exit enrolled=false id="" records verdict why
  mkdir -p "$dir/key"
  chmod 0700 "$dir" "$dir/key"
  probe_token "$namespace" "$account" "$audience" "$dir/pod-token" ||
    unknown "$name: the API server gave no token bound to a Pod in $namespace"
  from=$(stat -c %s "$broker_log")
  set +e
  AGENT_SECRETS_URL=$broker_url timeout 60 "$secrets" enroll --pod --service "$service" \
    --pod-token-file "$dir/pod-token" --out "$dir/key" >"$dir/stdout" 2>"$dir/stderr"
  exit=$?
  set -e
  records=$(records_since "$from")
  [ "$exit" -ne 124 ] || unknown "$name: agent-secrets enroll did not end within 60 s"
  if [ -s "$dir/key/enrollment" ]; then
    enrolled=true
    id=$(tr -d '[:space:]' <"$dir/key/enrollment")
  fi
  if [ "$want" = taken ]; then
    # The broker logs nothing for a pod enrolment that it takes.
    if [ "$exit" -eq 0 ] && $enrolled && jq -e 'all(.[]; .status < 400)' <<<"$records" >/dev/null; then
      verdict=PASS why="taken as enrolment $id; the broker logged no refusal"
    elif jq -e 'any(.[]; .status >= 400)' <<<"$records" >/dev/null; then
      verdict=FAIL why="the broker refused it"
    else
      verdict=INCONCLUSIVE why="agent-secrets exited $exit with no refusal in the broker's log"
    fi
  elif $enrolled; then
    verdict=FAIL why="the broker issued enrolment $id"
  else
    verdict=$(refusal_verdict '^/v1/(launcher-credentials/token|enrollments)' "$status" "$code" <<<"$records")
    why="want $status $code; agent-secrets exited $exit"
  fi
  record "$(jq -nc --arg name "$name" --arg namespace "$namespace" --arg account "$account" \
    --arg audience "$audience" --arg want "$want" --arg verdict "$verdict" --arg why "$why" \
    --argjson exit "$exit" --argjson enrolled "$enrolled" --arg id "$id" --argjson broker "$records" \
    '{group: "legacy", route: "/v1/enrollments", name: $name, namespace: $namespace,
      account: $account, audience: $audience, want: $want, verdict: $verdict, why: $why,
      exit: $exit, enrolled: $enrolled, enrollment: $id, broker: $broker}')"
}

legacy valid-enrolment legion central-harness agent-secrets taken
legacy wrong-namespace services central-harness agent-secrets refused 403 ACCOUNT_NOT_LISTED
legacy wrong-audience legion central-harness cipher refused 401 TOKEN_INVALID

logs=${LEGION_HARNESS_LOG_DIR:?}
ready="$logs/ready.json"
argv="$logs/roles.argv.json"
harness_route='^/v1/harness-enrollments'

roles_status() { find "$logs" -maxdepth 1 -name 'roles-*.status' -print -quit; }
roles_line() {
  find "$logs" -maxdepth 1 -name 'roles-*.err' -exec tail -n 1 {} + 2>/dev/null | tail -n 1 | masked
}

# roles' own enrolment: the copy's start waited for its ready file, which roles writes after the
# broker took the enrolment; the ready file and roles' enrolment file must name the same one.
roles_enrolment() {
  local id file verdict why
  id=$(jq -r '.enrollmentId // empty' "$ready")
  file=$(tr -d '[:space:]' <"${LEGION_HARNESS_ENROLLMENT_DIR:?}/enrollment" 2>/dev/null || true)
  if [ -n "$(roles_status)" ]; then
    verdict=FAIL why="roles had ended"
  elif [ -n "$id" ] && [ "$id" = "$file" ] && jq -e '.leaseEnd | try (sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601) catch empty' "$ready" >/dev/null; then
    verdict=PASS why="ready as enrolment $id, with a lease end"
  else
    verdict=FAIL why="the ready file names enrolment '$id' and the enrolment file '$file'"
  fi
  record "$(jq -nc --arg verdict "$verdict" --arg why "$why" --arg id "$id" \
    '{group: "harness", route: "/v1/harness-enrollments", name: "roles-enrolment",
      verdict: $verdict, why: $why, enrollment: $id}')"
}

# A refused first enrolment by a roles of this script's own, whose pod token is of ACCOUNT in
# NAMESPACE for AUDIENCE, and otherwise the copy's roles' command line.
roles_refusal() {
  local name=$1 namespace=$2 account=$3 audience=$4 status=$5 code=$6
  local dir="$raw/$name" from exit line records verdict port
  mkdir -p "$dir/enrollment"
  chmod 0700 "$dir" "$dir/enrollment"
  probe_token "$namespace" "$account" "$audience" "$dir/pod-token" ||
    unknown "$name: the API server gave no token bound to a Pod in $namespace"
  port=$((20000 + RANDOM % 40000))
  local -a command
  mapfile -t command < <(jq -r --arg token "$dir/pod-token" --arg ready "$dir/ready.json" \
    --arg enrollment "$dir/enrollment" --arg listen "127.0.0.1:$port" '
    . as $argv
    | [range(0; length)] | map(
        if . > 0 and $argv[. - 1] == "--pod-token-file" then $token
        elif . > 0 and $argv[. - 1] == "--ready-file" then $ready
        elif . > 0 and $argv[. - 1] == "--enrollment-dir" then $enrollment
        elif . > 0 and $argv[. - 1] == "--executor-listen" then $listen
        else $argv[.] end)
    | .[]' "$argv")
  from=$(stat -c %s "$broker_log")
  set +e
  timeout 60 "${command[@]}" >"$dir/stdout" 2>"$dir/stderr"
  exit=$?
  set -e
  records=$(records_since "$from")
  line=$(tail -n 1 "$dir/stderr" | masked)
  if [ -e "$dir/ready.json" ]; then
    verdict=FAIL
  elif [ "$exit" -ne 1 ] || [[ $line != "legion-harness roles: enrol the harness pod at the broker:"* ]]; then
    verdict=INCONCLUSIVE
  else
    verdict=$(refusal_verdict "$harness_route" "$status" "$code" <<<"$records")
  fi
  record "$(jq -nc --arg name "$name" --arg namespace "$namespace" --arg account "$account" \
    --arg audience "$audience" --arg verdict "$verdict" --argjson exit "$exit" --arg line "$line" \
    --arg why "want $status $code; roles exited $exit" --argjson broker "$records" \
    '{group: "harness", route: "/v1/harness-enrollments", name: $name, namespace: $namespace,
      account: $account, audience: $audience, verdict: $verdict, why: $why, exit: $exit,
      lastLine: $line, broker: $broker}')"
}

# --lease keep: one renewal, seen as a later leaseEnd with the same enrolment, while roles runs on.
# --lease lose: the harness's Pod object is deleted, so the broker refuses the next renewal, and
# roles must remove its ready file, then exit 1 saying the lease is lost.
lease_check() {
  local wait=${LEASE_WAIT_SECONDS:-960} started=$SECONDS from id end0 gone="" ended="" renewed=""
  local status="" verdict why records line
  id=$(jq -r '.enrollmentId' "$ready")
  end0=$(jq -r '.leaseEnd | (sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601)' "$ready")
  from=$(stat -c %s "$broker_log")
  if [ "$lease" = lose ] && ! kubectl -n legion delete pod central-harness --wait=false >/dev/null; then
    unknown "the harness's Pod object could not be deleted"
  fi
  while [ $((SECONDS - started)) -lt "$wait" ]; do
    if [ -z "$gone" ] && [ ! -e "$ready" ]; then gone=$((SECONDS - started)); fi
    if [ -z "$renewed" ] && [ -e "$ready" ] && jq -e --arg id "$id" --argjson end "$end0" \
      '.enrollmentId == $id and (.leaseEnd | (sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601)) > $end' "$ready" >/dev/null 2>&1; then
      renewed=$((SECONDS - started))
      [ "$lease" != keep ] || break
    fi
    status=$(roles_status)
    if [ -n "$status" ]; then
      ended=$((SECONDS - started))
      break
    fi
    sleep 1
  done
  records=$(records_since "$from")
  line=$(roles_line)
  if [ "$lease" = keep ]; then
    if [ -n "$renewed" ] && [ -z "$gone" ] && [ -z "$ended" ]; then
      verdict=PASS why="renewed at $renewed s with the same enrolment; roles ran on"
    else
      verdict=FAIL why="renewed '${renewed:-no}', ready file gone '${gone:-no}', roles ended '${ended:-no}'"
    fi
  elif [ -n "$gone" ] && [ -n "$ended" ] && [ "$gone" -le "$ended" ] &&
    jq -e '.exit == 1' "$status" >/dev/null && [[ $line == "legion-harness roles: the broker lease is lost: "* ]]; then
    if jq -e --arg route "$harness_route" 'any(.[]; (.route | test($route)) and .status >= 400)' <<<"$records" >/dev/null; then
      verdict=PASS why="ready file gone at $gone s, roles exited 1 at $ended s"
    else
      verdict=INCONCLUSIVE why="roles said the lease is lost, and the broker logged no refusal of it"
    fi
  else
    verdict=FAIL why="ready file gone '${gone:-no}', roles ended '${ended:-no}'"
  fi
  record "$(jq -nc --arg name "lease-$lease" --arg verdict "$verdict" --arg why "$why" \
    --arg line "$line" --argjson broker "$records" \
    '{group: "harness", route: "/v1/harness-enrollments", name: $name, verdict: $verdict,
      why: $why, lastLine: $line, broker: $broker}')"
}

if [ -s "$ready" ] && [ -s "$argv" ]; then
  roles_enrolment
  roles_refusal roles-wrong-namespace services central-harness agent-secrets 403 ACCOUNT_NOT_LISTED
  roles_refusal roles-wrong-audience legion central-harness cipher 401 TOKEN_INVALID
  [ -z "$lease" ] || lease_check
elif [ -n "$lease" ]; then
  unknown "--lease needs the roles form: $ready is absent"
fi

printf '%s\n' "${results[@]}" | jq -s '{checks: ., broker: $url}' --arg url "$broker_url" >"$out/summary.json"
echo "$me: the summary is $out/summary.json"
if jq -e 'any(.checks[]; .verdict == "FAIL")' "$out/summary.json" >/dev/null; then exit 1; fi
if jq -e 'all(.checks[]; .verdict == "PASS")' "$out/summary.json" >/dev/null; then exit 0; fi
exit 2
