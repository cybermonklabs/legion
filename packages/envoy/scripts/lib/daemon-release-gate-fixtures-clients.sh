# shellcheck shell=bash
# shellcheck disable=SC2154 # every variable read here is set by the harness or the test that sources this file
# shellcheck disable=SC2034 # each constant here is read by the scenario files that source it after this

readonly lean_image="us-west1-docker.pkg.dev/example-project/legion/worker-lean@sha256:2222"
readonly session_image="us-west1-docker.pkg.dev/example-project/legion/agent-session@sha256:3333"
readonly sessions_project="deployment-sessions"
sessions_stack() {
  mkdir -p "${case_root}/files/sessions"
  project sessions "$sessions_project"
  printf 'config:\n  %s:image: %s\n  %s:defaultSize: default\n' "${2:-$sessions_project}" "$1" "${2:-$sessions_project}" \
    >"${case_root}/files/sessions/Pulumi.prod.yaml"
}
golden() {
  local file
  file="${case_root}/files/legion/testdata/${1,,}-legion.yaml"
  [ -d "${file%/*}" ] || mkdir -p "${file%/*}"
  printf 'project: %s\nruntime:\n  kubernetes:\n    namespace: legion\n    image: %s\n' "$1" "$lean_image" >"$file"
  [ -z "${2:-}" ] || printf '    plugins:\n      pi_legion: 19.28.1\n      pi_envoy: %s\n' "$2" >>"$file"
}
readonly linux_fleet="    - key: LINUX
      replicas: 1
      image: ${lean_image}
      daemonImage: ${worker_a}"
readonly client_fleet="    - key: SMOKE
      replicas: 0
      image: ${worker_smoke}
${linux_fleet}
    - key: INFRA
      replicas: 1
      image: ${infra_image}
      daemonImage: ${worker_a}"

clients_fixture() {
  legion_stack "$1"
  golden LINUX
  worker_image "$worker_a" "$ahead_rev"
  worker_image "$lean_image" "$identical_rev"
  sessions_stack "$2"
  dotfiles 17.40.0
  tag pi-envoy-v17.40.0 "$ahead_rev"
  tag "pi-envoy-v${linked_envoy}" "$ahead_rev"
  tag claude-envoy-v4.0.0 "$identical_rev"
  tag pi-envoy-v16.12.1 "$behind_rev"
  tag claude-envoy-v1.0.0 "$behind_rev"
  compare "$ahead_rev" ahead 0
  compare "$identical_rev" identical 0
  compare "$behind_rev" behind 12
}

clients_open() {
  clients_fixture "$client_fleet" "$session_image"
  golden INFRA
  worker_image "$infra_image" "$ahead_rev"
  worker_image "$session_image" "$ahead_rev"
}
clients_background() {
  clients_open
  clients_background_tags
}

clients_background_tags() {
  tag pi-envoy-v16.12.1 "$ahead_rev"
  tag claude-envoy-v1.0.0 "$ahead_rev"
}

readonly envoy_behind_rev="ffffffffffffffffffffffffffffffffffffffff"
readonly pi_envoy_ahead="pi-envoy 17.40.0 from pi-envoy-v17.40.0 at ${ahead_rev} (ahead of ${commit})"
readonly claude_note="; the version legion-plugins serves for >=1.0.0"
readonly claude_served="claude-envoy 4.0.0 from claude-envoy-v4.0.0 at ${identical_rev} (identical to ${commit})${claude_note}"
box_case() {
  new_case "$1"
  clients_fixture "$linux_fleet" "$lean_image"
  clients_background_tags
  box_release_tags
}

box_case_full_fleet() {
  new_case "$1"
  clients_background
  box_release_tags
}

box_release_tags() {
  tag pi-envoy-v17.39.0 "$envoy_behind_rev"
  tag claude-envoy-v3.3.0 "$behind_rev"
  compare "$envoy_behind_rev" behind 300
}
readonly daemon_label="(the pi-envoy its daemon installs)"
linked_note() {
  printf '; the pair its legion links, as legion/testdata/%s-legion.yaml sets no runtime.kubernetes.plugins' \
    "${1,,}"
}
golden_note() {
  printf '; legion/testdata/%s-legion.yaml sets it as runtime.kubernetes.plugins.pi_envoy' \
    "${1,,}"
}
claude_install() {
  local config="${case_root}/home/.dotfiles/.claude" path="${3:-}"
  if [ -z "$path" ]; then
    path="${config}/plugins/cache/legion-plugins/claude-envoy/$2"
    mkdir -p "$path"
    printf '{"name": "@sjawhar/claude-envoy", "version": "%s"}\n' "$2" >"$path/package.json"
  fi
  mkdir -p "${config}/plugins"
  printf '{"version": 2, "plugins": {"claude-envoy@legion-plugins": [{"scope": "user", "installPath": "%s", "version": "%s"}]}}\n' \
    "$path" "$1" >"${config}/plugins/installed_plugins.json"
}
