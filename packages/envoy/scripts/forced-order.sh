#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.sh [-C <module dir>] [-server 2.15.1|2.15.3|2.10.29] [-drop <hold point>]... [-resolve-only|-list] <package>...
#
# Runs the forced-order tests of each package on the hooked nats-server: every test named
# TestForcedOrder…, built with -tags odatrace and -race, against a nats-server whose own code
# carries the hold points internal/testnats/hooks.go drives. The hooks are no fork: the script
# copies nats-server's module at that version out of the module cache, applies
# packages/envoy/internal/testnats/testdata/hooked/v<server>/server.patch to the copy, adds the
# shared testdata/hooked/zz_measure.go and that version's zz_measure_write.go to its server
# package, and builds the tests against the copy through
# a replace directive (go refuses an -overlay of a file in the module cache). A module of the
# workspace (go.work) builds in a copy of the workspace file, with absolute `use` paths and the
# replace added, so every other module version is the one CI's own build of it links, except
# where the hooked version requires a later one: 2.10.29 adds go.uber.org/automaxprocs, and 2.15.3
# raises github.com/antithesishq/antithesis-sdk-go, github.com/klauspost/compress,
# github.com/nats-io/jwt/v2 and github.com/nats-io/nkeys to the releases its go.mod requires;
# neither changes any other version. A workspace that does not use the module, or that holds a
# replace, is refused, since the build would then link other module versions than CI's, and so is
# a module whose go.mod replaces nats-server, whose hooked copy would take the replacement's place.
# A module with no workspace builds on a copy of its go.mod with the replace added (go test
# -modfile, which go refuses in a workspace).
# The script reads go's JSON (go work edit -json, go list -m -json, go mod download -json) with jq. Nothing else of
# nats-server changes, and no
# build without this script sees a hook.
#
#   -C <module dir>  the Go module to test, as `go -C` takes it (relative to the caller's
#                    directory); packages/envoy by default. The packages are relative to it.
#   -server <v>      the nats-server the tests link; by default the version the build links
#                    (2.15.1 today, the VM hub's), and 2.15.3, the clustered hub's, and
#                    2.10.29 are the other hooked versions. A version testdata/hooked
#                    has no directory for is refused, so a module that moves to a new
#                    nats-server fails here until its hooks are ported, and so is an empty one,
#                    so a step written `-server "$V"` with V unset does not test the default.
#   -drop <point>    removes the hook calls naming that point, exactly, from the patched copy
#                    before the build, so the point is never reached: the control that a test
#                    holding there fails without it. A name no hook call of that version's hooks
#                    passes is refused before the build, so a mistyped point cannot "fail" a test
#                    on a compile error instead. Repeatable.
#   -resolve-only    stops after the build's modules are resolved, fetched and held to the
#                    checksums (below), building and running nothing: the go-modules fill of
#                    .github/workflows/ci-caches.yaml runs it to put what each forced-order run
#                    reads into the Go module cache it saves.
#   -list            the same preparation and checksum check as -resolve-only, then JSON naming
#                    the actual flags, prepared workspace/server identity and compilation files.
#                    A failed preparation prints no inventory and earns no compilation credit.
#
# It fails, naming the package, when a package it is given declares no TestForcedOrder test, or
# runs none (every one it declares skipped), so a step that names a package whose tests were
# renamed, moved or skipped goes red rather than green with nothing held; such a package's `ok`
# line is printed as a FAIL line. GO_TEST_TIMEOUT replaces go test's 10-minute -timeout, which the
# CI jobs that run this script count in their time budgets.
#
# The checksums: packages/envoy/scripts/forced-order.sum holds, in go.sum's format, nats-server's
# at each hooked version and those of the modules the hooked versions raise. The script adds them
# to its copy of go.sum or go.work.sum, and no go command of it asks the checksum database
# (GOSUMDB=off): nats-server's tree must have the checksum forced-order.sum gives it, and a build
# that needs a checksum that neither the copied files nor forced-order.sum hold fails before it
# runs, naming each line. So a run reads only the module proxy, or the module cache alone, and a
# run with sum.golang.org unreachable (c-fetch-outage) gives the same result. The repository's own
# files are never written. scripts/forced-order.test.sh holds it to these refusals.
# The log shows Go's verbose output. The script keeps stdout from go test -json in
# $RUNNER_TEMP/go-test-events/forced-order-*.jsonl for the job's artifact, or in its temporary
# directory, removed on exit.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
hooked="$envoy/internal/testnats/testdata/hooked"
nats_server='github.com/nats-io/nats-server/v2'
sums="$here/forced-order.sum"

