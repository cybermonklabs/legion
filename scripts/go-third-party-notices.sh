#!/bin/sh
set -eu

if [ "${1-}" != --install ] && [ "$#" -lt 2 ]; then
  echo "usage: scripts/go-third-party-notices.sh <out> <package>... | --install" >&2
  exit 2
fi

goroot="$(go env GOROOT)"
export GOROOT="$goroot"
go_cmd="$goroot/bin/go"
go_env="$("$go_cmd" env GOVERSION GOHOSTOS GOHOSTARCH)"
{ read -r go_version; read -r go_hostos; read -r go_hostarch; } <<EOF || {
$go_env
EOF
  echo "go-third-party-notices: go env printed fewer than three lines (GOVERSION, GOHOSTOS, GOHOSTARCH)" >&2
  exit 1
}

module_dir="$(dirname "$0")/.."
if [ ! -f "$module_dir/go.mod" ]; then
  echo "go-third-party-notices: go-licenses is built from $module_dir, which holds no go.mod" >&2
  exit 1
fi
if [ -n "${GO_LICENSES:-}" ]; then
  tool=$GO_LICENSES
  pinned="$(awk '$1 == "github.com/google/go-licenses/v2" { print $2 } $1 == "require" && $2 == "github.com/google/go-licenses/v2" { print $3 }' "$module_dir/go.mod")"
  built="$("$go_cmd" version -m "$tool" | awk '($1 == "mod" || $1 == "dep") && $2 == "github.com/google/go-licenses/v2" { print $3 }')"
  if [ -z "$pinned" ] || [ "$built" != "$pinned" ]; then
    echo "go-third-party-notices: GO_LICENSES is $tool, whose build information names go-licenses ${built:-at no release}, not ${pinned:-the release} $module_dir/go.mod requires" >&2
    exit 1
  fi
else
  module_sum="$(cksum <"$module_dir/go.mod")"
  tool_dir="${XDG_CACHE_HOME:-$HOME/.cache}/legion/go-licenses-${module_sum%% *}-$go_version-$go_hostos-$go_hostarch"
  tool="$tool_dir/go-licenses"
  if [ ! -x "$tool" ]; then
    mkdir -p "$tool_dir"
    GOWORK=off GOOS="$go_hostos" GOARCH="$go_hostarch" CGO_ENABLED=0 GOFLAGS='' \
      "$go_cmd" -C "$module_dir" build -o "$tool.$$" github.com/google/go-licenses/v2
    mv -f "$tool.$$" "$tool"
  fi
fi
if [ "$1" = --install ]; then
  exit 0
fi
out=$1
shift
packages="$*"

scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
# shellcheck disable=SC2046
set -- "$@" $("$go_cmd" list -m -f '--ignore={{.Path}}')

if ! "$tool" check "$@" 2>"$scratch/check.log"; then
  cat "$scratch/check.log" >&2
  echo "go-third-party-notices: go-licenses check failed (above): a module's license is missing, unknown or not allowed, or its packages could not be loaded" >&2
  exit 1
fi

tab="$(printf '\t')"
printf '{{range .}}{{.Name}}\t{{.Version}}\t{{.LicenseName}}\t{{.LicensePath}}\n{{end}}' \
  >"$scratch/report.tmpl"
if ! "$tool" report "$@" --template "$scratch/report.tmpl" >"$scratch/report.tsv" \
  2>"$scratch/report.log"; then
  cat "$scratch/report.log" >&2
  exit 1
fi

# shellcheck disable=SC2086
"$go_cmd" list -deps -f '{{.ImportPath}}{{"\t"}}{{.Dir}}{{with .Module}}{{with .Replace}}{{"\t"}}{{$.Module.Path}}{{"\t"}}{{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}{{end}}' $packages >"$scratch/deps.tsv"
awk -F "$tab" '$3 != "" { print $3 FS $4 }' "$scratch/deps.tsv" |
  LC_ALL=C sort -u >"$scratch/replacements.tsv"

