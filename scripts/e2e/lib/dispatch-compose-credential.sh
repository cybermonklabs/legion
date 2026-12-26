# shellcheck shell=bash

# dispatch_credential_write_env FILE writes the caller's proof settings for Compose, not a shell.
dispatch_credential_write_env() {
  local -
  set +x
  local setting
  (
    umask 077
    {
      for setting in \
        "ENVOY_IMAGE_TAG=${image_tag?}" \
        "DATABASE_URL=${database_url?}" \
        "DISPATCH_AGENT_TOKEN=${agent_token?}" \
        "DISPATCH_LISTEN_HOST=${listen_host?}" \
        "DISPATCH_PORT=${port?}" \
        "DISPATCH_SERVER_URL=http://${listen_host?}:${port?}" \
        "NATS_URLS=${NATS_URLS?}" \
        "ENVOY_URL=${ENVOY_URL?}" \
        "ENVOY_TOKEN=${ENVOY_TOKEN?}" \
        "ENVOY_ACCOUNT_TOKEN_FILE=${listener_token_file?}"; do
        printf '%s\n' "${setting//\$/\$\$}"
      done
      if [ -n "${nats_token_dir?}" ]; then
        setting="DISPATCH_NATS_TOKEN_DIR=$nats_token_dir"
        printf '%s\n' "${setting//\$/\$\$}"
      fi
    } >"$1"
  )
}

# dispatch_credential_write_limits FILE caps the smoke proof, not production Dispatch.
dispatch_credential_write_limits() {
  local -
  set +x
  printf '%s\n' 'services:' '  dispatch:' '    cpus: 2' '    mem_limit: 2g' >"$1"
}
