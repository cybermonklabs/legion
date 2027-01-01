# shellcheck shell=bash

hub_file_name() {
  local statefulset=$1 auth_conf=$2 hash
  hash=$(sed -E \
    -e '/^server_metadata: \{"envoy-file": "[^"\\]*"\}$/d' \
    -e '/^server_metadata: \{/s/, "envoy-file": "[^"\\]*"//' \
    -e '/^server_metadata: \{/s/\{"envoy-file": "[^"\\]*", /{/' "$auth_conf" | sha256sum)
  printf '%s-config-%s\n' "$statefulset" "${hash%% *}"
}

settled_hub_servers() {
  jq -r -e '(.spec.replicas // 1) as $want | (.spec.ordinals.start // 0) as $first | .metadata.name as $name | .status as $is
    | if $name == null or .metadata.generation == null or $is.observedGeneration != .metadata.generation
        or $is.replicas != $want or $is.updatedReplicas != $want
        or $is.updateRevision == null or $is.currentRevision != $is.updateRevision then error("changing")
      else range($first; $first + $want) | "\($name)-\(.)" end' "$1" 2>/dev/null
}

read_hub_object() {
  local namespace=$1 kind=$2 name=$3 into=$4
  shift 4
  "$@" -n "$namespace" get "$kind" -o json -- "$name" >"$into" 2>"$into.unread" && return
  grep -m1 '[^[:space:]]' "$into.unread" || true
  return 1
}

hub_auth_conf() {
  local namespace=$1 statefulset=$2 hub=$3 auth_conf=$4 of why volume sources kind configmap key object status held=""
  shift 4
  of="the StatefulSet $namespace/$statefulset"
  sources=$(jq -r '
    def writes_auth_conf: .path | split("/") | map(select(. != "" and . != ".")) == ["auth.conf"];
    [.spec.template.spec.volumes[]? | select(.name == "config" or .name == "hub-file")]
    | if length > 1 then {both: true} else .[0] | {volume: .name},
        (if .configMap then {configMap} elif .projected then .projected.sources[]? else {unmounted: true} end) end
    | if .both then ["both"]
      elif has("volume") then ["volume", .volume]
      elif .unmounted then ["unmounted"]
      elif .configMap.items then .configMap.name as $name | .configMap.items[] | select(writes_auth_conf) | ["item", $name, .key]
      elif .configMap then ["whole", .configMap.name, "auth.conf"]
      elif .downwardAPI then .downwardAPI.items[]? | select(writes_auth_conf) | ["annotation"]
      else ["other"] end
    | @tsv' "$hub") || { echo "$of could not be read"; return 1; }
  while IFS=$'\t' read -r kind configmap key; do
    case "$kind" in
      "") continue ;;
      volume) volume="the volume $configmap of $of"; continue ;;
      both) echo "$of has both a volume config and a volume hub-file"; return 1 ;;
      unmounted) echo "$of has no volume config or hub-file that takes its files from a ConfigMap"; return 1 ;;
      annotation) echo "$volume takes auth.conf from an annotation"; return 1 ;;
      other) echo "$volume takes a file from something other than a ConfigMap or an annotation"; return 1 ;;
    esac
    object="the ConfigMap $namespace/$configmap"
    if ! why=$(read_hub_object "$namespace" configmap "$configmap" "$auth_conf.configmap" "$@"); then
      echo "$object of $of could not be read: $why"
      return 1
    fi
    status=0
    jq -js --arg key "$key" 'if length != 1 then halt_error(11)
      elif .[0].binaryData // {} | has($key) then halt_error(12)
      elif .[0].data // {} | has($key) then .[0].data[$key]
      else halt_error(10) end' "$auth_conf.configmap" >"$auth_conf.next" 2>/dev/null || status=$?
    case "$status" in
      0) ;;
      10)
        [ "$kind" = item ] || continue
        echo "$object holds no $key, which $volume names"
        return 1
        ;;
      12) echo "$object holds its $key as binary data, which no render of a hub does"; return 1 ;;
      *) echo "$object is no JSON object that holds auth.conf"; return 1 ;;
    esac
    if [ -n "$held" ]; then
      echo "$volume names two sources of auth.conf: the ConfigMaps $held and $configmap"
      return 1
    fi
    held=$configmap
    mv "$auth_conf.next" "$auth_conf"
  done <<<"$sources"
  if [ -z "$held" ]; then
    echo "$volume gives no auth.conf"
    return 1
  fi
  object="the ConfigMap $namespace/$held"
  if [ ! -s "$auth_conf" ]; then
    echo "$object holds an empty auth.conf"
    return 1
  fi
  if [ "$held" != "$statefulset-config" ] && [ "$held" != "$(hub_file_name "$statefulset" "$auth_conf")" ]; then
    echo "$object is not named $statefulset-config, and its name does not hold the hash of its auth.conf"
    return 1
  fi
  if ! why=$(read_hub_object "$namespace" statefulset "$statefulset" "$auth_conf.hub" "$@"); then
    echo "$of could not be read again after its auth.conf: $why"
    return 1
  fi
  if ! jq -e -s '.[0].metadata.resourceVersion == .[1].metadata.resourceVersion' "$hub" "$auth_conf.hub" >/dev/null 2>&1; then
    echo "$of changed while its auth.conf was read: run the gate again"
    return 1
  fi
  echo "$held"
}