awk -F "$tab" -v OFS="$tab" '
  FILENAME == ARGV[1] { replacement[$1] = $2; next }
  !($1 in path) { order[++n] = $1; version[$1] = $2; path[$1] = $4; licenses[$1] = $3; next }
  { licenses[$1] = licenses[$1] ", " $3 }
  END {
    for (i = 1; i <= n; i++) {
      name = order[i]; best = ""
      for (module in replacement) {
        if ((name == module || index(name, module "/") == 1) && length(module) > length(best)) best = module
      }
      print name, version[name], licenses[name], path[name], (best == "" ? "" : replacement[best] " (replaces " best ")")
    }
  }
' "$scratch/replacements.tsv" "$scratch/report.tsv" | LC_ALL=C sort >"$scratch/modules.tsv"

rule="$(printf '%080d' 0 | tr 0 =)"
section() {
  printf '\n%s\n\n%s\nLicense: %s\n' "$rule" "$1" "$2"
  if [ -n "${4-}" ]; then printf 'Source: %s\n' "$4"; fi
  for file in "$3" "$(dirname "$3")/NOTICE" "$(dirname "$3")/NOTICE.txt" "$(dirname "$3")/NOTICE.md"; do
    [ -f "$file" ] || continue
    printf '\n--- %s ---\n\n' "$(basename "$file")"
    awk 'NF == 0 { if (started) blank++; next } { for (; blank > 0; blank--) print ""; print; started = 1 }' "$file"
  done
}

embedded_license_dir() {
  license=${3:-LICENSE}
  dir="$(awk -F "$tab" -v pkg="$1" '$1 == pkg { print $2; exit }' "$scratch/deps.tsv")"
  if [ -n "$dir" ] && [ ! -s "$dir/$license" ]; then
    echo "go-third-party-notices: missing license for $2 ($dir/$license)" >&2
    return 1
  fi
  printf '%s\n' "$dir"
}
ste_dir="$(embedded_license_dir github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform/ste 'the ste-lint rules')"
chart_dir="$(embedded_license_dir github.com/cybermonklabs/legion/packages/envoy/infra/internal/natschart 'the bundled NATS Helm chart')"
multipart_dir="$(embedded_license_dir github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api \
  'the discarded-upload multipart reader' artifact_upload_multipart_LICENSE)"

{
  echo "Third-party software compiled into the Go programs these notices ship with, with each module's license."
  echo "This file also lists third-party code or data in the repository that the programs include."
  echo "Each module's source is published at the version shown under its module path, or, where a"
  echo "Source line names a replacement, under that path instead."
  section "Go standard library and runtime $go_version" "BSD-3-Clause" "$goroot/LICENSE"
  if [ -n "$ste_dir" ]; then
    section "ste-lint hard rules, ported into internal/dispatch/specform/ste" "MIT" "$ste_dir/LICENSE" \
      "github.com/danyuchn/asd-ste100-skill@32511c6992ecb5f1971e46a2943f2e6adceedafe"
  fi
  if [ -n "$chart_dir" ]; then
    section "NATS Helm chart" "Apache-2.0" "$chart_dir/LICENSE" \
      "github.com/nats-io/k8s@f8d578086c4c44d011a5ff5a5285749e8f05f301"
  fi
  if [ -n "$multipart_dir" ]; then
    section "Go mime/multipart and net/textproto, derived in internal/dispatch/api/documents for discarded uploads" \
      "BSD-3-Clause" "$multipart_dir/artifact_upload_multipart_LICENSE" "go1.27.3"
  fi
  while IFS="$tab" read -r name version licenses path replaced; do
    section "$name@$version" "$licenses" "$path" "$replaced"
  done <"$scratch/modules.tsv"
} >"$scratch/notices"

mv "$scratch/notices" "$out"
