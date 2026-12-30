# shellcheck shell=bash

hub_file_name() {
  local statefulset=$1 auth_conf=$2 hash
  hash=$(sed -E \
    -e '/^server_metadata: \{"envoy-file": "[^"\\]*"\}$/d' \
    -e '/^server_metadata: \{/s/, "envoy-file": "[^"\\]*"//' \
    -e '/^server_metadata: \{/s/\{"envoy-file": "[^"\\]*", /{/' "$auth_conf" | sha256sum)
  printf '%s-config-%s\n' "$statefulset" "${hash%% *}"
}
