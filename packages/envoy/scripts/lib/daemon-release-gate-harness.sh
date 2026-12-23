# shellcheck shell=bash
# shellcheck disable=SC2034 # each constant and builder here is read by the scenarios that source it
: "${script:?set script, the gate under test, before sourcing this harness}"
readonly worker_a="ghcr.io/cybermonklabs/legion-worker@sha256:aaaa"
readonly worker_b="ghcr.io/cybermonklabs/legion-worker@sha256:bbbb"
readonly worker_smoke="ghcr.io/cybermonklabs/legion-worker@sha256:5555"
readonly infra_image="us-west1-docker.pkg.dev/example-project/legion/worker-infra@sha256:1111"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
trap 'rm -rf "$temporary_dir"' EXIT
mkdir -p "${temporary_dir}/bin"
fake() {
  { printf '#!%s\n' "$BASH" && cat; } >"$1"
  chmod +x "$1"
}

readonly commit="52b3cf5c1b6c7f42f6b8d2a1e3c4d5e6f7a8b9c0"
readonly deployment="example-org/deployment"
readonly deployment_head="eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
readonly legion="https://github.com/cybermonklabs/legion"
readonly other_source="https://github.com/example-org/deployment"
readonly old_name="https://github.com/sjawhar/legion"
readonly ahead_rev="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
readonly identical_rev="bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
readonly behind_rev="cccccccccccccccccccccccccccccccccccccccc"
readonly other_rev="dddddddddddddddddddddddddddddddddddddddd"
readonly server_rev="1234567890abcdef1234567890abcdef12345678"
readonly legion_project="deployment-legion"
readonly envoy_project="deployment-envoy"
readonly cluster_project="deployment-envoy-cluster"
readonly dispatch_project="deployment-dispatch"
readonly envoy_pin="ghcr.io/cybermonklabs/legion/envoy@sha256:e001"
readonly cluster_pin="ghcr.io/cybermonklabs/legion/envoy@sha256:e002"
readonly server_pin="ghcr.io/cybermonklabs/legion/envoy@sha256:e003"
readonly dispatch_listener_pin="ghcr.io/cybermonklabs/legion/envoy@sha256:e004"

fake "${temporary_dir}/bin/gh" <<'EOF'
printf 'gh %s\n' "$*" >>"${FAKE_CALLS:?}"
[ "$1" = api ] || { echo "fake gh: unexpected command: $*" >&2; exit 2; }
shift
endpoint=""
query=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -H) shift 2 ;;
    --jq) query=$2 && shift 2 ;;
    repos/*) endpoint=$1 && shift ;;
    *) echo "fake gh: unexpected argument: $1" >&2; exit 2 ;;
  esac
done
[ -n "$endpoint" ] || { echo "fake gh: no endpoint" >&2; exit 2; }
path=${endpoint%%\?*}
refusal="${FAKE_ROOT:?}/refuse/${path//\//_}"
[ ! -f "$refusal" ] || { cat "$refusal" >&2; exit 1; }
case "$path" in
  repos/"${FAKE_DEPLOYMENT:?}"/contents/*)
    file="${FAKE_ROOT}/files/${path#repos/"${FAKE_DEPLOYMENT}"/contents/}"
    if [ -d "$file" ]; then
      [ "${FAKE_LIST_DOWN:-0}" != 1 ] || { echo "${FAKE_LIST_DOWN_TEXT:-gh: Server Error (HTTP 500)}" >&2; exit 1; }
      extra="${FAKE_ROOT}/listing-extra.json"
      [ -f "$extra" ] || extra=/dev/null
      {
        find "$file" -mindepth 1 -maxdepth 1 -printf '%f\t%y\n' | sort |
          jq -R -s 'split("\n") | map(select(length > 0) | split("\t") | {name: .[0], type: ({"f": "file", "d": "dir", "l": "symlink"}[.[1]] // "file")} | .download_url = (if .type == "file" then "https://raw.example/" + .name else null end))'
        cat "$extra"
      } | jq -s 'add // [] | .[0:1000]' | jq -r "$query"
      exit 0
    fi
    [ -f "$file" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    encoding=base64
    if [ -f "${FAKE_ROOT}/encoding-none" ] && grep -qxF -- "${path#repos/"${FAKE_DEPLOYMENT}"/contents/}" "${FAKE_ROOT}/encoding-none"; then
      encoding=none
    fi
    case "$query" in
      .content) ;;
      ".encoding, .content") echo "$encoding" ;;
      *) echo "fake gh: unexpected query for a file: $query" >&2; exit 2 ;;
    esac
    if [ "$encoding" = base64 ]; then base64 -w 76 <"$file"; else echo; fi
    ;;
  repos/"${FAKE_DEPLOYMENT}"/commits/HEAD) echo "${FAKE_HEAD:?}" ;;
  repos/"${FAKE_DEPLOYMENT}"/git/trees/*)
    python3 - "${FAKE_ROOT}/files" "${FAKE_ROOT}/tree-extra.json" "${FAKE_ROOT}/tree-truncated" "${path##*/}" <<'PY'
