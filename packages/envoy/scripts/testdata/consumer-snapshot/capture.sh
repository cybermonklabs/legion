#!/usr/bin/env bash
# packages/envoy/scripts/testdata/consumer-snapshot/capture.sh
#
# Makes snapshot.json beside it, the snapshot consumer-snapshot.test.sh runs
# `consumer-snapshot.sh check` on. It runs `consumer-snapshot.sh read` itself, so each part of the
# file is what read writes from a real source:
#   - the deployment read: the Deployments and StatefulSets of envoy and dispatch in the cluster
#     this machine's kubectl reaches (production, from an issue pod), kept by read's own jq filter;
#   - the revision of each legion image those name: read's own GHCR requests;
#   - the NATS read: read's Job script, lib/legacy-subjects-gate-nats.sh's request and next_page
#     included, run here under sh against a nats-server of this script's own
#     (internal/testnats/cmd/natsd) in place of the cluster's Job. That server holds three streams,
#     each made by nats commands: ENVOY_NOTIFICATIONS, with its envoy_stream_id, a listener's
#     durable that acknowledged what it took and a Legion daemon's that took messages and
#     acknowledged none, and 258 session consumers (s-<session>), so its consumer list takes two
#     pages of $JS.API.CONSUMER.LIST, which answers 256 a page; KV_envoy_interests, the interest
#     bucket's stream, with one durable; and ENVOY_REFUSED, with one durable, whose info and
#     consumer list the reading identity's grant refuses. The reading identity is the user
#     `service`, whose password is a token in the shape of the listener's projected token, which
#     the Job's script presents as the listener's own (read --token-file).
#
# A stand-in kubectl first on read's PATH sends read's three cluster reads (the Deployments and
# StatefulSets of each namespace and the listener Deployment) to the real kubectl, without read's
# --context and --request-timeout, so they read the cluster this machine's kubectl reaches. It
# answers the Job's creation, status and deletion itself, and the Job's log is the Job's own script
# run under sh, with the environment the Job's spec gives it but NATS_URL, the local server, and
# NATS_TOKEN_FILE, the local token. Any other call it refuses, and read then fails.
#
# The file must pass check as read wrote it. The repository is public, so each Deployment and
# StatefulSet name the repository does not already hold (outside this directory) is then replaced
# by placeholder-<n>, numbered in the order the read lists them, and the file must pass check again
# before it replaces snapshot.json. The rest of the read holds no private value: images, container
# names and the local server's answers.
#
# It needs go (it builds natsd and installs natscli v0.5.2), git, kubectl (read access to
# Deployments and StatefulSets in envoy and dispatch), curl (GHCR), jq, base64 and sh. It takes no
# argument. Its scratch directory, with the server's and the nats CLI's logs, is removed when it
# passes and kept, and named, when it fails.
set -euo pipefail

