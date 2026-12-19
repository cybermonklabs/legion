#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29] [-drop <hold point>]... [-timeout <duration>] [-spread <package>]... <package>...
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
# where the hooked version requires a later one: 2.10.29 adds go.uber.org/automaxprocs and
# changes no other version. A workspace that does not use the module, or that replaces a
# module with a directory, is refused. Replacements whose targets are module versions remain in
# the copied workspace. A module whose go.mod replaces nats-server is refused because the hooked
# copy would take the replacement's place.
# A module with no workspace builds on a copy of its go.mod with the replace added (go test
# -modfile, which go refuses in a workspace).
# The script reads go's JSON (go work edit -json, go list -m -json, go mod download -json) with jq. Nothing else of
# nats-server changes, and no
# build without this script sees a hook.
#
#   -C <module dir>  the Go module to test, as `go -C` takes it (relative to the caller's
#                    directory); packages/envoy by default. The packages are relative to it.
#   -server <v>      the nats-server the tests link; by default the version the build links
#                    (2.15.4 today, the clustered hub's), and 2.10.29 is the other hooked
#                    version. A version testdata/hooked
#                    has no directory for is refused, so a module that moves to a new
#                    nats-server fails here until its hooks are ported, and so is an empty one,
#                    so a step written `-server "$V"` with V unset does not test the default.
#   -drop <point>    removes the hook calls naming that point, exactly, from the patched copy
#                    before the build, so the point is never reached: the control that a test
#                    holding there fails without it. A name no hook call of that version's hooks
#                    passes is refused before the build, so a mistyped point cannot "fail" a test
#                    on a compile error instead. Repeatable.
#   -timeout <d>     go test's -timeout, in place of its 10 minutes (go's duration syntax: 25m).
#                    An empty value is refused, so a step written `-timeout "$T"` with T unset does
#                    not take the default.
#   -spread <pkg>    when the run is sharded (below), deals that package's tests one by one over
#                    the shards, where every other package runs whole on one shard. It names a
#                    package of the run as the packages are named; an empty value, or one that
#                    names no package the run lists, is refused. Repeatable. A run of one shard
#                    runs every package whole whatever it says.
#
# It fails, naming the package, when a package it is given declares no TestForcedOrder test, or
# runs none (every one it declares skipped), so a step that names a package whose tests were
# renamed, moved or skipped goes red rather than green with nothing held; such a package's `ok`
# line is printed as a FAIL line. The -timeout flag takes precedence over GO_TEST_TIMEOUT.
# Without the flag, GO_TEST_TIMEOUT sets the timeout, defaulting to 10m if unset or empty.
# The CI jobs count that timeout in their time budgets. The copies of go.mod and go.sum, or of
# go.work and go.work.sum, may gain the checksums the build needs; the repository's own files are
# never written. scripts/forced-order.test.sh holds it to these refusals.
#
# Sharded (a target's shard_count: Bazel runs the script once a shard, each run with
# TEST_TOTAL_SHARDS, above 1, and its own TEST_SHARD_INDEX, from 0), every shard lists the
# packages' tests as one run does, then deals the work over the shards forward and back (shards 1,
# 2, 2, 1, 1, 2, ... of two), so no shard always takes the first of two neighbours: each -spread
# package's tests one by one, in its listing's order, and every other package whole, in the order
# the packages are listed, which is the order they are named in. A shard runs its own share
# alone, in one go test of the packages it holds a test of, with -run ^(<its test names>)$, and
# touches TEST_SHARD_STATUS_FILE to tell Bazel it read its shard. Before that go test, every shard
# checks that the shards' runs together would run each listed test exactly once (a name two
# packages declare, one of them run on a shard that holds the name for the other, would run
# twice), and that it holds a test; after it, that it ran each test it holds and none it does not.
# The checks above apply to each shard's own run: a package whose tests on a shard all skip fails
# that shard. A shard variable that names no shard is refused before anything is built. With no
# shard variable, with Bazel's TEST_TOTAL_SHARDS=0 of an unsharded target, or with one shard, the
# run is one go test of every package, as above.
#
# The log shows Go's verbose output. The script keeps stdout from go test -json in
# $RUNNER_TEMP/go-test-events/forced-order-*.jsonl where RUNNER_TEMP is set, or in its temporary
# directory, removed on exit.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
hooked="$envoy/internal/testnats/testdata/hooked"
nats_server='github.com/nats-io/nats-server/v2'

die() {
  echo "forced-order.sh: $*" >&2
  exit 1
}

usage() {
  echo "usage: forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29] [-drop <hold point>]... [-timeout <duration>] [-spread <package>]... <package>..." >&2
  exit 2
}