import hashlib
import json
import os
import sys

root, extra, truncated, sha = sys.argv[1:5]


def blob(data):
    return hashlib.sha1(b"blob %d\0" % len(data) + data).hexdigest()


entries = []
for directory, dirs, files in os.walk(root):
    for name in sorted(dirs + files):
        path = os.path.join(directory, name)
        relative = os.path.relpath(path, root)
        if os.path.islink(path):
            entries.append({"path": relative, "mode": "120000", "type": "blob", "sha": blob(os.fsencode(os.readlink(path)))})
        elif os.path.isfile(path):
            with open(path, "rb") as handle:
                entries.append({"path": relative, "mode": "100644", "type": "blob", "sha": blob(handle.read())})
        elif os.path.isdir(path):
            entries.append({"path": relative, "mode": "040000", "type": "tree", "sha": "0" * 40})
if os.path.exists(extra):
    with open(extra) as handle:
        entries += json.load(handle)
print(json.dumps({"sha": sha, "tree": entries, "truncated": os.path.exists(truncated)}))
PY
    ;;
  repos/"${FAKE_DEPLOYMENT}"/tarball/*)
    top="${FAKE_DEPLOYMENT//\//-}-${path##*/}"
    if [ -e "${FAKE_ROOT}/corrupt-archive" ]; then
      echo "this is no archive"
    elif [ -f "${FAKE_ROOT}/archive.tgz" ]; then
      cat "${FAKE_ROOT}/archive.tgz"
    elif [ -f "${FAKE_ROOT}/archive-omit" ] || [ -d "${FAKE_ROOT}/archive-subst" ]; then
      served="${FAKE_ROOT}/archive-served"
      rm -rf "$served" && cp -a "${FAKE_ROOT}/files" "$served"
      if [ -f "${FAKE_ROOT}/archive-omit" ]; then
        while IFS= read -r omitted; do rm -rf "${served:?}/${omitted}"; done <"${FAKE_ROOT}/archive-omit"
      fi
      [ ! -d "${FAKE_ROOT}/archive-subst" ] || cp -a "${FAKE_ROOT}/archive-subst/." "$served/"
      tar -czf - --sort=name -C "$served" --transform "s,^\\.,${top},S" .
    else
      tar -czf - --sort=name -C "${FAKE_ROOT}/files" --transform "s,^\\.,${top},S" .
    fi
    ;;
  repos/cybermonklabs/legion/compare/*)
    [ "${FAKE_API_DOWN:-0}" != 1 ] || { echo "error connecting to api.github.com" >&2; exit 1; }
    head="${path##*...}"
    [ -f "${FAKE_ROOT}/compare/${head}" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    printf '%s\n' "$(<"${FAKE_ROOT}/compare/${head}")"
    ;;
  repos/cybermonklabs/legion/commits/refs/tags/*)
    tag=${path#repos/cybermonklabs/legion/commits/refs/tags/}
    [ -f "${FAKE_ROOT}/tags/${tag}" ] || { echo "gh: No commit found for SHA: refs/tags/${tag} (HTTP 422)" >&2; exit 1; }
    printf '%s\n' "$(<"${FAKE_ROOT}/tags/${tag}")"
    ;;
  repos/*/contents/.claude-plugin/marketplace.json)
    repo=${path#repos/}
    repo=${repo%/contents/*}
    [ -f "${FAKE_ROOT}/marketplaces/${repo}.json" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    cat "${FAKE_ROOT}/marketplaces/${repo}.json"
    ;;
  repos/*/contents/*)
    repo=${path#repos/}
    file="${FAKE_ROOT}/marketplaces/${repo%%/contents/*}/${repo#*/contents/}"
    [ -f "$file" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    cat "$file"
    ;;
  *) echo "fake gh: unexpected api call: $endpoint" >&2; exit 2 ;;
esac
EOF
fake "${temporary_dir}/bin/docker" <<'EOF'
printf 'docker %s\n' "$*" >>"${FAKE_CALLS:?}"
if [ "$1" = run ]; then
  shift
  entrypoint=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --rm | --quiet | --read-only) shift ;;
      --network | --cap-drop | --security-opt) shift 2 ;;
      --entrypoint) entrypoint=$2 && shift 2 ;;
      -*) echo "fake docker: unexpected run option: $1" >&2; exit 2 ;;
      *) break ;;
    esac
  done
  ref=$1
  shift
  dir="${FAKE_ROOT:?}/images/${ref//[\/:@]/_}"
  if [ ! -d "$dir/fs" ]; then
    echo "docker: Error response from daemon: manifest for $ref not found: manifest unknown" >&2
    printf '\nRun '"'"'docker run --help'"'"' for more information\n' >&2
    exit 125
  fi
  case "$entrypoint $*" in
    "cat "*)
      [ -f "$dir/fs$1" ] || { echo "cat: $1: No such file or directory" >&2; exit 1; }
      # Use LC_ALL=C because Bash read can drop a byte from invalid UTF-8 in a UTF-8 locale.
      # At EOF it keeps every byte, including trailing newlines. A NUL or read error goes
      # to the real cat.
      bytes=
      read_status=0
      { LC_ALL=C IFS= read -r -d '' bytes <"$dir/fs$1"; } 2>/dev/null || read_status=$?
      if [ "$read_status" -eq 1 ] && [ -r "$dir/fs$1" ]; then
        printf '%s' "$bytes"
      else
        cat "$dir/fs$1"
      fi
      ;;
    "/opt/legion/bin/legion version")
      if [ ! -f "$dir/legion-version" ]; then
        echo "docker: Error response from daemon: failed to create task for container: exec: \"/opt/legion/bin/legion\": stat /opt/legion/bin/legion: no such file or directory: unknown" >&2
        printf '\nRun '"'"'docker run --help'"'"' for more information\n' >&2
        exit 127
      fi
      # Use LC_ALL=C because Bash read can drop a byte from invalid UTF-8 in a UTF-8 locale.
      # At EOF it keeps every byte, including trailing newlines. A NUL or read error goes
      # to the real cat.
      version=
      read_status=0
      { LC_ALL=C IFS= read -r -d '' version <"$dir/legion-version"; } 2>/dev/null || read_status=$?
      if [ "$read_status" -eq 1 ] && [ -r "$dir/legion-version" ]; then
        printf '%s' "$version"
      else
        cat "$dir/legion-version"
      fi
      ;;
    *) echo "fake docker: unexpected run: $entrypoint $*" >&2; exit 2 ;;
  esac
  exit 0
