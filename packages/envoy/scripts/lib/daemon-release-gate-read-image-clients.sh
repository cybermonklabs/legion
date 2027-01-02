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

read_clients() {
  local ref=$1 text
  if ! text=$(in_image "$ref" /opt/legion/bin/legion version); then
    printf "error cannot run %s's /opt/legion/bin/legion version: %s\n" "$ref" "$(first_line "$work/err")"
    return
  fi
  text=$(head -n 1 <<<"$text")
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
  [ -n "${client_reads[$ref]+read}" ] || client_reads[$ref]=$(read_clients "$ref")
  answer=${client_reads[$ref]}
  case "$answer" in
    "commit "*) compare_revision "$surface" "${answer#commit }" "${answer#commit }" "" ;;
    *)
      printf 'UNKNOWN: %s: %s\n' "$surface" "${answer#error }"
      unknown=$((unknown + 1))
      ;;
  esac
}

rendered_worker_image() {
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
node = document
for key, field in (("runtime", "runtime"), ("kubernetes", "runtime.kubernetes")):
    node = node.get(key)
    if node is None:
        sys.exit(f"{name} sets no runtime.kubernetes, which every kubernetes project's render holds")
    if not isinstance(node, dict):
        sys.exit(f"{name}'s {field} is not a mapping")
if node.get("image") != image:
    sys.exit(f"{name}'s runtime.kubernetes.image does not match the manifest image")
PY
}

project_clients() {
  local project_key=$1 worker_ref=$2
  if ! rendered_worker_image "$work/python.out" "$work/entries.json" "$project_key" "$worker_ref"; then
    printf 'UNKNOWN: %s image: %s\n' "$project_key" "$(last_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  client_image "$project_key image" "$worker_ref"
}

sessions_image() {
  local key="sessions image"
  stack_pin "$key" sessions image || return 0
  client_image "$key" "$pin"
}
