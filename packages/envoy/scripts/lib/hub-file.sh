# shellcheck shell=bash

hub_file_name() {
  local statefulset=$1 auth_conf=$2 hash
  hash=$(sha256sum <"$auth_conf")
  printf '%s-config-%s\n' "$statefulset" "${hash%% *}"
}

hub_auth_conf() {
  local namespace=$1 statefulset=$2 hub=$3 auth_conf=$4 of volume sources kind configmap key object status held=""
  shift 4
  of="the StatefulSet $namespace/$statefulset"
  volume="the volume config of $of"
  sources=$(jq -r '
    def writes_auth_conf: .path | split("/") | map(select(. != "" and . != ".")) == ["auth.conf"];
    first(.spec.template.spec.volumes[]? | select(.name == "config"))
    | if .configMap then {configMap} elif .projected then .projected.sources[]? else empty end
    | if .configMap.items then .configMap.name as $name | .configMap.items[] | select(writes_auth_conf) | ["item", $name, .key]
      elif .configMap then ["whole", .configMap.name, "auth.conf"]
      elif .downwardAPI then .downwardAPI.items[]? | select(writes_auth_conf) | ["annotation"]
      else ["other"] end
    | @tsv' "$hub") || { echo "$of could not be read"; return 1; }
  if ! jq -e 'any(.spec.template.spec.volumes[]?; .name == "config" and (.configMap or .projected))' "$hub" >/dev/null; then
    echo "$of has no volume config that takes its files from a ConfigMap"
    return 1
  fi
  while IFS=$'\t' read -r kind configmap key; do
    case "$kind" in
      "") continue ;;
      annotation) echo "$volume takes auth.conf from an annotation"; return 1 ;;
      other) echo "$volume takes a file from something other than a ConfigMap or an annotation"; return 1 ;;
    esac
    object="the ConfigMap $namespace/$configmap"
    if ! "$@" "$configmap" >"$auth_conf.configmap"; then
      echo "$object of $of could not be read: $(cat "$auth_conf.configmap")"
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
  echo "$held"
}