module="$envoy"
server=""
drops=()
spreads=()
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
      [ -n "$2" ] || die "-server '' names no version: give 2.15.4 or 2.10.29, or leave -server out for the version the build links"
      server="$2"
      shift 2
      ;;
    -drop)
      [ $# -ge 2 ] || usage
      drops+=("$2")
      shift 2
      ;;
    -timeout)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-timeout '' names no duration: give one in go's syntax, such as 25m, or leave -timeout out for go test's 10 minutes"
      GO_TEST_TIMEOUT="$2"
      shift 2
      ;;
    -spread)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-spread '' names no package: give a package the run names, such as ./internal/bus/"
      spreads+=("$2")
      shift 2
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
# The shard this run is (above). Bazel numbers the shards from 0, and gives an unsharded test
# TEST_TOTAL_SHARDS=0.
shards="${TEST_TOTAL_SHARDS:-0}"
shard="${TEST_SHARD_INDEX:-0}"
[[ $shards =~ ^(0|[1-9][0-9]*)$ ]] || die "TEST_TOTAL_SHARDS '$shards' is no whole number of shards"
[ "$shards" -gt 0 ] || shards=1
[[ $shard =~ ^(0|[1-9][0-9]*)$ ]] && [ "$shard" -lt "$shards" ] ||
  die "TEST_SHARD_INDEX '$shard' names no shard of $shards"