fi
[ "$1 $2 $3" = "buildx imagetools inspect" ] && [ "$5" = --format ] || { echo "fake docker: unexpected command: $*" >&2; exit 2; }
dir="${FAKE_ROOT:?}/images/${4//[\/:@]/_}"
[ -f "$dir/mediatype" ] || { echo "ERROR: $4: not found" >&2; exit 1; }
mediatype=$(<"$dir/mediatype")
case "$6" in
  '{{json .Manifest.MediaType}}') printf '%s' "$mediatype" ;;
  '{{json .Image.Config.Labels}}')
    case "$mediatype" in
      *index*) echo null ;;
      *) printf '%s\n' "$(<"$dir/labels")" ;;
    esac
    ;;
  '{{range .Manifest.Manifests}}'*) printf '%s' "$(<"$dir/platforms")" ;;
  '{{json (index .Image "'*)
    platform=${6#'{{json (index .Image "'}
    platform=${platform%%'"'*}
    file="$dir/platform-${platform//\//_}"
    [ -f "$file" ] || { echo "ERROR: template: :1:17: executing \"\" at <index .Image \"$platform\">: nil pointer evaluating *v1.Image.Config" >&2; exit 1; }
    printf '%s\n' "$(<"$file")"
    ;;
  *) echo "fake docker: unexpected format: $6" >&2; exit 2 ;;