die() {
  echo "forced-order.sh: $*" >&2
  exit 1
}

usage() {
  echo "usage: forced-order.sh [-C <module dir>] [-server 2.15.1|2.15.3|2.10.29] [-drop <hold point>]... [-resolve-only|-list] <package>..." >&2
  exit 2
}

module="$envoy"
server=""
drops=()
resolve_only=""
list_files=""
while [ $# -gt 0 ]; do
  case "$1" in
    -C)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-C '' names no module directory"
      module="$(cd "$2" && pwd)" || die "no module directory $2"
      shift 2
      ;;
    -server)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-server '' names no version: give 2.15.1, 2.15.3 or 2.10.29, or leave -server out for the version the build links"
      server="$2"
      shift 2
      ;;
    -drop)
      [ $# -ge 2 ] || usage
      drops+=("$2")
      shift 2
      ;;
    -resolve-only)
      resolve_only=1
      shift
      ;;
    -list)
      list_files=1
      resolve_only=1
      shift
      ;;
    -h | --help) usage ;;
    -*)
      echo "forced-order.sh: unknown flag $1" >&2
      usage
      ;;
    *) break ;;
  esac
done
[ $# -ge 1 ] || usage
command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"
[ -f "$sums" ] || die "$sums is missing, and it holds the checksums of the modules the hooked builds add"
export GOSUMDB=off

cd "$module"
[ -f go.mod ] || die "$module holds no go.mod"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# The workspace and its `use` paths, decoded from go's own JSON and made absolute. A module under
# a workspace that does not use it, or a workspace that replaces a module with a directory (whose
# relative path would mean something else in the copy), is refused: either would build with other
# module versions than CI's build of the module. A replace with a module version (the root
# go.work's gorilla/websocket hold) names the same module wherever the copy is, so it is copied.
workspace="$(go env GOWORK)"
uses=()
in_workspace=""
if [ -n "$workspace" ] && [ "$workspace" != off ]; then
  workspace_dir="$(dirname "$workspace")"
  go work edit -json "$workspace" >"$work/workspace.json" || die "go work edit -json could not read $workspace"
  jq -j '.Use[].DiskPath + "\u0000"' "$work/workspace.json" >"$work/uses" ||
    die "jq could not read the use paths of $workspace"
  while IFS= read -r -d '' use; do
    uses+=("$use")
    [ "$(cd "$workspace_dir" && cd "$use" && pwd)" != "$module" ] || in_workspace=1
  done <"$work/uses"
  [ -n "$in_workspace" ] || die "$workspace names no use path that is $module"
  path_replaces="$(jq '[(.Replace // [])[] | select(.New.Version == null)] | length' "$work/workspace.json")" ||
    die "jq could not read the replaces of $workspace"
  [ "$path_replaces" = 0 ] ||
    die "$workspace replaces $path_replaces module(s) with a directory, which the copy of it cannot carry"
fi

# The copy every go command of this script reads and may write in place of the repository's own
# files: a copy of the workspace file with absolute use paths, or of the module's go.mod and
# go.sum, with forced-order.sum's lines added to its checksums. Even reading the linked version can
# record checksums (a go.mod moved to a version whose checksums go.work.sum lacks), so that read
# goes to the copy too, and its checksums are held to what they were before it (resolve, below).
if [ -n "$in_workspace" ]; then
  cp "$workspace" "$work/go.work"
  [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$work/go.work.sum"
  checksums="$work/go.work.sum"
  for use in "${uses[@]}"; do
    go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$work/go.work"
  done
  go_cmd=(env "GOWORK=$work/go.work" go)
  modflags=()
  build="a copy of $workspace"
else
  cp go.mod "$work/go.mod"
  [ ! -f go.sum ] || cp go.sum "$work/go.sum"
  checksums="$work/go.sum"
  go_cmd=(env GOWORK=off "GOFLAGS=${GOFLAGS:+$GOFLAGS }-mod=mod" go)
  modflags=(-modfile="$work/go.mod")
  build="a copy of $module/go.mod, with no workspace"
fi
cat "$sums" >>"$checksums"
cp "$checksums" "$work/checksums.held"
flags=(${modflags[@]+"${modflags[@]}"} -tags odatrace -race)
# The version the build requires, and the module that replaces it, if any: for a replaced module
# go list's .Version is the requirement, not what the build links, and the hooked copy's replace
# below would take the replacement's place, so a module that replaces nats-server is refused.
listed="$("${go_cmd[@]}" list ${modflags[@]+"${modflags[@]}"} -m \
  -f '{{.Version}}{{with .Replace}} {{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}' "$nats_server")" ||
  die "go list could not read the nats-server version $build links"
linked="${listed%% *}"
[ "$listed" = "$linked" ] ||
  die "$module's build replaces $nats_server with ${listed#* }: the hooks patch an upstream release, and the hooked copy would replace the replacement, so a replaced nats-server is refused"
[ -n "$server" ] || server="${linked#v}"
patch_dir="$hooked/v$server"
[ -f "$patch_dir/server.patch" ] && [ -f "$patch_dir/zz_measure_write.go" ] ||
  die "no hooks for nats-server $server: $patch_dir holds no server.patch and zz_measure_write.go"

# The points this version's hooks report: the "<area>.<event>" string each hook call passes, in
# the lines the patch adds and in the version's own state writer. -drop takes these names alone,
# and a name that is none is refused here, before anything is fetched, cut or built.
points="$({
  sed -n 's/^+\([^+].*\)$/\1/p' "$patch_dir/server.patch"
  cat "$patch_dir/zz_measure_write.go"
} | grep -E 'measure[A-Za-z]*\(' | grep -oE '"[a-z]+\.[A-Za-z]+"' | tr -d '"' | sort -u)" ||
  die "$patch_dir names no hook point"
