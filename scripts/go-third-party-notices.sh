#!/bin/sh
# Writes <out>: the license notices of every third-party Go module the named packages compile in,
# and of the Go standard library and runtime every Go program links. Run it from the directory the
# packages are built from, with the GOOS, GOARCH and CGO_ENABLED the build uses, since they decide
# which files, and so which modules, a program compiles in:
#
#   scripts/go-third-party-notices.sh <out> <package>...
#   scripts/go-third-party-notices.sh --install   # only build go-licenses, for an early image layer
#
# The modules are read with go-licenses, the tools module's tool (tools/go.mod's `tool` line, its
# version and every module it is built from held by tools/go.sum), which takes as a module's
# license file the nearest one whose license it can identify. It fails, writing nothing, when a
# module has none, or when go-licenses classes its license as forbidden or of an unknown type. The
# repository's own modules (every module `go list -m` names from here) are left out: they are this
# repository's code. The script adds separate notices for the ste-lint rules and the NATS Helm
# chart when the named packages include them.
#
# GO_LICENSES_MODULE names the directory that holds that go.mod and go.sum, for an image build
# that copies the two files and not the checkout; by default it is the tools directory of the
# checkout this script is in.
#
# POSIX sh, so it runs in the golang:*-alpine build stages as well as on a runner.
set -eu

module_dir="${GO_LICENSES_MODULE:-$(CDPATH='' cd -- "$(dirname -- "$0")/../tools" && pwd)}"
go_licenses_version=$(sed -n 's/^[[:space:]]*github\.com\/google\/go-licenses\/v2 \(v[^[:space:]]*\).*/\1/p' "$module_dir/go.mod")
if [ -z "$go_licenses_version" ]; then
  echo "go-third-party-notices: $module_dir/go.mod requires no github.com/google/go-licenses/v2, the tool this script runs" >&2
  exit 1
fi

if [ "${1-}" != --install ] && [ "$#" -lt 2 ]; then
  echo "usage: scripts/go-third-party-notices.sh <out> <package>... | --install" >&2
  exit 2
fi

# Under NOTICES_PROFILE_LOG, which only ci-caches.yaml's notices diagnostic passes, each go command
# and go-licenses run below goes through the profiler NOTICES_PROFILER names
# (.github/scripts/notices-profile.sh, which .github/scripts/go-release-notices.sh exports with it):
# it records the run's time and outcome, under the release and archive the caller's own record
# names, and changes neither its output nor its exit status. Without the variable each runs as it is.
# profiled <operation> <subject> <command>...
profiled() {
  if [ -n "${NOTICES_PROFILE_LOG-}" ]; then
    "${NOTICES_PROFILER:?is unset, and NOTICES_PROFILE_LOG is set: .github/scripts/go-release-notices.sh exports the two together}" \
      --step '' "$@"
  else
    shift 2
    "$@"
  fi
}

# The toolchain's own go, never a wrapper on PATH: a version manager's shim can rewrite GOBIN. It
# runs with its own GOROOT: a GOROOT the environment exports (a version manager's, for an older Go
# that switched to this toolchain because go.mod asks for a newer one) would have it compile with
# that older release's tools, which refuse ("compile: version ... does not match go tool version").
goroot="$(profiled go-env GOROOT go env GOROOT)"
export GOROOT="$goroot"
go_cmd="$goroot/bin/go"
# The toolchain's version and its host, from one `go env`: the script runs once per release archive
# (18 times in lint's notices step), and each go process it starts is time on every one of them.
# The assignment, not the read, runs go, so `set -e` stops the script when it fails; a `go env` that
# printed fewer than three lines is refused with a message naming the three values it reads.
go_env="$(profiled go-env 'GOVERSION GOHOSTOS GOHOSTARCH' "$go_cmd" env GOVERSION GOHOSTOS GOHOSTARCH)"
{ read -r go_version; read -r go_hostos; read -r go_hostarch; } <<EOF || {
$go_env
EOF
  echo "go-third-party-notices: go env printed fewer than three lines (GOVERSION, GOHOSTOS, GOHOSTARCH)" >&2
  exit 1
}

