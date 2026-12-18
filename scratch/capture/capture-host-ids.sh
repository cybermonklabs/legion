#!/usr/bin/env bash
# Never merged: INFRA-8857 t-spikes step 2. The raw output of each command the identity writer
# will parse, one file per command: <label>.txt is the command line and its stdout, <label>.stderr
# and <label>.status the rest. trimmed/ holds the fields the writer reads of the two Docker reads.
set -uo pipefail
out=${1:?usage: capture-host-ids.sh <directory>}
mkdir -p "$out/trimmed"
cap() {
  local label=$1 arg line='# command:'
  shift
  for arg in "$@"; do line+=" '${arg//\'/\'\\\'\'}'"; done
  printf '%s\n' "$line" > "$out/$label.txt"
  "$@" >> "$out/$label.txt" 2> "$out/$label.stderr"
  echo $? > "$out/$label.status"
}
docker_host=${LEGION_TEST_DOCKER_HOST:-}
cap docker-server env "DOCKER_HOST=$docker_host" docker version --format '{{json .Server}}'
cap docker-info env "DOCKER_HOST=$docker_host" docker info --format '{{json .}}'
cap uname uname -r -m
cap clk-tck getconf CLK_TCK
cap pid-max cat /proc/sys/kernel/pid_max
cap ptrace-scope cat /proc/sys/kernel/yama/ptrace_scope
cap id-ru id -ru
cap id-u id -u
cap id-rg id -rg
cap id-g id -g
cap id-G id -G
cap sudo-n-true sudo -n true
cap apparmor-userns cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns
if [ "$(cat "$out/docker-server.status")" = 0 ]; then
  tail -n +2 "$out/docker-server.txt" | jq -S '{Version, ApiVersion, MinAPIVersion, Os, Arch, Components: [.Components[] | {Name, Version, Details: (.Details | {ApiVersion, GitCommit})}]}' > "$out/trimmed/docker-server.json"
fi
if [ "$(cat "$out/docker-info.status")" = 0 ]; then
  tail -n +2 "$out/docker-info.txt" | jq -S '{ServerVersion, Driver, DriverStatus, CgroupDriver, CgroupVersion, ContainerdCommit, RuncCommit, InitCommit, SecurityOptions, Runtimes: (.Runtimes | keys), DefaultRuntime, OSType, Architecture, KernelVersion}' > "$out/trimmed/docker-info.json"
fi
for f in "$out"/*.status; do printf '%s %s\n' "$(basename "$f" .status)" "$(cat "$f")"; done