for point in ${drops[@]+"${drops[@]}"}; do
  grep -qxF -- "$point" <<<"$points" ||
    die "-drop $point: no hook of nats-server $server reports \"$point\"; its points are $(paste -sd ' ' <<<"$points")"
done

# nats-server's tree, read where the module cache extracted it: `go list -m -json` names that
# directory and fetches nothing, and the .ziphash file the cache keeps beside the tree, which a
# cache saved without its zips keeps too (.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips),
# is the checksum go itself holds a cached tree to. `go mod download -json` is the fallback, for a
# version no cache holds: it fetches the zip (cmd/go/internal/modcmd/download.go calls
# DownloadZip) and prints its checksum. Either checksum must be the one forced-order.sum holds.
# Both run from the work directory, where no go.mod is, so the module's own go.sum is not touched.
want="$(awk -v path="$nats_server" -v version="v$server" '$1 == path && $2 == version { print $3 }' "$sums")"
[ -n "$want" ] ||
  die "$sums holds no checksum of $nats_server@v$server: add the two lines, in go.sum's format, of the Sum and GoModSum that go mod download -json $nats_server@v$server prints"
ziphash="$(go env GOMODCACHE)/cache/download/$(sed 's/[A-Z]/!\L&/g' <<<"$nats_server")/@v/v$server.ziphash"
source_dir="$(cd "$work" && GOWORK=off go list -m -json "$nats_server@v$server" 2>/dev/null | jq -r '.Dir // empty')" ||
  source_dir=""
if [ -n "$source_dir" ] && [ -d "$source_dir" ] && [ -f "$ziphash" ]; then
  got="$(cat "$ziphash")"
