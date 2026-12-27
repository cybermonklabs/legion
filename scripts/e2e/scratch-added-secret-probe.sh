#!/usr/bin/env bash
# Scratch measurement, not for merge: does a running pod see a Secret that did not exist when it
# started, and is the mounted directory hidden from an agent's namespace? Synthetic values only.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
work=${1:?usage: probe.sh <work dir>}
mkdir -p "$work/evidence"
evidence=$work/evidence
note() { printf '%s %s\n' "$(date -u +%FT%T.%3NZ)" "$*" | tee -a "$evidence/run.log"; }
fail() { note "FAIL: $*"; exit 1; }
. "$root/scripts/e2e/lib/kind-sandbox.sh"
save_pods() {
  local pod
  for pod in probe-gvisor probe-runc; do
    kind_k -n legion logs "$pod" >"$evidence/$pod.log" 2>&1
    kind_k -n legion get pod "$pod" -o yaml >"$evidence/$pod.yaml" 2>&1
  done
  kind_k -n legion get sandbox probe-gvisor -o yaml >"$evidence/probe-gvisor-sandbox.yaml" 2>&1
}
trap 'status=$?; set +e; [ -z "$kind_cluster" ] || save_pods; kind_sandbox_teardown "$status" "$evidence"; exit "$status"' EXIT

image=ghcr.io/cybermonklabs/legion-worker@sha256:4fb5f8c754a79ab5a33f35619c426460b4a1ba8bdd32d49a9947d8bae62fd19a
image_commit=179ea228357fa28ccaee076141f4668f0b788f49
secret=probe-gvisor-added
roles=/var/run/legion/roles
timings=$evidence/timings.tsv
printf 'step\tpod\tsecret_written\tseen_in_pod\tseconds\n' >"$timings"

kind_sandbox_install_kind "$work"
kind_sandbox_create added-secret "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
note "worker image $image, made from $image_commit"
kind_k get runtimeclass gvisor -o yaml >"$evidence/runtimeclass.yaml"
kind_k get --raw "/api/v1/nodes/$kind_node/proxy/configz" >"$evidence/kubelet-configz.json"
note "kubelet: $(jq -c '.kubeletconfig | {syncFrequency, configMapAndSecretChangeDetectionStrategy}' "$evidence/kubelet-configz.json")"

cat >"$work/watch.sh" <<'EOW'
umask 077
for name in launcher gh private state; do mkdir -p "/var/run/legion/roles/planner/$name"; done
printf 'planner-own-file\n' >/var/run/legion/roles/planner/private/own.txt
last=unread
while :; do
  now='state='
  for file in /var/run/legion/roles/.added/*; do
    [ -e "$file" ] && now+="${file##*/}:$(cat "$file");"
  done
  if [ "$now" != "$last" ]; then printf '%s %s\n' "$(date +%s.%3N)" "$now"; last=$now; fi
  sleep 0.2
done
EOW

pod_spec() { # $1 = runtimeClassName or empty
  jq -n --arg image "$image" --arg runtime "$1" --arg secret "$secret" --rawfile watch "$work/watch.sh" '{
    restartPolicy: "Always", automountServiceAccountToken: false, enableServiceLinks: false,
    terminationGracePeriodSeconds: 5,
    securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000, fsGroupChangePolicy: "OnRootMismatch"},
    volumes: [
      {name: "role-runtime", emptyDir: {medium: "Memory"}},
      {name: "role-homes", emptyDir: {}},
      {name: "config", emptyDir: {}},
      {name: "role-added", secret: {secretName: $secret, optional: true, defaultMode: 288}}],
    containers: [{
      name: "roles", image: $image, imagePullPolicy: "IfNotPresent", command: ["/bin/bash", "-c", $watch], workingDir: "/",
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}, seccompProfile: {type: "RuntimeDefault"}},
      volumeMounts: [
        {name: "config", mountPath: "/var/run/legion/home/.config"},
        {name: "role-runtime", mountPath: "/var/run/legion/roles"},
        {name: "role-homes", mountPath: "/var/run/legion/roles/.homes"},
        {name: "role-added", mountPath: "/var/run/legion/roles/.added", readOnly: true}]}]
  } + (if $runtime == "" then {} else {runtimeClassName: $runtime} end)'
}
k() { kind_k -n legion "$@"; }