[ "$#" = 0 ] || {
  echo "usage: capture.sh" >&2
  exit 2
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
scripts=$(cd "$here/../.." && pwd)
envoy=$(cd "$scripts/.." && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
fixture_dir=${here#"$repo"/}
kubectl=$(command -v kubectl)
work=$(mktemp -d)
bin=$work/bin
mkdir -p "$bin" "$work/home" "$work/js" "$work/stand-in" "$work/job-work"
natsd_pid=""

# shellcheck disable=SC2329 # finish runs through the EXIT trap below
finish() {
  local status=$?
  [ -z "$natsd_pid" ] || { kill "$natsd_pid" 2>/dev/null && wait "$natsd_pid" 2>/dev/null; } || true
  if [ "$status" = 0 ]; then
    rm -rf "$work"
  else
    echo "capture.sh: failed; its scratch directory is $work" >&2
  fi
}
trap finish EXIT

(cd "$envoy" && go build -o "$bin/natsd" ./internal/testnats/cmd/natsd)
(cd "$work" && GOBIN="$bin" go install github.com/nats-io/natscli/nats@v0.5.2)
echo "capture.sh: built natsd and installed natscli v0.5.2"

# The reading identity's token, shaped as a projected token (three base64url parts), so the Job's
# script names it by its claims as it names the listener's.
b64url() { base64 | tr -d '\n=' | tr '+/' '-_'; }
token="$(printf '{"alg":"none","typ":"JWT"}' | b64url).$(jq -cn --argjson exp "$(($(date +%s) + 3600))" \
  '{sub: "system:serviceaccount:envoy:envoy-listener", aud: ["capture"], iss: "capture.sh", exp: $exp}' | b64url).capture"
printf '%s' "$token" >"$work/token"
admin_secret=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')

cat >"$work/nats.conf" <<EOF
jetstream { store_dir: "$work/js" }
authorization {
  users: [
    {user: "admin", password: "$admin_secret"}
    {user: "service", password: "$token", permissions: {
      publish: {allow: ["\$JS.API.>"], deny: ["\$JS.API.STREAM.INFO.ENVOY_REFUSED", "\$JS.API.CONSUMER.LIST.ENVOY_REFUSED"]}
      subscribe: {allow: ["_INBOX.>"]}
    }}
  ]
}
EOF
"$bin/natsd" -c "$work/nats.conf" >"$work/natsd.log" 2>&1 &
natsd_pid=$!
address=""
for _ in $(seq 1 60); do
  address=$(sed -n 's/.*Listening for client connections on \([0-9.]*:[0-9]*\).*/\1/p' "$work/natsd.log")
  [ -z "$address" ] || break
  kill -0 "$natsd_pid" 2>/dev/null || break
  sleep 1
done
[ -n "$address" ] || {
  echo "capture.sh: natsd did not start: $(tail -n 3 "$work/natsd.log")" >&2
  exit 1
}

# adm runs the nats CLI as the server's admin, its output and its error in setup.log, which the
# scratch directory keeps when the run fails.
adm() {
  HOME="$work/home" "$bin/nats" --server "nats://$address" --user admin --password "$admin_secret" "$@" >>"$work/setup.log" 2>&1
}

# --- the streams, their messages and their durables -----------------------------------------------
adm stream add ENVOY_NOTIFICATIONS --subjects 'notifications.>' --storage file --retention limits --discard old \
  --max-age 7d --metadata "envoy_stream_id=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')" --defaults
adm kv add envoy_interests --history 1
adm stream add ENVOY_REFUSED --subjects 'refused.>' --storage file --defaults

adm pub notifications.role.capture.architect --count 5 'role message {{Count}}'
adm pub notifications.dispatch.issue.capture.CAP-1.comment.created --count 4 'issue event {{Count}}'
adm pub notifications.agent.capture.capture-0001 --count 2 'agent message {{Count}}'
adm kv put envoy_interests capture-0001 '{"session_id":"capture-0001","topics":["notifications.agent.capture.capture-0001"]}'
adm kv put envoy_interests capture-0002 '{"session_id":"capture-0002","topics":["notifications.agent.capture.capture-0002"]}'
adm pub refused.capture 'refused message'

adm consumer add ENVOY_NOTIFICATIONS listener-capture --pull --ack explicit --deliver all \
  --filter 'notifications.role.capture.>' --filter 'notifications.envoy.kept.capture.>' \
  --metadata envoy.logical=listener-capture --defaults
adm consumer add ENVOY_NOTIFICATIONS legion-go-capture-issues --pull --ack explicit --deliver all \
  --filter 'notifications.dispatch.issue.capture.>' --defaults
for i in $(seq 1 258); do
  session=$(printf 'capture-%04d' "$i")
  adm consumer add ENVOY_NOTIFICATIONS "s-$session" --pull --ack explicit --deliver new \
    --filter "notifications.agent.capture.$session" --defaults
done
adm consumer add KV_envoy_interests interests-audit --pull --ack explicit --deliver all \
  --filter "\$KV.envoy_interests.>" --defaults
adm consumer add ENVOY_REFUSED refused-reader --pull --ack explicit --deliver all --filter 'refused.>' --defaults

# Positions: the listener's acknowledged up to its third message; the daemon's took two and
# acknowledged none, so its delivered position stands past its ack floor.
adm consumer next ENVOY_NOTIFICATIONS listener-capture --count 3 --ack
adm consumer next ENVOY_NOTIFICATIONS legion-go-capture-issues --count 2 --no-ack
adm consumer next KV_envoy_interests interests-audit --count 1 --ack
echo "capture.sh: natsd on $address holds ENVOY_NOTIFICATIONS, KV_envoy_interests and ENVOY_REFUSED with their durables"

# --- read, behind the stand-in kubectl ------------------------------------------------------------
cat >"$work/stand-in/kubectl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --context) shift 2 ;;
    --request-timeout=*) shift ;;
    *) args+=("$1"); shift ;;
  esac
done
set -- "${args[@]}"
case "$*" in
  "-n envoy get deploy,statefulset -o json" | "-n dispatch get deploy,statefulset -o json" | "-n envoy get deployment envoy-listener -o json")
    exec "$CAPTURE_KUBECTL" "$@" ;;
  "-n envoy create -f "*" -o name")
    cp "$5" "$CAPTURE_WORK/job.json"
    echo "job.batch/$(jq -r .metadata.name "$5")" ;;
  "-n envoy get job "*" -o json") echo '{"status":{"succeeded":1}}' ;;
  "-n envoy logs job/"*)
    env_args=()
    while IFS= read -r -d '' pair; do env_args+=("$pair"); done < <(jq -j '.spec.template.spec.containers[0].env[]
      | select(.name != "NATS_URL" and .name != "NATS_TOKEN_FILE" and .name != "WORK_DIR") | "\(.name)=\(.value)\u0000"' "$CAPTURE_WORK/job.json")
    env -i PATH="$PATH" HOME="$CAPTURE_WORK/home" NATS_URL="$CAPTURE_NATS_URL" NATS_TOKEN_FILE="$CAPTURE_WORK/token" \
      WORK_DIR="$CAPTURE_WORK/job-work" ${env_args[@]+"${env_args[@]}"} \
      sh -c "$(jq -r '.spec.template.spec.containers[0].command[2]' "$CAPTURE_WORK/job.json")" ;;
  "-n envoy delete job "*) : ;;
  "-n envoy get job "*" --ignore-not-found -o name") : ;;
  "-n envoy get pods -l job-name="*" -o name") : ;;
  *) echo "capture.sh's kubectl: no answer for: $*" >&2; exit 99 ;;