else
  (cd "$work" && GOWORK=off go mod download -json "$nats_server@v$server") >"$work/download.json" ||
    die "go mod download could not fetch $nats_server@v$server"
  source_dir="$(jq -r '.Dir // empty' "$work/download.json")" || die "jq could not read go mod download's answer"
  got="$(jq -r '.Sum // empty' "$work/download.json")"
fi
[ -n "$source_dir" ] && [ -d "$source_dir" ] || die "neither go list -m nor go mod download found a source for $nats_server@v$server"
[ "$got" = "$want" ] ||
  die "$nats_server@v$server in $source_dir has the checksum ${got:-(none)}, and $sums holds $want"
copy="$work/nats-server"
cp -R "$source_dir" "$copy"
chmod -R u+w "$copy"
grep -qF "VERSION = \"$server\"" "$copy/server/const.go" ||
  die "$source_dir is not nats-server $server: its server/const.go declares another VERSION"
patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$patch_dir/server.patch" ||
  die "$patch_dir/server.patch does not apply to nats-server v$server's own files"
# The hooks' declarations, shared by every version, and the version's own state writer.
cp "$hooked/zz_measure.go" "$copy/server/zz_measure.go"
cp "$patch_dir/zz_measure_write.go" "$copy/server/zz_measure_write.go"

# -drop: the hook calls of the patched files that pass the point, exactly. nats-server's own lines
# call no measure function, so no line of its own is ever cut.
hooked_files=()
while IFS= read -r file; do
  hooked_files+=("$copy/server/$file")
done < <(sed -n 's|^+++ b/server/\(.*\.go\)$|\1|p' "$patch_dir/server.patch")
hooked_files+=("$copy/server/zz_measure.go" "$copy/server/zz_measure_write.go")
for point in ${drops[@]+"${drops[@]}"}; do
  removed=0
  for path in "${hooked_files[@]}"; do
    lines="$(awk -v q="\"$point\"" 'index($0, q) && /measure[A-Za-z]*\(/ { n++ } END { print n + 0 }' "$path")"
    [ "$lines" -gt 0 ] || continue
    awk -v q="\"$point\"" '!(index($0, q) && /measure[A-Za-z]*\(/)' "$path" >"$path.kept"
    mv "$path.kept" "$path"
    removed=$((removed + lines))
  done
  [ "$removed" -gt 0 ] || die "-drop $point: no hook line of the patched server names \"$point\""
  echo "forced-order.sh: dropped $removed hook line(s) naming \"$point\"" >&2
done

if [ -n "$in_workspace" ]; then
  go work edit -replace="$nats_server=$copy" "$work/go.work"
else
  go mod edit -replace="$nats_server=$copy" "$work/go.mod"
fi
echo "forced-order.sh: nats-server v$server, hooked by $patch_dir, in $module, built in $build" >&2

# Every module the build reads, resolved and fetched before it: a checksum that the copy's
# checksums lacked and go recorded unasked (GOSUMDB=off asks no database) is one no committed file
# holds, so the run stops, naming it.
list_flags=()
list_output=/dev/null
if [ -n "$list_files" ]; then
  list_flags=("-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,DepOnly,Error")
  list_output="$work/packages.json"
fi
"${go_cmd[@]}" list "${flags[@]}" -deps -test ${list_flags[@]+"${list_flags[@]}"} "$@" >"$list_output" ||
  die "go list could not resolve the modules of $* in $build"
added="$(LC_ALL=C comm -13 <(LC_ALL=C sort -u "$work/checksums.held") <(LC_ALL=C sort -u "$checksums"))"
[ -z "$added" ] ||
  die "the build needs checksums that neither the files it copied nor $sums hold, and no go command here asks the checksum database; check each against sum.golang.org and add it to $sums:"$'\n'"$added"
if [ -n "$list_files" ]; then
  json_flags=$(printf '%s\0' "${flags[@]}" | jq -Rs 'split("\u0000")[:-1]') ||
    die "could not encode the build flags"
  jq -s --argjson flags "$json_flags" --arg directory "$module" --arg server "$server" --arg workspace "$build" \
    '{flags: $flags, directory: $directory, identity: ($workspace + "; nats-server v" + $server), packages: .}' "$list_output" ||
    die "could not encode the prepared compilation"