esac
EOF
fake "${temporary_dir}/bin/npm" <<'EOF'
printf 'npm %s\n' "$*" >>"${FAKE_CALLS:?}"
printf 'npm-cwd %s\n' "$PWD" >>"$FAKE_CALLS"
env | grep '^npm_config_' | sort | sed 's/^/npm-config /' >>"$FAKE_CALLS"
if [ "$1" = exec ] || { [ "$1" = pack ] && [ "${FAKE_NPM_REAL_PACK:-0}" = 1 ]; }; then
  mapfile -t real_npm <"${0%/*}/../real-npm"
  if [ "$1" != exec ]; then
    exec "${real_npm[0]}" "${real_npm[1]}" "$@"
  fi
  [ "$#" -eq 5 ] && [ "$2" = --offline ] && [ "$3" = --yes=false ] && [ "$4" = -c ] ||
    { echo "fake npm: unexpected exec: $*" >&2; exit 2; }
  exec env npm_node_execpath="${real_npm[0]}" npm_execpath="${real_npm[1]}" sh -c "$5"
fi
registry=""
words=()
for word in "$@"; do
  case "$word" in
    --registry=*) registry=${word#--registry=} ;;
    *) words+=("$word") ;;
  esac
done
set -- "${words[@]}"
case "$1 $#:${*:3}" in
  "pack 4:--dry-run --json" | "pack 5:--dry-run --ignore-scripts --json") ;;
  *) echo "fake npm: unexpected command: $*" >&2; exit 2 ;;
esac
[ "${FAKE_NPM_DOWN:-0}" != 1 ] || { echo "npm error code ENOTFOUND" >&2; exit 1; }
dir="${FAKE_ROOT:?}/npm"
[ -z "$registry" ] || dir="${FAKE_ROOT}/npm-registries/${registry//[\/:]/_}"
file="${dir}/${2//[\/@<>=]/_}"
[ ! -f "${file}.raw" ] || { cat "${file}.raw"; exit 0; }
[ -f "$file" ] || { echo "npm error code E404" >&2; exit 1; }
name=${2%@*}
version=$(<"$file")
jq -n --arg name "$name" --arg version "${version//$'\n'/}" '[{
  id: "\($name)@\($version)", name: $name, version: $version, size: 1, unpackedSize: 1, shasum: "",
  integrity: "", filename: "\($name | ltrimstr("@") | sub("/"; "-"))-\($version).tgz", files: [],
  entryCount: 0, bundled: []
}]'
EOF
find_real_npm() {
  [ ! -s "${temporary_dir}/real-npm" ] || return 0
  local paths
  if [[ -v DAEMON_RELEASE_GATE_TEST_REAL_NPM ]]; then
    paths=${DAEMON_RELEASE_GATE_TEST_REAL_NPM%$'\n'}
    if [[ $paths != ?*$'\n'?* || $paths = *$'\n'*$'\n'* ]]; then
      echo "DAEMON_RELEASE_GATE_TEST_REAL_NPM must contain exactly two non-empty lines" >&2
      exit 1
    fi
  else
    paths=$(bash "${BASH_SOURCE[0]%/*}/../daemon-release-gate.test.sh" --real-npm) || exit 1
  fi
  printf '%s\n' "$paths" >"${temporary_dir}/real-npm"
}

failures=0
case_root=""
out="${temporary_dir}/out"
err="${temporary_dir}/err"
calls="${temporary_dir}/calls"
status=0
gate_under_test="$script"