# go-licenses runs on this machine whatever GOOS the packages target, so it is built for the host,
# from the tools module alone (GOWORK=off, -mod=readonly: the versions its go.mod and go.sum hold,
# whatever workspace the caller is in), once per version, toolchain and host. The host is the
# toolchain's own GOHOSTOS and GOHOSTARCH, which a GOOS or GOARCH in the environment does not
# change, and it is in the directory's name: a cache entry that another CPU filled can bring its
# go-licenses here, and that binary is then at another host's path, so this one is built rather
# than the foreign one run (an x86_64 lint that ran an arm64 one failed with "Exec format error",
# run 44437023306). The build names those two values as its GOOS and GOARCH, where an empty value
# would fall back to a `go env -w` file's, and it builds with CGO_ENABLED=0, so whether the tool
# links a C library no longer depends on which caller's environment builds it first. It takes the
# caller's GOFLAGS, with -mod=readonly after them: go takes the last -mod a GOFLAGS names, so no
# caller's -mod replaces it. .github/scripts/go-release-notices.sh exports -trimpath there, so this
# build's compiles match those of a build cache filled at other paths (that script says why).
tool_dir="${XDG_CACHE_HOME:-$HOME/.cache}/legion/go-licenses-$go_licenses_version-$go_version-$go_hostos-$go_hostarch"
tool="$tool_dir/go-licenses"
if [ ! -x "$tool" ]; then
  mkdir -p "$tool_dir"
  (cd "$module_dir" && export GOWORK=off GOOS="$go_hostos" GOARCH="$go_hostarch" CGO_ENABLED=0 \
    GOFLAGS="${GOFLAGS:+$GOFLAGS }-mod=readonly" &&
    profiled build-go-licenses "github.com/google/go-licenses/v2@$go_licenses_version" \
      "$go_cmd" build -o "$tool" github.com/google/go-licenses/v2)
fi
if [ "$1" = --install ]; then
  exit 0
fi
out=$1
shift
# Package paths hold no whitespace, so the list splits back into them.
packages="$*"

scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
# One --ignore per module path; module paths hold no whitespace, so the split is the list.
# shellcheck disable=SC2046
set -- "$@" $(profiled module-list "$packages" "$go_cmd" list -m -f '--ignore={{.Path}}')

# Exits 1, naming the library, for one with no identifiable license file or a forbidden or unknown
# license type, and also when the packages cannot be loaded at all (a module download failing).
if ! profiled check "$packages" "$tool" check "$@" 2>"$scratch/check.log"; then
  cat "$scratch/check.log" >&2
  echo "go-third-party-notices: go-licenses check failed (above): a module's license is missing, unknown or not allowed, or its packages could not be loaded" >&2
  exit 1
fi

tab="$(printf '\t')"
printf '{{range .}}{{.Name}}\t{{.Version}}\t{{.LicenseName}}\t{{.LicensePath}}\n{{end}}' \
  >"$scratch/report.tmpl"
if ! profiled report "$packages" "$tool" report "$@" --template "$scratch/report.tmpl" >"$scratch/report.tsv" \
  2>"$scratch/report.log"; then
  cat "$scratch/report.log" >&2
  exit 1
fi

# deps.tsv columns: import path, directory, then (for replaced modules) module path and
# replacement path[@version]. A replace changes the source the build uses, so the notice names it.
# shellcheck disable=SC2086
profiled deps "$packages" "$go_cmd" list -deps -f '{{.ImportPath}}{{"\t"}}{{.Dir}}{{with .Module}}{{with .Replace}}{{"\t"}}{{$.Module.Path}}{{"\t"}}{{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}{{end}}' $packages >"$scratch/deps.tsv"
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
# A module's license file, then each NOTICE file beside it, which Apache-2.0 requires passing on,
# each without its leading and trailing blank lines. A replaced module names its source's path.
section() {
  printf '\n%s\n\n%s\nLicense: %s\n' "$rule" "$1" "$2"
  if [ -n "${4-}" ]; then printf 'Source: %s\n' "$4"; fi
  for file in "$3" "$(dirname "$3")/NOTICE" "$(dirname "$3")/NOTICE.txt" "$(dirname "$3")/NOTICE.md"; do
    [ -f "$file" ] || continue
    printf '\n--- %s ---\n\n' "$(basename "$file")"
    awk 'NF == 0 { if (started) blank++; next } { for (; blank > 0; blank--) print ""; print; started = 1 }' "$file"
  done
}

# go-licenses reports modules, not third-party code or data embedded in our own packages.
embedded_license_dir() {
  dir="$(awk -F "$tab" -v pkg="$1" '$1 == pkg { print $2; exit }' "$scratch/deps.tsv")"
  if [ -n "$dir" ] && [ ! -s "$dir/LICENSE" ]; then
    echo "go-third-party-notices: missing license for $2 ($dir/LICENSE)" >&2
    return 1
  fi
  printf '%s\n' "$dir"
}
ste_dir="$(embedded_license_dir github.com/sjawhar/envoy/internal/dispatch/specform/ste 'the ste-lint rules')"
chart_dir="$(embedded_license_dir github.com/sjawhar/envoy/infra/internal/natschart 'the bundled NATS Helm chart')"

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
    # Update this source when replacing the archive embedded by infra/internal/natschart/chart.go.
    section "NATS Helm chart" "Apache-2.0" "$chart_dir/LICENSE" \
      "github.com/nats-io/k8s@f8d578086c4c44d011a5ff5a5285749e8f05f301"
  fi
  while IFS="$tab" read -r name version licenses path replaced; do
    section "$name@$version" "$licenses" "$path" "$replaced"
  done <"$scratch/modules.tsv"
} >"$scratch/notices"

mv "$scratch/notices" "$out"
