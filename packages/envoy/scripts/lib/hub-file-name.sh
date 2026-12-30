# shellcheck shell=bash

hub_file_name() {
  local statefulset=$1 auth_conf=$2 hash
  hash=$(sha256sum <"$auth_conf")
  printf '%s-config-%s\n' "$statefulset" "${hash%% *}"
}
