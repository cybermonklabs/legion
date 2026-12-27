# shellcheck shell=bash
# shellcheck disable=SC2154 # work and pin are the gate's

in_image() {
  local status=0
  if ! [[ $1 =~ @sha256:[0-9a-f]+$ ]]; then
    printf '%s is not pinned by digest, so the image docker holds under that name need not be the one deployed\n' "$1" >"$work/err"
    return 125
  fi
  docker run --rm --quiet --network none --read-only --cap-drop ALL --security-opt no-new-privileges \
    --entrypoint "$2" "$1" "${@:3}" </dev/null 2>"$work/run.err" || status=$?
  awk '!/^Run \047/ && NF { line = $0 } END { print line }' "$work/run.err" >"$work/err"
  return "$status"
}

declare -A version_reads=()
load_version() {
  local text
  [ -z "${version_reads[$1]+read}" ] || return 0
  if text=$(in_image "$1" /opt/legion/bin/legion version); then
    version_reads[$1]="ok"$'\n'"$text"
  else
    version_reads[$1]="error $(first_line "$work/err")"
  fi
}

read_clients() {
  local ref=$1 client text name status answer
  for client in pi-envoy claude-envoy; do
    status=0
    text=$(in_image "$ref" cat "/opt/legion/${client}/package.json") || status=$?
    if [ "$status" = 125 ]; then
      printf 'error cannot run %s: %s\n' "$ref" "$(first_line "$work/err")"
      return
    elif [ "$status" != 0 ]; then
      printf 'error %s carries no @sjawhar/%s at /opt/legion/%s/package.json: %s\n' "$ref" "$client" "$client" "$(first_line "$work/err")"
      return
    fi
    name=$(jq -r '.name // ""' <<<"$text" 2>/dev/null) || name=""
    if [ "$name" != "@sjawhar/${client}" ]; then
      printf "error %s's /opt/legion/%s/package.json names %s, not @sjawhar/%s\n" "$ref" "$client" "$(printable "${name:-no package}")" "$client"
      return
    fi
  done
  answer=${version_reads[$ref]}
  if [ "${answer%%$'\n'*}" != ok ]; then
    printf "error cannot run %s's /opt/legion/bin/legion version: %s\n" "$ref" "${answer#error }"
    return
  fi
  text=$(head -n 1 <<<"${answer#ok$'\n'}")
  if ! [[ $text =~ ^legion\ [^\ ]+\ commit\ ([0-9a-f]{7,40})$ ]]; then
    printf "error %s's /opt/legion/bin/legion version names no build commit: %s\n" "$ref" "$(printable "$text")"
    return
  fi
  printf 'commit %s\n' "${BASH_REMATCH[1]}"
}

declare -A client_reads=()
client_image() {
  local surface=$1 ref=$2 answer
  compared=$((compared + 1))
  load_version "$ref"
  [ -n "${client_reads[$ref]+read}" ] || client_reads[$ref]=$(read_clients "$ref")
  answer=${client_reads[$ref]}
  case "$answer" in
    "commit "*) compare_revision "$surface (pi-envoy and claude-envoy)" "${answer#commit }" "${answer#commit }" "" ;;
    *)
      printf 'UNKNOWN: %s: %s\n' "$surface" "${answer#error }"
      unknown=$((unknown + 1))
      ;;
  esac
}

project_pi_envoy() {
  gate_python "$@" <<'PY'
import json
import sys

import yaml

file, project, image = sys.argv[1:4]
with open(file, encoding="utf-8") as handle:
    config = json.load(handle)["projects"][project].get("daemonConfig")
name = "daemonConfig"
if not isinstance(config, str) or not config.strip():
    sys.exit(f"sets no {name} with rendered legion.yaml")
try:
    document = yaml.safe_load(config)
except yaml.YAMLError as error:
    sys.exit(f"{name} is not YAML: {str(error).splitlines()[0]}")
if not isinstance(document, dict):
    sys.exit(f"{name} is not a mapping")
# Every kubernetes project's render holds runtime.kubernetes even when it sets no plugins.
node = document
for key, field in (("runtime", "runtime"), ("kubernetes", "runtime.kubernetes")):
    node = node.get(key)
    if node is None:
        sys.exit(f"{name} sets no runtime.kubernetes, which every kubernetes project's render holds")
    if not isinstance(node, dict):
        sys.exit(f"{name}'s {field} is not a mapping")
if node.get("image") != image:
    sys.exit(f"{name}'s runtime.kubernetes.image does not match the manifest image")
plugins = node.get("plugins")
if plugins is None:
    sys.exit(0)
version = plugins.get("pi_envoy") if isinstance(plugins, dict) else None
if not isinstance(version, str) or not version or not version.isprintable():
    sys.exit(f"{name} sets runtime.kubernetes.plugins to {json.dumps(plugins, default=str)}, which names no pi_envoy this gate can read")
print(version)
PY
}

project_clients() {
  local project_key=$1 worker_ref=$2 ref=$3 pin_kind=$4 version answer second
  local label="$project_key $pin_kind (the pi-envoy its daemon installs)"
  compared=$((compared + 1))
  if ! project_pi_envoy "$work/python.out" "$work/entries.json" "$project_key" "$worker_ref"; then
    printf 'UNKNOWN: %s: %s\n' "$label" "$(last_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  version=$(<"$work/python.out")
  client_image "$project_key image" "$worker_ref"
  if [ -n "$version" ]; then
    judge_release "$label" pi-envoy "$version" "; the deployment's daemonConfig sets runtime.kubernetes.plugins.pi_envoy"
    return
  fi
  load_version "$ref"
  answer=${version_reads[$ref]}
  if [ "${answer%%$'\n'*}" != ok ]; then
    printf "UNKNOWN: %s: cannot run %s's /opt/legion/bin/legion version: %s\n" "$label" "$ref" "${answer#error }"
    unknown=$((unknown + 1))
    return
  fi
  second=$(sed -n 2p <<<"${answer#ok$'\n'}")
  if [ -z "$second" ]; then
    printf "UNKNOWN: %s: %s's /opt/legion/bin/legion version links no plugin pair, and daemonConfig sets no runtime.kubernetes.plugins\n" "$label" "$ref"
    unknown=$((unknown + 1))
    return
  fi
  if ! [[ $second =~ ^plugins\ @sjawhar/pi-legion\ [^\ ]+\ @sjawhar/pi-envoy\ ([0-9A-Za-z.+-]+)$ ]]; then
    printf "UNKNOWN: %s: %s's /opt/legion/bin/legion version prints \"%s\" as its second line, which names no @sjawhar/pi-envoy version\n" "$label" "$ref" "$(printable "$second")"
    unknown=$((unknown + 1))
    return
  fi
  judge_release "$label" pi-envoy "${BASH_REMATCH[1]}" "; the pair its legion links, as daemonConfig sets no runtime.kubernetes.plugins"
}

sessions_image() {
  local name path setting
  if ! IFS=$'\t' read -r _ name path setting <"$work/image-pins"; then
    echo "UNKNOWN: no session image pin was read"
    unknown=$((unknown + 1))
    return
  fi
  if image_pin "$name" "$path" "$setting"; then
    client_image "$name image" "$pin"
  fi
}