esac
EOF
chmod +x "$work/stand-in/kubectl"

# read's --token-file is the path the listener Deployment mounts its projected token at, as it
# names it (NATS_SERVICE_TOKEN_FILE), so read builds the Job it builds for production.
token_file=$("$kubectl" -n envoy get deployment envoy-listener -o json |
  jq -er '[.spec.template.spec.containers[].env[]? | select(.name == "NATS_SERVICE_TOKEN_FILE") | .value] | first | strings')
CAPTURE_KUBECTL=$kubectl CAPTURE_WORK=$work CAPTURE_NATS_URL="nats://$address" PATH="$work/stand-in:$bin:$PATH" \
  "$scripts/consumer-snapshot.sh" read --context capture --out "$work/read.json" --token-file "$token_file"
"$scripts/consumer-snapshot.sh" check "$work/read.json" >"$work/check-read.out" || {
  cat "$work/check-read.out" >&2
  echo "capture.sh: check does not pass the file read wrote" >&2
  exit 1
}

# --- the names the repository does not hold -------------------------------------------------------
: >"$work/names.jsonl"
n=0
while IFS= read -r name <&3; do
  if git -C "$repo" grep -q -F -e "$name" -- . ":(exclude)$fixture_dir"; then
    continue
  fi
  n=$((n + 1))
  jq -cn --arg name "$name" --arg placeholder "placeholder-$n" '{key: $name, value: $placeholder}' >>"$work/names.jsonl"
done 3< <(jq -r '[.deployments.envoy.items[], .deployments.dispatch.items[] | .name] | reduce .[] as $n ([]; if index([$n]) then . else . + [$n] end) | .[]' "$work/read.json")
jq --slurpfile names "$work/names.jsonl" '($names | from_entries) as $map
  | .deployments |= map_values(.items |= map(.name |= ($map[.] // .)))' "$work/read.json" >"$work/snapshot.json"
"$scripts/consumer-snapshot.sh" check "$work/snapshot.json" >"$work/check.out" || {
  cat "$work/check.out" >&2
  echo "capture.sh: check does not pass the file with its placeholders" >&2
  exit 1
}
mv "$work/snapshot.json" "$here/snapshot.json"
echo "capture.sh: wrote $fixture_dir/snapshot.json, $n object name(s) put back as placeholders; check passes it:"
cat "$work/check.out"