new_case() {
  case_root="${temporary_dir}/case-$1"
  mkdir -p "${case_root}/files/legion" "${case_root}/files/envoy" "${case_root}/files/envoy-cluster" \
    "${case_root}/files/dispatch" "${case_root}/images" "${case_root}/compare" "${case_root}/tags" \
    "${case_root}/refuse" "${case_root}/marketplaces" "${case_root}/npm" "${case_root}/home"
  project legion "$legion_project"
  project envoy "$envoy_project"
  project envoy-cluster "$cluster_project"
  project dispatch "$dispatch_project"
  envoy_program declares
}
project() {
  printf 'name: %s\nruntime: go\n' "$2" >"${case_root}/files/$1/Pulumi.yaml"
}
compare() {
  printf '{"status":"%s","behind_by":%s}\n' "$2" "$3" >"${case_root}/compare/$1"
}
refuse() {
  printf '%s\n' "$2" >"${case_root}/refuse/${1//\//_}"
}
tag() {
  printf '%s\n' "$2" >"${case_root}/tags/$1"
}
image_dir() {
  if [ "$#" -eq 2 ]; then
    printf -v "$2" '%s/images/%s' "$case_root" "${1//[\/:@]/_}"
  else
    printf '%s/images/%s' "$case_root" "${1//[\/:@]/_}"
  fi
}
single() {
  local dir
  image_dir "$1" dir
  mkdir -p "$dir"
  printf '"application/vnd.oci.image.manifest.v1+json"' >"$dir/mediatype"
  labels "$2" "$3" >"$dir/labels"
}
index() {
  local dir
  image_dir "$1" dir
  mkdir -p "$dir"
  printf '"application/vnd.oci.image.index.v1+json"' >"$dir/mediatype"
  if [ "$2" = attestations-only ]; then
    printf 'unknown/unknown unknown/unknown ' >"$dir/platforms"
    return
  fi
  printf 'linux/amd64 unknown/unknown linux/arm64 unknown/unknown ' >"$dir/platforms"
  labels "$2" "$3" >"$dir/platform-linux_amd64"
  labels "$2" "${4:-$3}" >"$dir/platform-linux_arm64"
}
labels() {
  local fields=()
  [ -z "$1" ] || fields+=("\"org.opencontainers.image.source\": \"$1\"")
  [ -z "$2" ] || fields+=("\"org.opencontainers.image.revision\": \"$2\"")
  fields+=('"org.opencontainers.image.title": "legion"')
  local IFS=,
  printf '{\n  %s\n}\n' "${fields[*]}"
}
readonly linked_envoy="17.42.0"
worker_image() {
  local dir
  image_dir "$1" dir
  if [[ -e $dir/fs || -L $dir/fs ]]; then
    rm -rf "$dir/fs"
  fi
  mkdir -p "$dir/fs/opt/legion/pi-envoy" "$dir/fs/opt/legion/claude-envoy"
  printf '{"name": "@sjawhar/pi-envoy", "version": "16.12.1"}\n' >"$dir/fs/opt/legion/pi-envoy/package.json"
  printf '{"name": "@sjawhar/claude-envoy", "version": "1.0.0"}\n' >"$dir/fs/opt/legion/claude-envoy/package.json"
  printf 'legion (devel) commit %s\nplugins @sjawhar/pi-legion 19.28.1 @sjawhar/pi-envoy %s\n' "$2" "$linked_envoy" >"$dir/legion-version"
  case "${3:-}" in
    no-pi-envoy) rm "$dir/fs/opt/legion/pi-envoy/package.json" ;;
    no-claude-envoy) rm "$dir/fs/opt/legion/claude-envoy/package.json" ;;
    no-commit) printf 'legion (devel)\n' >"$dir/legion-version" ;;
    no-plugins) printf 'legion (devel) commit %s\n' "$2" >"$dir/legion-version" ;;
  esac
}
plugins_line() {
  local dir first
  image_dir "$1" dir
  IFS= read -r first <"$dir/legion-version" || true
  printf '%s\n%s\n' "$first" "$2" >"$dir/legion-version"
}
dotfiles() {
  local home="${case_root}/home" plugins="${case_root}/home/.dotfiles/omp/plugins"
  mkdir -p "$plugins/node_modules/@sjawhar/pi-envoy" "$home/.dotfiles/.claude" "$home/.omp" "${case_root}/marketplaces/example-org"
  printf '{"name": "omp-plugins", "private": true, "dependencies": {"@sjawhar/pi-envoy": "%s"}}\n' "$1" >"$plugins/package.json"
  printf '{"name": "@sjawhar/pi-envoy", "version": "%s"}\n' "$1" >"$plugins/node_modules/@sjawhar/pi-envoy/package.json"
  ln -sfn "$plugins" "$home/.omp/plugins"
  printf '{"extraKnownMarketplaces": {"legion-plugins": {"source": {"source": "github", "repo": "example-org/plugins"}}}, "enabledPlugins": {"claude-envoy@legion-plugins": %s}}\n' \
    "${2:-true}" >"$home/.dotfiles/.claude/settings.json"
  printf '{"name": "legion-plugins", "plugins": [{"name": "claude-envoy", "source": {"source": "npm", "package": "@sjawhar/claude-envoy", "version": ">=1.0.0"}}]}\n' \
    >"${case_root}/marketplaces/example-org/plugins.json"
  printf '4.0.0\n' >"${case_root}/npm/_sjawhar_claude-envoy___1.0.0"
}
legion_stack() {
  local name=${2:-$legion_project}
  printf 'config:\n  %s:roleModels: {}\n  %s:projects:\n%s\n' "$name" "$name" "$1" >"${case_root}/files/legion/Pulumi.prod.yaml"
}
legion_settings() {
  printf 'config:\n  %s:roleModels: {}\n' "$legion_project" >"${case_root}/files/legion/Pulumi.prod.yaml"
}
project_file() {
  mkdir -p "${case_root}/files/legion/projects"
  printf '%s\n' "$2" >"${case_root}/files/legion/projects/$1.yaml"
}
fleet_files() {
  project_file 10-SMOKE "key: SMOKE
replicas: 0
image: ${worker_smoke}"
  project_file 20-LINUX "key: LINUX
replicas: 1
image: us-west1-docker.pkg.dev/example-project/legion/worker-lean@sha256:2222
daemonImage: ${worker_a}"
  project_file 40-INFRA "key: INFRA
replicas: 1
image: ${infra_image}
daemonImage: ${worker_b}"
  project_file 50-QUIET "key: QUIET
daemon: false
image: ${worker_smoke}"
}
text_file() {
  local text
  text=$(</dev/stdin)
  printf '%s\n' "$text" >"$1"
}
envoy_program() {
  local dir="${case_root}/files/envoy"
  mkdir -p "$dir/sdks/gcp" "$dir/testdata" "${case_root}/files/shared" "${case_root}/files/envoy-cluster"
  printf 'module example.org/deployment/envoy\n\nreplace example.org/sdk => ./sdks/gcp // the generated SDK\n\nreplace (\n\texample.org/shared => ../shared\n\texample.org/nats v1.0.0 => example.org/nats v1.0.1\n)\n' >"$dir/go.mod"
  text_file "$dir/sdks/gcp/natsHub.go" <<'GO'
package gcp

// NewNatsHub registers a hub.
func NewNatsHub(ctx *pulumi.Context,
	name string, args *NatsHubArgs, opts ...pulumi.ResourceOption) (*NatsHub, error) {
	if args == nil {
		args = &NatsHubArgs{}
	}
	var resource NatsHub
	err := ctx.RegisterRemoteComponentResource("envoy-infra:gcp:NatsHub", name, args, &resource, opts...)
	return &resource, err
}

func (m *module) NewNatsHub(name string) {}
GO
  text_file "$dir/sdks/gcp/init.go" <<'GO'
package gcp

func (m *module) Construct(ctx *pulumi.Context, name, typ, urn string) (r pulumi.Resource, err error) {
	switch typ {
	case "envoy-infra:gcp:NatsHub":
		r = &NatsHub{}
	}
	return
}
GO
  printf 'package main\n\nfunc TestHub() { _ = envoygcp.NewNatsHub(ctx, "hub") }\n' >"$dir/main_test.go"
  printf 'package fixture\n\n// envoygcp.NewNatsHub(ctx, "hub") once ran here\n' >"$dir/testdata/fixture.go"
  printf 'package main\n\n// envoy/main.go gives envoygcp.NewNatsHub as Zone.\n' >"${case_root}/files/envoy-cluster/alerts.go"
  text_file "$dir/hub_transform.go" <<'GO'
package main

/* envoygcp.NewNatsHub(ctx, "hub") made the VM hub */
const note = "NewNatsHub(\"" + `NewNatsHub(`
const quote = '"'
GO
  printf 'package shared\n\nfunc Names() []string { return nil }\n' >"${case_root}/files/shared/names.go"
  if [ "$1" = declares ]; then
    printf 'package main\n\n\thub, err := envoygcp.NewNatsHub(ctx, "hub", &envoygcp.NatsHubArgs{})\n' >"$dir/main.go"
  else
    printf 'package main\n\n\t// envoygcp.NewNatsHub(ctx, "hub", ...) went with the VM hub.\n' >"$dir/main.go"
  fi
}
listener_stacks() {
  {
    printf 'config:\n'
    [ -z "$1" ] || printf '  %s:listenerImage: %s\n' "$envoy_project" "$1"
    printf '  %s:hubZone: us-west1-a\n' "$envoy_project"
  } >"${case_root}/files/envoy/Pulumi.prod.yaml"
  printf 'config:\n  %s:envoyImage: %s\n' "$cluster_project" "$2" >"${case_root}/files/envoy-cluster/Pulumi.prod.yaml"
  {
    printf 'config:\n  %s:envoyImage: %s\n' "$dispatch_project" "$3"
    [ -z "${4:-}" ] || printf '  %s:listenerImage: %s\n' "$dispatch_project" "$4"
  } >"${case_root}/files/dispatch/Pulumi.prod.yaml"
  index "$3" "$legion" "$server_rev"
  compare "$server_rev" identical 0
}