k get secret "$secret" >/dev/null 2>&1 && fail "the Secret exists before the pods"
note "the Secret $secret does not exist: $(k get secret "$secret" 2>&1 | tail -1)"
jq -n --argjson spec "$(pod_spec gvisor)" '{apiVersion: "agents.x-k8s.io/v1beta1", kind: "Sandbox", metadata: {name: "probe-gvisor"},
  spec: {operatingMode: "Running", podTemplate: {metadata: {labels: {probe: "added-secret"}}, spec: $spec}}}' >"$evidence/sandbox.json"
jq -n --argjson spec "$(pod_spec "")" '{apiVersion: "v1", kind: "Pod", metadata: {name: "probe-runc", labels: {probe: "added-secret"}}, spec: $spec}' >"$evidence/runc-pod.json"
k apply -f "$evidence/sandbox.json"
k apply -f "$evidence/runc-pod.json"
for _ in $(seq 60); do k get pod probe-gvisor >/dev/null 2>&1 && break; sleep 1; done
k wait --for=condition=Ready pod/probe-gvisor pod/probe-runc --timeout=300s
declare -A uid
for pod in probe-gvisor probe-runc; do
  uid[$pod]=$(k get pod "$pod" -o jsonpath='{.metadata.uid}')
  note "$pod uid ${uid[$pod]} runtimeClassName '$(k get pod "$pod" -o jsonpath='{.spec.runtimeClassName}')' started $(k get pod "$pod" -o jsonpath='{.status.startTime}'), its volume $(k get pod "$pod" -o json | jq -c '.spec.volumes[] | select(.name == "role-added")')"
done
kernel=$(k exec probe-gvisor -- dmesg)
[[ $kernel == *'Starting gVisor'* ]] || fail "the probe pod's own kernel is not gVisor's"
printf '%s\n' "$kernel" >"$evidence/probe-gvisor-dmesg.txt"
note "probe-gvisor's own kernel says: $(grep -m1 'Starting gVisor' <<<"$kernel"); $(docker exec "$kind_node" /usr/local/bin/runsc --version | tr '\n' ' ')"
note "the probe-gvisor container in containerd runs under: $(docker exec "$kind_node" crictl inspect "$(docker exec "$kind_node" crictl ps -q --name roles --pod "$(docker exec "$kind_node" crictl pods -q --name probe-gvisor)")" | jq -r '.info.runtimeType')"

seen() { # $1 pod, $2 exact state: the pod's own time at which it first read that state
  k logs "$1" | awk -v want="$2" '$2 == want {t = $1} END {if (t) print t}'
}
await_state() { # $1 step, $2 the time of the write, $3 exact state
  local pod at
  for pod in probe-gvisor probe-runc; do
    at=
    for _ in $(seq 300); do
      [ "$(k logs "$pod" --tail=1 | awk '{print $2}')" = "$3" ] && at=$(seen "$pod" "$3") && break
      sleep 1
    done
    [ -n "$at" ] || fail "$1: $pod did not show '$3' within 300 s; it shows: $(k logs "$pod" --tail=1)"
    printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$pod" "$2" "$at" "$(jq -n --argjson a "$2" --argjson b "$at" '($b - $a) * 1000 | round / 1000')" | tee -a "$timings"
    [ "$(k get pod "$pod" -o jsonpath='{.metadata.uid}')" = "${uid[$pod]}" ] || fail "$1: $pod is another pod now"
    [ "$(k get pod "$pod" -o jsonpath='{.status.containerStatuses[0].restartCount}')" = 0 ] || fail "$1: $pod's container restarted"
  done
}
now() { date +%s.%3N; }
patch_secret() { k patch secret "$secret" --type=merge -p "$1" >/dev/null; }

await_state absent-at-start "$(now)" 'state='