[ -z "${TEST_SHARD_STATUS_FILE:-}" ] || touch "$TEST_SHARD_STATUS_FILE"
command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"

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
# go.sum. Even reading the linked version can record checksums (a go.mod moved to a version whose
# checksums go.work.sum lacks), so that read goes to the copy too.
if [ -n "$in_workspace" ]; then
  cp "$workspace" "$work/go.work"
  [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$work/go.work.sum"
  for use in "${uses[@]}"; do
    go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$work/go.work"
  done
  go_cmd=(env "GOWORK=$work/go.work" go)
  modflags=()
  build="a copy of $workspace"
else
  cp go.mod "$work/go.mod"
  [ ! -f go.sum ] || cp go.sum "$work/go.sum"
  go_cmd=(env GOWORK=off "GOFLAGS=${GOFLAGS:+$GOFLAGS }-mod=mod" go)
  modflags=(-modfile="$work/go.mod")
  build="a copy of $module/go.mod, with no workspace"
fi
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
# directory and fetches nothing. `go mod download` fetches the module's zip whenever the cache holds
# none (cmd/go/internal/modcmd/download.go calls DownloadZip), and the CI caches are saved without
# their zips (.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips), so it would fetch
# the zip on every run. It is the fallback, for a version no cache holds (-server 2.10.29, which
# no build links). Both run from the work directory, where no go.mod is,
# so the module's own go.sum is not touched.
source_dir="$(cd "$work" && GOWORK=off go list -m -json "$nats_server@v$server" 2>/dev/null | jq -r '.Dir // empty')" ||
  source_dir=""
if [ -z "$source_dir" ] || [ ! -d "$source_dir" ]; then
  (cd "$work" && GOWORK=off go mod download -json "$nats_server@v$server") >"$work/download.json" ||
    die "go mod download could not fetch $nats_server@v$server"
  source_dir="$(jq -r '.Dir // empty' "$work/download.json")" || die "jq could not read go mod download's answer"
fi
[ -n "$source_dir" ] && [ -d "$source_dir" ] || die "neither go list -m nor go mod download found a source for $nats_server@v$server"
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

# Each -spread package as the listing names it, which must be a package the run lists.
spread_paths=()
for package in ${spreads[@]+"${spreads[@]}"}; do
  path="$("${go_cmd[@]}" list "${flags[@]}" -f '{{.ImportPath}}' "$package")" ||
    die "go list could not read -spread $package"
  awk -v path="$path" '/^ok[ \t]/ && $2 == path { found = 1 } END { exit !found }' "$work/list" ||
    die "-spread $package names no package the run lists"
  spread_paths+=("$path")
done

# Sharded (above): the shard of each listed test, "<package>\t<test>\t<shard>" in the plan; then
# this shard's packages and -run pattern. dealt is the shard of the i-th thing dealt, from 0.
packages=("$@")
run_pattern='^TestForcedOrder'
if [ "$shards" -gt 1 ]; then
  awk -v OFS='\t' -v shards="$shards" -v spread="${spread_paths[*]-}" '
    function dealt(i,  r) { r = i % (2 * shards); return r < shards ? r : 2 * shards - 1 - r }
    BEGIN { n = split(spread, paths, " "); for (i = 1; i <= n; i++) spreading[paths[i]] = 1 }
    /^TestForcedOrder/ { names[++count] = $0; next }
    /^ok[ \t]/ {
      if (!($2 in spreading)) whole = dealt(wholes++)
      for (i = 1; i <= count; i++) print $2, names[i], (($2 in spreading) ? dealt(i - 1) : whole)
      count = 0
    }
  ' "$work/list" >"$work/plan"
  # A shard runs, in each package it runs, every test whose name it holds in any package.
  twice="$(awk -F'\t' -v shards="$shards" '
    { package[NR] = $1; name[NR] = $2; runs[$3, $1] = 1; holds[$3, $2] = 1 }
    END {
      for (i = 1; i <= NR; i++) {
        count = 0
        for (s = 0; s < shards; s++) if (((s, package[i]) in runs) && ((s, name[i]) in holds)) count++
        if (count != 1) print package[i] " " name[i] " would run on " count " shards"
      }
    }
  ' "$work/plan")"
  [ -z "$twice" ] ||
    die "the shards' go test runs would not run each listed forced-order test once: $(paste -sd ';' <<<"$twice" | sed 's/;/; /g')"
  mapfile -t packages < <(awk -F'\t' -v s="$shard" '$3 == s && !seen[$1]++ { print $1 }' "$work/plan")
  [ "${#packages[@]}" -gt 0 ] ||
    die "shard $((shard + 1)) of $shards holds no forced-order test: the run has fewer whole packages and tests of -spread packages to deal than shards"
  # A Go identifier holds no character a regular expression reads as other than itself.
  run_pattern="^($(awk -F'\t' -v s="$shard" '$3 == s && !seen[$2]++ { print $2 }' "$work/plan" | paste -sd '|'))\$"
  awk -F'\t' -v s="$shard" -v shards="$shards" '
    !($1 in total) { order[++n] = $1 }
    { total[$1]++ }
    $3 == s { held[$1]++; names[$1] = names[$1] " " $2 }
    END {
      for (i = 1; i <= n; i++) {
        p = order[i]
        if (held[p]) printf "forced-order.sh: shard %d of %d runs %d of the %d forced-order tests of %s:%s\n", s + 1, shards, held[p], total[p], p, names[p]
        else printf "forced-order.sh: shard %d of %d runs no forced-order test of %s\n", s + 1, shards, p
      }
    }
  ' "$work/plan" >&2
fi

# Every package named must also run one. A package whose forced-order tests all skip would end
# in `ok`: the script prints a FAIL line instead and fails the run.
events_dir="$work"
if [ -n "${RUNNER_TEMP:-}" ]; then
  events_dir="$RUNNER_TEMP/go-test-events"
  mkdir -p "$events_dir"
fi
events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-XXXXXX")
run_forced_order_tests() {
  "${go_cmd[@]}" test -json "${flags[@]}" -count=1 -v -timeout "${GO_TEST_TIMEOUT:-10m}" -run "$run_pattern" "$@"
}

# Follow each package's events independently: another package's output may interrupt a line.
# Merge stderr into the log outside the pipeline so it never enters the events file.
{
  run_forced_order_tests "${packages[@]}" |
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

# Sharded: the tests this shard ran must be the tests it holds, so that, with the check before its
# go test, each listed test ran on exactly one shard.
if [ "$shards" -gt 1 ]; then
  jq -rR 'fromjson? | objects | select(.Test != null and (.Test | test("^TestForcedOrder[^/]*$"))
    and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | "\(.Package)\t\(.Test)"' "$events" |
    LC_ALL=C sort -u >"$work/ran"
  awk -F'\t' -v OFS='\t' -v s="$shard" '$3 == s { print $1, $2 }' "$work/plan" | LC_ALL=C sort -u >"$work/held"
  unrun="$(LC_ALL=C comm -23 "$work/held" "$work/ran" | tr '\t' ' ' | paste -sd ',' | sed 's/,/, /g')"
  elsewhere="$(LC_ALL=C comm -13 "$work/held" "$work/ran" | tr '\t' ' ' | paste -sd ',' | sed 's/,/, /g')"
  [ -z "$unrun" ] ||
    echo "forced-order.sh: shard $((shard + 1)) of $shards did not run forced-order tests it holds: $unrun" >&2
  [ -z "$elsewhere" ] ||
    echo "forced-order.sh: shard $((shard + 1)) of $shards ran forced-order tests another shard holds: $elsewhere" >&2
  [ -z "$unrun$elsewhere" ] || exit 1
fi