fi
if [ -n "$resolve_only" ]; then
  echo "forced-order.sh: resolved the modules of $* on nats-server v$server in $build" >&2
  exit 0
fi

# Every package named must declare a forced-order test: go test -list prints each matching name,
# then the package's own `ok` line, or a `?` line for a package with no test files.
"${go_cmd[@]}" test "${flags[@]}" -list '^TestForcedOrder' "$@" >"$work/list" ||
  { cat "$work/list" >&2; die "go test -list failed"; }
empty="$(awk '
  /^TestForcedOrder/ { n++; next }
  /^ok[ \t]/ { if (n == 0) print $2; n = 0; seen++; next }
  /^\?[ \t]/ { print $2; n = 0; seen++; next }
  END { if (seen == 0) print "UNKNOWN: go test -list named no package" }
' "$work/list")"
[ -z "$empty" ] || die "no TestForcedOrder test in: $empty"

# Every package named must also run one. A package whose forced-order tests all skip would end
# in `ok`: the script prints a FAIL line instead and fails the run.
events_dir="$work"
if [ -n "${RUNNER_TEMP:-}" ]; then
  events_dir="$RUNNER_TEMP/go-test-events"
  mkdir -p "$events_dir"
fi
# go_cpu_record.py's RANDOM_INVOCATIONS reads this filename's shape.
events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-XXXXXX")
run_forced_order_tests() {
  "${go_cmd[@]}" test -json "${flags[@]}" -count=1 -v -timeout "${GO_TEST_TIMEOUT:-10m}" -run '^TestForcedOrder' "$@"
}

# Follow each package's events independently: another package's output may interrupt a line.
# Merge stderr into the log outside the pipeline so it never enters the events file.
{
  run_forced_order_tests "$@" |
    tee --output-error=exit "$events" |
    jq --unbuffered -nRj '
      def start_line: if .open_source == null then "" else "\n" end;

      # The output of a package (source "" for an event with no Package) can leave a line open, and
      # text from another source then starts a new line. A non-JSON line (source false) and the
      # verdict this script writes (source null) always end their line.
      def emit($text; $source):
        if $text == "" then .text = ""
        else
          .text = (if .open_source == $source then $text else start_line + $text end)
          | .open_source = (if $text | endswith("\n") then null else $source end)
        end;

      # Raw inputs are strings. Null marks the end of the stream.
      foreach (inputs, null) as $line (
        {ran: {}, refused: [], text: "", open_source: null};
        if $line == null then .
        else
          ($line | fromjson? // null) as $event
          | if ($event | type) != "object" then emit($line + "\n"; false)
            else
              ($event.Package // "") as $package
              | ($event.Output // "") as $output
              | if $package == "" then emit($output; $package)
                elif ($event.Action == "pass" or $event.Action == "fail")
                  and ($event.Test // "" | test("^TestForcedOrder[^/]*$")) then
                  .ran[$package] = true | emit($output; $package)
                elif $event.Action == "output" and $event.Test == null
                  and ($output | test("^ok[[:blank:]]")) and (.ran[$package] | not) then
                  .refused += [$package]
                  | emit("FAIL\t\($package)\t(forced-order.sh: every TestForcedOrder test of the package skipped, so none ran)\n"; null)
                else emit($output; $package) end
            end
        end;
        if $line != null then .text
        elif .refused != [] then
          (start_line + "forced-order.sh: no TestForcedOrder test ran in: \(.refused | join(" "))\n"),
          ("" | halt_error(1))
        else empty end
      )
    ' || {
    statuses=("${PIPESTATUS[@]}")
    # Keep the first failure, in pipeline order: Go, tee, then jq.
    for status in "${statuses[@]}"; do
      if [ "$status" -ne 0 ]; then
        exit "$status"
      fi
    done
  }
} 2>&1