run_bare() {
  local unsets=() assignments=()
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
    if [ "$1" = --unset ]; then
      unsets+=(-u "$2")
      shift 2
    else
      assignments+=("$1")
      shift
    fi
  done
  [ "$#" -eq 0 ] || shift
  case " $* " in *" --clients "*) find_real_npm ;; esac
  : >"$out"
  : >"$err"
  : >"$calls"
  status=0
  env -u CLAUDE_CONFIG_DIR PATH="${temporary_dir}/bin:${PATH}" HOME="${case_root}/home" FAKE_CALLS="$calls" \
    FAKE_ROOT="$case_root" FAKE_DEPLOYMENT="$deployment" FAKE_HEAD="$deployment_head" "${assignments[@]}" \
    env "${unsets[@]}" bash "$gate_under_test" "$@" >"$out" 2>"$err" || status=$?
}
run_gate() {
  local assignments=()
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do assignments+=("$1"); shift; done
  [ "$#" -eq 0 ] || shift
  run_bare "${assignments[@]}" -- --deployment "$deployment" "$@"
}

mutant_gate=""
mutant() {
  local dir="${temporary_dir}/mutant-$2" body="${temporary_dir}/mutant-$2.body" file found=0
  cat >"$body"
  rm -rf "$dir"
  mkdir -p "$dir/lib"
  cp "$script" "$dir/daemon-release-gate.sh"
  cp "$(dirname "$script")"/lib/daemon-release-gate-read-*.sh "$dir/lib/" 2>/dev/null || true
  for file in "$dir/daemon-release-gate.sh" "$dir"/lib/*.sh; do
    if [ ! -f "$file" ] || ! grep -qxF "$1() {" "$file"; then continue; fi
    found=$((found + 1))
    awk -v name="$1" -v body="$body" '
      $0 == name "() {" { while ((getline line < body) > 0) print line; skipping = 1; next }
      skipping { if ($0 == "}") skipping = 0; next }
      { print }' "$file" >"$file.new"
    mv "$file.new" "$file"
  done
  mutant_gate="$dir/daemon-release-gate.sh"
  if [ "$found" != 1 ]; then
    check "the $2 control replaces the one $1() the gate defines (it defines ${found})" false
    mutant_gate="$dir/no-such-gate.sh"
  fi
}

check() {
  if [ "$2" = true ]; then
    printf 'PASS: %s\n' "$1"
  else
    printf 'FAIL: %s\n' "$1"
    printf '  exit: %s\n' "$status"
    sed 's/^/  stdout: /' "$out"
    sed 's/^/  stderr: /' "$err"
    sed 's/^/  call: /' "$calls"
    failures=$((failures + 1))
  fi
}
has_line() { grep -qxF -- "$1" "$out" && echo true || echo false; }
lacks() { grep -qF -- "$1" "$2" && echo false || echo true; }
last_line_is() { [ "$(tail -n 1 "$out")" = "$1" ] && echo true || echo false; }
is() { [ "$1" = "$2" ] && echo true || echo false; }