agent_view() { # $1 key, $2 value: role-init's namespace for the slot planner
  k exec probe-gvisor -- env KEY="$1" bash -c '
    exec 3>/tmp/probe-status
    exec unshare --user --map-root-user --mount --ipc --pid --fork -- /opt/legion/bin/legion launcher role-init \
      --roles-dir /var/run/legion/roles --role planner --generation "$(date +%s)" --status-fd 3 -- /bin/bash -c '"'"'
        echo "uid=$(id -u) pid1=$(tr "\0" " " </proc/1/cmdline | cut -c1-60)"
        echo "own-file=$(cat /var/run/legion/private/own.txt)"
        echo "roles-dir-entries=$(ls -A /var/run/legion/roles | wc -l)"
        if out=$(cat "/var/run/legion/roles/.added/$KEY" 2>&1); then echo "added-file=READ:$out"; else echo "added-file=refused: $out"; fi
        if out=$(ls -A /var/run/legion/roles/.added 2>&1); then echo "added-dir=LISTED:$out"; else echo "added-dir=refused: $out"; fi
        echo "mounts-of-added-in-view=$(grep -c "/roles/.added" /proc/self/mountinfo)"
        echo "processes-in-view=$(ls -d /proc/[0-9]* | wc -l)"
      '"'"'' 2>&1
}
check_hidden() { # $1 step, $2 key, $3 value
  local launcher view
  launcher=$(k exec probe-gvisor -- cat "$roles/.added/$2")
  [ "$launcher" = "$3" ] || fail "$1: the launcher's own view reads '$launcher', not $3, so the check of the agent's view would prove nothing"
  view=$(agent_view "$2" "$3") || fail "$1: role-init did not run the agent's view: $view"
  printf '== %s: the launcher reads %s=%s\n%s\n' "$1" "$2" "$launcher" "$view" | tee -a "$evidence/agent-view.txt"
  grep -qx 'own-file=planner-own-file' <<<"$view" || fail "$1: the agent cannot read its own file, so its refusal below proves nothing"
  grep -q '^added-file=refused: ' <<<"$view" || fail "$1: the agent's namespace read the added file"
  grep -q '^added-dir=refused: ' <<<"$view" || fail "$1: the agent's namespace listed the added directory"
  grep -qx 'roles-dir-entries=0' <<<"$view" || fail "$1: the agent's namespace sees entries of the roles directory"
  ! grep -qF "$3" <<<"$view" || fail "$1: the value shows in the agent's view"
}

at=$(now)
k create secret generic "$secret" --from-literal=implementer-k=synthetic-0 >/dev/null
await_state create "$at" 'state=implementer-k:synthetic-0;'
check_hidden after-create implementer-k synthetic-0
for i in 1 2 3 4 5; do
  sleep $((RANDOM % 45))
  at=$(now)
  patch_secret "{\"stringData\":{\"implementer-k\":\"synthetic-$i\"}}"
  await_state "update-$i" "$at" "state=implementer-k:synthetic-$i;"
done
sleep $((RANDOM % 45))
at=$(now)
patch_secret '{"stringData":{"security-reviewer":"synthetic-second"}}'
await_state add-second-key "$at" 'state=implementer-k:synthetic-5;security-reviewer:synthetic-second;'
check_hidden after-second-key security-reviewer synthetic-second
sleep $((RANDOM % 45))
at=$(now)
patch_secret '{"data":{"implementer-k":null}}'
await_state remove-key "$at" 'state=security-reviewer:synthetic-second;'
sleep $((RANDOM % 45))
at=$(now)
patch_secret '{"data":{"security-reviewer":null}}'
await_state remove-last-key "$at" 'state='
at=$(now)
patch_secret '{"stringData":{"implementer-k":"synthetic-again"}}'
await_state add-after-empty "$at" 'state=implementer-k:synthetic-again;'

{ echo '```'; column -t "$timings"; cat "$evidence/agent-view.txt"; echo '```'; } >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
column -t "$timings"
note "PASS: the same two pods saw every change, and the agent's namespace read none of it"
