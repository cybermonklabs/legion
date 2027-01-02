#!/usr/bin/env bash
set -euo pipefail

readonly -a cluster_test_parts=(refusals path typing open-docs units daemons waits render module-archives stored-order-overlays help outage outage-measures migrate-step roll roll-runs replicas counts markers)
readonly cluster_test_part=${1-}
cluster_test_usage() {
  printf 'Usage: bash loadtest/cluster/cluster.test.sh <part> | --parts[=<part>,...] | --parts-but=<part>,... | -h | --help\n'
  printf '  %-22s %s\n' '<part>' 'run that part alone' '--parts' 'print the parts, one a line' \
    '--parts=<part>,...' 'print these parts alone' '--parts-but=<part>,...' 'print every part but these' '-h, --help' 'print this help'
  printf 'Parts:\n'
  printf '%s\n' "${cluster_test_parts[@]}"
  printf '%s\n' 'Run all parts, each in its own process:' \
    'rc=0; for p in $(bash loadtest/cluster/cluster.test.sh --parts); do bash loadtest/cluster/cluster.test.sh "$p" || rc=1; done; [ "$rc" = 0 ]'
}
if [ "$#" -eq 1 ] && { [ "$cluster_test_part" = -h ] || [ "$cluster_test_part" = --help ]; }; then
  cluster_test_usage
  exit 0
fi
is_part() {
  local part
  for part in "${cluster_test_parts[@]}"; do
    [ "$part" != "$1" ] || return 0
  done
  return 1
}
list_parts() {
  local part listed=$1
  local -a named
  IFS=, read -ra named <<<"$2"
  for part in "${named[@]}"; do
    is_part "$part" || { printf 'cluster.test.sh: %s names no part: %s\n' "$cluster_test_part" "$part" >&2; return 2; }
  done
  for part in "${cluster_test_parts[@]}"; do
    if [[ ",$2," == *",$part,"* ]]; then "$listed"; else ! "$listed"; fi || continue
    printf '%s\n' "$part"
  done
}
if [ "$#" -eq 1 ]; then
  case $cluster_test_part in
    --parts) list_parts false ''; exit ;;
    --parts=?*) list_parts true "${cluster_test_part#*=}"; exit ;;
    --parts-but=?*) list_parts false "${cluster_test_part#*=}"; exit ;;
  esac
fi
if [ "$#" -ne 1 ] || ! is_part "$cluster_test_part"; then
  cluster_test_usage >&2
  exit 2
fi

part_module_archives() (
  local test_here repo root real_go layout reader commit expected_module expected_mod expected_sum
  local nested_commit root_commit no_sum_commit missing_commit linked_commit linked_sum_commit refusal
  local status failed=0 archive_root module_file package_path
  test_here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
  real_go=$(command -v go)
  root=$(mktemp -d "${TMPDIR:-/tmp}/cluster-module-archives.XXXXXX")
  root=$(cd -- "$root" && pwd -P)
  trap 'rm -rf -- "$root"' EXIT
  repo=$root/repo
  mkdir -p "$repo/packages/envoy/cmd/dispatch" "$repo/packages/envoy/internal/identity" \
    "$repo/packages/envoy/internal/dispatch/store/migrations" "$repo/outside-sentinel" "$repo/tools" "$root/bin"
  export GOWORK=off GOTOOLCHAIN=local GOENV=off GOPROXY=off GOSUMDB=off GOFLAGS='-mod=readonly -buildvcs=false' CGO_ENABLED=0
  unset LOADTEST_DISPATCH_SRC LOADTEST_DISPATCH_COMMIT
  git -C "$repo" init -q
  git -C "$repo" config user.email reader-fixture@example.invalid
  git -C "$repo" config user.name reader-fixture
  git -C "$repo" config commit.gpgsign false
  printf 'outside the selected source slice\n' >"$repo/outside-sentinel/keep"
  printf 'module example.invalid/outside\n\ngo 1.21\n' >"$repo/tools/go.mod"
  printf 'go 1.21\n\nuse ./packages/envoy\n' >"$repo/go.work"
  printf 'module github.com/sjawhar/envoy\n\ngo 1.21\n' >"$repo/packages/envoy/go.mod"
  printf '\n' >"$repo/packages/envoy/go.sum"
  printf 'package identity\n\nconst Revision = "nested"\n' >"$repo/packages/envoy/internal/identity/identity.go"
  cat >"$repo/packages/envoy/cmd/dispatch/main.go" <<'EOF'
package main

import "github.com/sjawhar/envoy/internal/identity"

func main() { println(identity.Revision) }
EOF
  printf 'package main\n' >"$repo/packages/envoy/cmd/dispatch/pprof.go"
  printf 'package main\n\nvar subcommands = []string{}\n' >"$repo/packages/envoy/cmd/dispatch/subcommands.go"
  : >"$repo/packages/envoy/internal/dispatch/store/migrations/0001_first.up.sql"
  cp "$repo/packages/envoy/go.mod" "$root/nested.mod"
  cp "$repo/packages/envoy/go.sum" "$root/nested.sum"
  git -C "$repo" add .
  git -C "$repo" commit -qm nested
  nested_commit=$(git -C "$repo" rev-parse HEAD)

  rm -- "$repo/go.work" "$repo/packages/envoy/go.mod" "$repo/packages/envoy/go.sum"
  printf 'module github.com/cybermonklabs/legion\n\ngo 1.21\n' >"$repo/go.mod"
  printf '\n\n' >"$repo/go.sum"
  printf 'package identity\n\nconst Revision = "root"\n' >"$repo/packages/envoy/internal/identity/identity.go"
  cat >"$repo/packages/envoy/cmd/dispatch/main.go" <<'EOF'
package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/identity"

func main() { println(identity.Revision) }
EOF
  cp "$repo/go.mod" "$root/root.mod"
  cp "$repo/go.sum" "$root/root.sum"
  git -C "$repo" add -A
  git -C "$repo" commit -qm root
  root_commit=$(git -C "$repo" rev-parse HEAD)
  rm -- "$repo/go.sum"
  git -C "$repo" add -A
  git -C "$repo" commit -qm root-without-sum
  no_sum_commit=$(git -C "$repo" rev-parse HEAD)
  rm -- "$repo/go.mod"
  git -C "$repo" add -A
  git -C "$repo" commit -qm missing-metadata
  missing_commit=$(git -C "$repo" rev-parse HEAD)
  printf 'module github.com/cybermonklabs/legion\n\ngo 1.21\n' >"$root/outside.mod"
  ln -s -- "$root/outside.mod" "$repo/go.mod"
  git -C "$repo" add -A
  git -C "$repo" commit -qm linked-metadata
  linked_commit=$(git -C "$repo" rev-parse HEAD)
  rm -- "$repo/go.mod"
  printf 'module github.com/cybermonklabs/legion\n\ngo 1.21\n' >"$repo/go.mod"
  printf '\n' >"$root/outside.sum"
  ln -s -- "$root/outside.sum" "$repo/go.sum"
  git -C "$repo" add -A
  git -C "$repo" commit -qm linked-sum
  linked_sum_commit=$(git -C "$repo" rev-parse HEAD)
  rm -- "$repo/go.mod" "$repo/go.sum"
  printf 'module github.com/cybermonklabs/legion\n\ngo 1.21\n\n// checkout-only metadata\n' >"$repo/go.mod"
  printf 'package identity\n\nconst Revision = "checkout"\n' >"$repo/packages/envoy/internal/identity/identity.go"

  source "$test_here/cluster.sh"
  export LOADTEST_SRC=$repo LOADTEST_ROOT=$root/stack LOADTEST_PG_BINDIR=$root/pgbin
  source "$test_here/../stack.sh"
  REPO_DIR=$repo
  mkdir -p "$BIN"
  go() {
    if [[ ${1:-} == build ]]; then
      archive_root=${PWD%/packages/envoy}
      module_file=$(GOWORK=off "$real_go" env GOMOD) || return 1
      [[ $module_file == "$archive_root/$expected_module" ]] || {
        printf 'FAIL: selected %s instead of archived %s\n' "$module_file" "$expected_module" >&2
        return 1
      }
      cmp -s "$expected_mod" "$module_file" || return 1
      if [[ -n $expected_sum ]]; then
        cmp -s "$expected_sum" "${module_file%.mod}.sum" || return 1
      else
        [[ ! -e ${module_file%.mod}.sum ]] || return 1
      fi
      [[ ! -e $archive_root/outside-sentinel && ! -e $archive_root/tools && ! -e $archive_root/go.work ]] || {
        printf 'FAIL: the partial archive included files outside its source and module inputs\n' >&2
        return 1
      }
      package_path=$(GOWORK=off "$real_go" list -f '{{.ImportPath}}' ./cmd/dispatch) || return 1
      case $layout in
        nested) [[ $package_path == github.com/sjawhar/envoy/cmd/dispatch ]] || return 1 ;;
        *) [[ $package_path == github.com/cybermonklabs/legion/packages/envoy/cmd/dispatch ]] || return 1 ;;
      esac
    fi
    "$real_go" "$@"
  }

  for layout in nested root root-without-sum; do
    case $layout in
      nested)
        commit=$nested_commit expected_module=packages/envoy/go.mod
        expected_mod=$root/nested.mod expected_sum=$root/nested.sum
        ;;
      root)
        commit=$root_commit expected_module=go.mod
        expected_mod=$root/root.mod expected_sum=$root/root.sum
        ;;
      root-without-sum)
        commit=$no_sum_commit expected_module=go.mod
        expected_mod=$root/root.mod expected_sum=""
        ;;
    esac
    for reader in cluster stack; do
      set +e
      (
        set -e
        if [[ $reader == cluster ]]; then
          build_at_commit "$commit" ./cmd/dispatch "$root/bin/$reader-$layout"
        else
          build_dispatch_at "$commit" "$root/bin/$reader-$layout"
          jq -e --arg commit "$commit" --arg tree "$(git -C "$repo" rev-parse "$commit:packages/envoy")" \
            '.dispatch_commit == $commit and .dispatch_tree == $tree and .build_dirty == false and .dispatch_pprof_overlay == false' \
            "$root/bin/$reader-$layout.json" >/dev/null
        fi
        [[ $("$root/bin/$reader-$layout" 2>&1) == "${layout%%-without-sum}" ]]
      ) >"$root/build.log" 2>&1
      status=$?
      set -e
      if ((status)); then
        printf 'FAIL: %s builds selected %s metadata (exit %s)\n' "$reader" "$layout" "$status" >&2
        cat "$root/build.log" >&2
        failed=1
      else
        printf 'PASS: %s builds selected %s metadata without unrelated files\n' "$reader" "$layout"
      fi
    done
  done
  unset -f go
  printf 'module example.invalid/enclosing\n\ngo 1.21\n' >"$root/go.mod"
  for layout in missing linked linked-sum; do
    refusal='no in-tree Go module for packages/envoy'
    case $layout in
      missing) commit=$missing_commit ;;
      linked) commit=$linked_commit ;;
      linked-sum) commit=$linked_sum_commit refusal="$refusal: its go.sum is no regular file inside the export" ;;
    esac
    for reader in cluster stack stack-cached; do
      if [[ $reader == stack-cached && ! -f $ROOT/dispatch-src/$commit/.complete ]]; then
        printf 'FAIL: stack kept no export of the selected %s commit to build again\n' "$layout" >&2
        failed=1
        continue
      fi
      set +e
      (
        set -e
        if [[ $reader == cluster ]]; then
          build_at_commit "$commit" ./cmd/dispatch "$root/bin/$reader-$layout"
        else
          build_dispatch_at "$commit" "$root/bin/$reader-$layout"
        fi
      ) >"$root/refused.out" 2>"$root/refused.err"
      status=$?
      set -e
      if ((status == 0)) || [[ -e $root/bin/$reader-$layout ]] || ! grep -qF "$refusal" "$root/refused.err"; then
        printf 'FAIL: %s built a selected commit with %s module metadata from outside its archive (exit %s)\n' "$reader" "$layout" "$status" >&2
        cat "$root/refused.out" "$root/refused.err" >&2
        failed=1
      else
        printf 'PASS: %s refuses a selected commit with %s module metadata beneath an enclosing module\n' "$reader" "$layout"
      fi
    done
  done
  exit "$failed"
)

if [[ $cluster_test_part == module-archives ]]; then
  part_module_archives
  exit
fi

part_stored_order_overlays() (
  local test_here root real_go layout source_layout tree metadata other_metadata selected_module other_module source_prefix
  local entry selected overlay linked output printed status failed=0 builds tool tool_first="" sentinel
  test_here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
  real_go=$(command -v go)
  root=$(mktemp -d "${TMPDIR:-/tmp}/cluster-stored-order.XXXXXX")
  root=$(cd -- "$root" && pwd -P)
  trap 'rm -rf -- "$root"' EXIT
  mkdir -p "$root/bin" "$root/sentinel"
  export GOWORK=off GOTOOLCHAIN=local GOENV=off GOPROXY=off GOSUMDB=off GOFLAGS='-mod=readonly -buildvcs=false' CGO_ENABLED=0
  source "$test_here/cluster.sh"
  tool=$root/bin/.target-go/target-go
  go() {
    [[ " $* " != *" -o target-go "* ]] || printf '%s\n' "$PWD" >>"$root/target-go-builds"
    "$real_go" "$@"
  }
  subcommand_table() {
    printf '%s\n' 'package main' '' 'type subcommand struct {' $'\tname string' $'\trun  func([]string)' '}' '' \
      'var subcommands = []subcommand{' "$@" '}'
  }

  for layout in old root; do
    tree=$root/$layout
    if [[ $layout == old ]]; then
      source_layout=root metadata=packages/envoy/go.mod other_metadata=go.mod
      selected_module=github.com/sjawhar/envoy other_module=github.com/cybermonklabs/legion
      source_prefix=$other_module/packages/envoy
      entry=$'\t{name: "stored-order", run: func(args []string) {'
    else
      source_layout=old metadata=go.mod other_metadata=packages/envoy/go.mod
      selected_module=github.com/cybermonklabs/legion other_module=github.com/sjawhar/envoy
      source_prefix=$other_module
      entry=$'\t{"stored-order", func(args []string) {'
    fi
    mkdir -p "$tree/packages/envoy/internal/identity" "$tree/packages/envoy/internal/dispatch/docs" \
      "$tree/packages/envoy/cmd/dispatch"
    git -C "$tree" init -q
    git -C "$tree" config user.email reader-fixture@example.invalid
    git -C "$tree" config user.name reader-fixture
    git -C "$tree" config commit.gpgsign false
    printf 'module %s\n\ngo 1.21\n' "$selected_module" >"$tree/$metadata"
    printf 'package identity\n\nconst Tree = "selected-stored-order"\n' >"$tree/packages/envoy/internal/identity/identity.go"
    cat >"$tree/packages/envoy/cmd/dispatch/main.go" <<'EOF'
package main

import "os"

func main() {
	if len(os.Args) != 2 {
		os.Exit(2)
	}
	for _, entry := range subcommands {
		if entry.name == os.Args[1] {
			entry.run(os.Args[2:])
			return
		}
	}
	os.Exit(2)
}
EOF
    subcommand_table >"$tree/packages/envoy/cmd/dispatch/subcommands.go"
    git -C "$tree" add -A
    git -C "$tree" commit -qm selected
    selected=$(git -C "$tree" rev-parse HEAD)

    rm -- "$tree/$metadata"
    printf 'module %s\n\ngo 1.21\n' "$other_module" >"$tree/$other_metadata"
    printf 'package identity\n\nconst Tree = "source-not-selected"\n' >"$tree/packages/envoy/internal/identity/identity.go"
    cat >"$tree/packages/envoy/internal/dispatch/docs/storedorder.go" <<EOF
package docs

import m "$source_prefix/internal/identity"

//go:generate echo "$source_prefix/internal/identity"
const Literal = "$source_prefix/internal/identity"

func Selected() string { return m.Tree }
EOF
    cat >"$tree/packages/envoy/cmd/dispatch/storedorder.go" <<EOF
package main

import (
	"fmt"

	d "$source_prefix/internal/dispatch/docs"
)

func storedOrder(_ []string) { fmt.Println(d.Selected(), d.Literal) }
EOF
    subcommand_table "$entry" $'\t\tstoredOrder(args)' $'\t}},' \
      >"$tree/packages/envoy/cmd/dispatch/subcommands.go"
    git -C "$tree" add -A
    git -C "$tree" commit -qm overlay-source
    overlay=$(git -C "$tree" rev-parse HEAD)

    REPO_DIR=$tree
    output=$root/bin/dispatch-$layout
    set +e
    (
      set -e
      build_at_commit "$selected" ./cmd/dispatch "$output" "$overlay"
    ) >"$root/build.log" 2>&1
    status=$?
    set -e
    if ((status)); then
      printf 'FAIL: a stored-order overlay of %s-layout source does not build in the %s-layout selected archive (exit %s)\n' \
        "$source_layout" "$layout" "$status" >&2
      cat "$root/build.log" >&2
      failed=1
      continue
    fi
    if [[ $layout == old ]]; then
      tool_first=$(stat -c '%i %y' -- "$tool" 2>/dev/null) || tool_first=""
    fi
    printed=$("$output" stored-order 2>&1) || true
    status=0
    "$output" unknown-command >/dev/null 2>&1 || status=$?
    if [[ $printed != "selected-stored-order $source_prefix/internal/identity" ]]; then
      printf 'FAIL: the %s-layout overlay build printed %s, not the selected identity beside the untouched source literal\n' \
        "$layout" "$printed" >&2
      failed=1
    elif ((status != 2)); then
      printf 'FAIL: the %s-layout overlay build exits %s on an unknown command, not 2\n' "$layout" "$status" >&2
      failed=1
    elif [[ -e $tree/packages/daemon ]]; then
      printf 'FAIL: the %s-layout overlay build created packages/daemon in the fixture\n' "$layout" >&2
      failed=1
    else
      printf 'PASS: a stored-order overlay of %s-layout source compiles in the %s-layout selected archive\n' "$source_layout" "$layout"
    fi
  done

  builds=0
  [[ ! -f $root/target-go-builds ]] || builds=$(wc -l <"$root/target-go-builds")
  if [[ $builds != 1 || $(<"$root/target-go-builds") != "$root/bin/.target-go" || -z $tool_first ||
    $(stat -c '%i %y' -- "$tool") != "$tool_first" ]]; then
    printf 'FAIL: the two overlay builds did not share one target-go rewriter in %s (%s builds)\n' "$root/bin/.target-go" "$builds" >&2
    cat "$root/target-go-builds" >&2 2>/dev/null || true
    failed=1
  else
    printf 'PASS: overlay builds into one output directory build the target-go rewriter once and reuse it\n'
  fi

  sentinel=$root/sentinel/storedorder.go
  mv -- "$tree/packages/envoy/internal/dispatch/docs/storedorder.go" "$sentinel"
  cp -- "$sentinel" "$root/sentinel.want"
  ln -s -- "$sentinel" "$tree/packages/envoy/internal/dispatch/docs/storedorder.go"
  git -C "$tree" add -A
  git -C "$tree" commit -qm linked-overlay-source
  linked=$(git -C "$tree" rev-parse HEAD)
  output=$root/bin/dispatch-linked
  set +e
  (
    set -e
    build_at_commit "$selected" ./cmd/dispatch "$output" "$linked"
  ) >"$root/linked.log" 2>&1
  status=$?
  set -e
  if ((status == 0)) || [[ -e $output ]] || ! cmp -s -- "$root/sentinel.want" "$sentinel" ||
    ! grep -qE '^target-go: overlay source "[^"]*/packages/envoy/internal/dispatch/docs/storedorder\.go" is not a regular file$' "$root/linked.log"; then
    printf 'FAIL: build_at_commit followed a linked overlay file out of the archive (exit %s)\n' "$status" >&2
    cat "$root/linked.log" >&2
    failed=1
  else
    printf 'PASS: build_at_commit refuses an overlay file that links out of the archive and leaves the file it names unchanged\n'
  fi
  exit "$failed"
)

if [[ $cluster_test_part == stored-order-overlays ]]; then
  part_stored_order_overlays
  exit
fi

part_render() (
  local here charts repo cluster copied tools helm tool out
  local -a chart
  here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
  charts=$here/../../infra/internal/natschart
  helm=$(command -v helm) || { printf 'FAIL: render needs the pinned Helm on PATH\n' >&2; exit 1; }
  repo=$(mktemp -d "${TMPDIR:-/tmp}/cluster-render.XXXXXX")
  trap 'rm -rf -- "$repo"' EXIT
  cluster=$repo/packages/envoy/loadtest/cluster
  copied=$repo/packages/envoy/infra/internal/natschart
  tools=$repo/bin
  out=$repo/nats.yaml
  mkdir -p "$cluster" "$copied" "$tools" "$repo/scripts"
  cp -- "$here/../common.sh" "$cluster/.."
  cp -- "$here"/{cluster.sh,render-nats.sh,nats-values.yaml} "$cluster/"
  cp --no-preserve=mode -- "$charts"/nats-*.tgz "$copied/"
  chart=("$copied"/nats-*.tgz)
  if ((${#chart[@]} != 1)) || [[ ! -f ${chart[0]} ]]; then
    printf 'FAIL: expected exactly one vendored chart in %s\n' "$copied" >&2
    exit 1
  fi
  for tool in bash dirname mktemp cp sha256sum cut grep head sed sort tr cat mv rm; do
    ln -s "$(command -v "$tool")" "$tools/$tool"
  done
  export RENDER_FETCH_LOG=$repo/fetch.log RENDER_HELM=$helm
  cat >"$repo/scripts/fetch-ci-tool.sh" <<'EOF'
#!/bin/sh
set -eu
[ "$#" = 2 ] && [ "$1" = helm ]
printf '%s\n' "$1" >>"$RENDER_FETCH_LOG"
cp -- "$RENDER_HELM" "$2"
EOF
  chmod +x "$repo/scripts/fetch-ci-tool.sh"

  render() {
    PATH=$tools "$BASH" "$cluster/render-nats.sh" --pin-from "$here/manifests/nats.yaml" --out "$out"
  }
  fail_render() {
    printf 'FAIL: %s\n' "$1" >&2
    cat "$repo/render.log" >&2
    exit 1
  }

  printf 'changed chart\n' >>"${chart[0]}"
  if render >"$repo/render.log" 2>&1; then
    fail_render 'render accepted a changed chart'
  fi
  grep -Fq "${chart[0]} has sha256 " "$repo/render.log" &&
    grep -qE 'has sha256 [0-9a-f]{64}, not [0-9a-f]{64}; refusing it' "$repo/render.log" ||
    fail_render 'render did not diagnose the changed chart'
  [[ ! -e $RENDER_FETCH_LOG && ! -e $out && ! -e $out.tmp ]] ||
    fail_render 'render fetched Helm or wrote output before the chart check'
  cp -- "$charts/${chart[0]##*/}" "${chart[0]}"

  printf '#!/bin/sh\nprintf "v0.0.0\\n"\n' >"$repo/wrong-helm"
  chmod +x "$repo/wrong-helm"
  if RENDER_HELM=$repo/wrong-helm render >"$repo/render.log" 2>&1; then
    fail_render 'render accepted the wrong fetched Helm version'
  fi
  [[ $(<"$RENDER_FETCH_LOG") == helm && ! -e $out ]] &&
    grep -qF 'gave a helm that answers v0.0.0, and HELM pins' "$repo/render.log" ||
    fail_render 'render did not diagnose the wrong fetched Helm'
  rm -- "$RENDER_FETCH_LOG"
  render >"$repo/render.log" 2>&1 || fail_render 'render using fetched Helm failed'
  [[ $(<"$RENDER_FETCH_LOG") == helm ]] && cmp -s "$here/manifests/nats.yaml" "$out" ||
    fail_render 'fetched Helm did not reproduce the NATS manifest'

  rm -- "$RENDER_FETCH_LOG" "$out"
  ln -s "$helm" "$tools/helm"
  render >"$repo/render.log" 2>&1 || fail_render 'render using Helm on PATH failed'
  [[ ! -e $RENDER_FETCH_LOG ]] && cmp -s "$here/manifests/nats.yaml" "$out" ||
    fail_render 'Helm on PATH fetched a tool or did not reproduce the NATS manifest'
  printf 'PASS: the vendored NATS chart renders offline, and a changed chart or wrong Helm is refused\n'
)

part_help() (
  local here tmp script flag status flags want named
  here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
  # shellcheck source=packages/envoy/loadtest/parser-flags.sh
  # shellcheck disable=SC1091
  source "$here/../parser-flags.sh"
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/cluster-help.XXXXXX")
  trap 'rm -rf -- "$tmp"' EXIT
  help_fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
  mkdir -- "$tmp/bin"
  cat >"$tmp/bin/kubectl" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >>"$tmp/kubectl.log"
exit 1
EOF
  chmod +x -- "$tmp/bin/kubectl"
  for script in cluster.sh render-nats.sh; do
    flags=$(parser_flags "$here/$script")
    for want in --help -h; do
      grep -qx -- "$want" <<<"$flags" || help_fail "$script: its parser takes no $want: $flags"
    done
    for flag in --help -h; do
      status=0
      PATH=$tmp/bin:$PATH LOADTEST_PG_DISK_MIN_FREE_PCT=invalid LOADTEST_CLUSTER_ROOT=$tmp/root \
        "$here/$script" "$flag" >"$tmp/out" 2>"$tmp/err" || status=$?
      ((status == 0)) || help_fail "$script $flag exited $status: $(<"$tmp/err")"
      [ ! -s "$tmp/err" ] || help_fail "$script $flag wrote to stderr: $(<"$tmp/err")"
      [ ! -e "$tmp/kubectl.log" ] && [ ! -e "$tmp/root" ] ||
        help_fail "$script $flag called kubectl or made a run directory before it printed its help"
      head -n 1 "$tmp/out" | grep -qF -- "$script" ||
        help_fail "$script $flag does not open with its usage: $(head -n 1 "$tmp/out")"
      while read -r want; do
        grep -qE -- "(^|[^-A-Za-z0-9])$want([^-A-Za-z0-9]|\$)" "$tmp/out" ||
          help_fail "$script $flag: the help names no $want, which its parser accepts"
      done <<<"$flags"
    done
    printf 'PASS: %s --help and -h print a help that names each flag its parser accepts, before any kubectl call\n' "$script"
  done
  awk '
    /^cmd_[a-z]/ { name = $1; sub(/^cmd_/, "", name); sub(/\(\).*/, "", name); gsub(/_/, "-", name); print name >all }
    name != "" && /^ *parse "/ { if ($0 !~ /^ *parse "([^"]* )?run[ "]/) print name >without; name = "" }
  ' all="$tmp/all" without="$tmp/without" "$here/cluster.sh"
  want=$(sort -u "$tmp/without")
  "$here/cluster.sh" --help >"$tmp/out"
  awk '/^ *--run ID /{ print; on = 1; next } !/^ {12}/{ on = 0 } on' "$tmp/out" | tr -cs 'a-z-' '\n' >"$tmp/words"
  named=$(sort -u "$tmp/all" | comm -12 - <(sort -u "$tmp/words"))
  [ "$named" = "$want" ] ||
    help_fail "cluster.sh --help: the entry of --run names these subcommands: ${named//$'\n'/ }; the ones that do not take it: ${want//$'\n'/ }"
  printf 'PASS: cluster.sh --help names the subcommands that take no --run\n'
)

if [[ $cluster_test_part == render ]]; then
  part_render
  exit
fi

if [[ $cluster_test_part == help ]]; then
  part_help
  exit
fi

if [ ! -v CLUSTER_TEST_MARK ]; then
  export CLUSTER_TEST_MARK=$$.$EPOCHREALTIME
  reexec_bash_opts=()
  [[ $- != *x* ]] || reexec_bash_opts=(-x)
  exec bash "${reexec_bash_opts[@]}" "$0" "$@"
fi

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly cluster=$here/cluster.sh
readonly real_path=$PATH
real_sleep=$(PATH=$real_path command -v sleep)
readonly cleanup_term_seconds=10
tmp=$(mktemp -d "${TMPDIR:-/tmp}/cluster-test.XXXXXX")
readonly part_tmpdir=$tmp/scratch
mkdir -m 700 -- "$part_tmpdir"
export TMPDIR=$part_tmpdir
readonly fake=$tmp/fake bin=$tmp/bin
readonly ns=loadtest-test

own_steps() {
  local pid
  while read -r pid; do
    grep -qzxF -- "FAKE_DIR=$fake" "/proc/$pid/environ" 2>/dev/null || continue
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
  done < <(pgrep -f -- "$cluster step --namespace $ns " | sort -un)
}

part_processes_gone() {
  local action=$1 proc pid cmdline pending=0
  local -a listed=(/proc/[0-9]*/environ) environs=()
  mapfile -d '' -t environs < <(printf '%s\0' "${listed[@]}" | uniq -z)
  grep -lszxF -- "CLUSTER_TEST_MARK=$mark" "${environs[@]}" >"$scan" || true
  while IFS= read -r proc; do
    pid=${proc#/proc/}
    pid=${pid%/environ}
    [[ $pid != "$$" && $pid != "$check_pid" ]] || continue
    ((++pending))
    printf '%s\n' "$pid"
    if [ "$action" = term ]; then
      kill -TERM "$pid" 2>/dev/null || true
    elif [ "$action" = kill ]; then
      cmdline=$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline") || continue
      grep -qszxF -- "CLUSTER_TEST_MARK=$mark" "$proc" || continue
      if kill -KILL "$pid" 2>/dev/null; then
        printf 'cleanup: sent KILL to pid %s after %ss of TERM grace: %s\n' \
          "$pid" "$cleanup_term_seconds" "$cmdline" >&2
      fi
    fi
  done <"$scan"
  ((pending == 0))
}

cleanup() {
  local f pid
  for f in "$tmp"/root*/*/heartbeat.pid "$tmp"/root*/*/sampler.pid; do
    pid=$(cat -- "$f" 2>/dev/null) || continue
    kill -TERM -- "-$pid" 2>/dev/null || true
  done
  while read -r pid _; do
    kill -TERM -- "$pid" 2>/dev/null || true
  done < <(own_steps)
  local mark=$CLUSTER_TEST_MARK scan=$tmp/cleanup-processes check_pid=$BASHPID
  if ! part_processes_gone term >/dev/null; then
    local action=wait now=${EPOCHREALTIME/[.,]/} deadline
    deadline=$((10#$now + cleanup_term_seconds * 1000000))
    until part_processes_gone "$action" >/dev/null; do
      now=${EPOCHREALTIME/[.,]/}
      if ((10#$now >= deadline)); then action=kill; fi
      "$real_sleep" 0.1 || true
    done
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  if [ -f "$tmp/out" ]; then
    printf -- '--- last output:\n' >&2
    cat "$tmp/out" >&2
  fi
  exit 1
}
pass() { printf 'PASS: %s\n' "$*"; }
perm_bits() {
  local m
  m=$(stat -c %a "$1")
  ((${#m} == 4)) && m=${m#?}
  printf '%s' "$m"
}

work=$tmp
note() { printf '%s\n' "$*"; }
# shellcheck source=scripts/e2e/lib/proof-wait.sh
source "$here/../../../../scripts/e2e/lib/proof-wait.sh"
proof_guard_from_env

mkdir -p "$fake" "$bin" "$fake/stepdir"
mkfifo "$fake/sample-hold"

cat >"$bin/kubectl" <<'EOF'
#!/usr/bin/env bash
# The fake kubectl: records each call, flags one without -n <FAKE_NS>, answers from FAKE_DIR.
set -u
printf . >>"$FAKE_DIR/kubectl-count"
printf '%s\n' "$*" >>"$FAKE_DIR/kubectl.log"
verb="" sel="" ctr="" pod="" prev="" has_ns=false seen=false cmd=()
for a in "$@"; do
  if $seen; then
    cmd+=("$a")
  elif [ "$a" = -- ]; then
    seen=true
  else
    [ "$prev" = -n ] && [ "$a" = "$FAKE_NS" ] && has_ns=true
    [ "$prev" = -l ] && sel=$a
    [ "$prev" = -c ] && ctr=$a
    if [ "$verb" = exec ] && [ -z "$pod" ] && [[ $a != -* ]]; then pod=$a; fi
    if [ -z "$verb" ] && [ "$prev" != -n ] && [[ $a != -* ]]; then verb=$a; fi
  fi
  prev=$a
done
$has_ns || printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"
c=${cmd[*]:-}
# JSON fixtures have no NUL bytes. read reaches EOF without dropping trailing newlines.
print_json_file() {
  local json
  {
    IFS= read -r -d '' json || :
    printf '%s' "$json"
  } <"$1"
}
# credential_reader JOB DIR LOG: the job a call that carries the copy's credentials starts here
# (runner_start -c, replay_checksum) in place of loadgen: one line per file of DIR, "JOB FILE MODE
# DIR-MODE CONTENT", appended to LOG -- what the job would read, and how the runner kept it.
# DIR-MODE is the permission bits alone: a setgid, setuid or sticky digit, which a directory made
# under a setgid $TMPDIR inherits (every Legion pod's is), is dropped, so 2700 reads 700 and 2750
# still reads 750.
# shellcheck disable=SC2016 # expanded by the runner's sh
credential_reader='d=$(stat -c %a "$2"); case $d in ????) d=${d#?} ;; esac; for f in "$2"/*; do printf "%s %s %s %s %s\n" "$1" "${f##*/}" "$(stat -c %a "$f")" "$d" "$(cat "$f")"; done >>"$3"'
# flags_name_dir DIR ARG...: every -token-file, -listener-token-file and -pg-file of the job's
# command ARG... names a file in DIR, the directory its start claims, and there is one at least:
# a job whose flags named another directory would open no file at all.
flags_name_dir() {
  local dir=$1 prev="" a n=0
  shift
  for a in "$@"; do
    case $prev in
      -token-file | -listener-token-file | -pg-file)
        ((++n))
        [ "${a%/*}" = "$dir" ] || { echo "fake kubectl exec: the start claims $dir, and its job's $prev names $a" >&2; return 1; }
        ;;
    esac
    prev=$a
  done
  ((n > 0)) || { echo "fake kubectl exec: a start given credentials gives its job no -…-file flag" >&2; return 1; }
}
change_pods() {
  local file
  for file in "$FAKE_DIR/pods.json" "$FAKE_DIR"/pods.role.*.json; do
    jq "$1" "$file" >"$file.$$" && mv -f -- "$file.$$" "$file"
  done
}
case $verb in
  get)
    case "$*" in
      *"get deployment listener -o jsonpath="*ENVOY_DISPATCH_PRINCIPAL*)
        # The listener principal up applied in manifests/listener.yaml.
        awk '$1 == "-" && $2 == "name:" && $3 == "ENVOY_DISPATCH_PRINCIPAL" { getline; print $2; exit }' "$FAKE_DIR/applied.yaml"
        ;;
      *"get deployment dispatch -o json"*)
        jq -n --arg run "${FAKE_DEPLOYMENT_RUN:-$(jq -r .data.run "$FAKE_DIR/lock.json")}" \
          '{metadata: {resourceVersion: "17", labels: {"dispatch-loadtest/run": $run}}, spec: {template: {
            metadata: {labels: {"dispatch-loadtest/run": $run, "dispatch-loadtest/role": "dispatch", "accounting.example/session": "session-1"},
              annotations: {"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}},
            spec: {automountServiceAccountToken: false, enableServiceLinks: false, restartPolicy: "Always", terminationGracePeriodSeconds: 35,
              containers: [
                {name: "envoy-dispatch", image: "example.io/serving@sha256:00", command: ["/usr/local/bin/envoy-dispatch"],
                  env: [{name: "DISPATCH_MIGRATE_STEP", value: "on"}], volumeMounts: [{name: "home", mountPath: "/home/envoy"}],
                  readinessProbe: {periodSeconds: 10}, livenessProbe: {periodSeconds: 10}, startupProbe: {periodSeconds: 10},
                  lifecycle: {preStop: {exec: {command: ["sleep", "5"]}}},
                  resources: {requests: {cpu: "16", memory: "32Gi", "ephemeral-storage": "2Gi"}, limits: {cpu: "16", memory: "32Gi", "ephemeral-storage": "2Gi"}}},
                {name: "pprof", image: "example.io/socat@sha256:00"}],
              volumes: [{name: "home", emptyDir: {}}]}}}}'
        printf . >>"$FAKE_DIR/dispatch-reads"
        if [ "$(wc -c <"$FAKE_DIR/dispatch-reads")" = "${FAKE_DISPATCH_GET_LOSE_LOCK:-}" ]; then
          jq '.data.run = "lt-20261028t080000-beef"' "$FAKE_DIR/lock.json" >"$FAKE_DIR/lock.next"
          mv -- "$FAKE_DIR/lock.next" "$FAKE_DIR/lock.json"
        fi
        ;;
      *"get job migrate -o json"*)
        if [ ! -f "$FAKE_DIR/migrate-job.json" ]; then
          echo 'Error from server (NotFound): jobs.batch "migrate" not found' >&2
          exit 1
        fi
        jq --arg end "${FAKE_MIGRATE_END:-Complete}" '.status.conditions = [{type: $end, status: "True", reason: "BackoffLimitExceeded"}]' "$FAKE_DIR/migrate-job.json"
        ;;
      *"get statefulset nats -o json"*)
        jq -n --arg run "${FAKE_STATEFULSET_RUN:-$(jq -r .data.run "$FAKE_DIR/lock.json")}" \
          '{metadata: {resourceVersion: "23", labels: {"dispatch-loadtest/run": $run}}}'
        ;;
      *"configmap dispatch-loadtest-lock"*)
        [ ! -f "$FAKE_DIR/lock.json" ] || print_json_file "$FAKE_DIR/lock.json"
        ;;
      *" --watch "*)
        removed=$(wc -l <"$FAKE_DIR/pod-removals")
        jq -c '.items[] | {type: "ADDED", object: .}' "$FAKE_DIR/pods.role.dispatch.json"
        exec tail -n "+$((removed + 1))" -f "$FAKE_DIR/pod-removals"
        ;;
      *"-o json"*)
        file=$FAKE_DIR/pods.json
        if [[ $sel =~ dispatch-loadtest/role=([a-z-]+) ]]; then
          file=$FAKE_DIR/pods.role.${BASH_REMATCH[1]}.json
          [ -f "$file" ] || file=$FAKE_DIR/pods-empty.json
        fi
        print_json_file "$file"
        ;;
      *"-o name"*role=nats | *role=nats*"-o name"*)
        if [ -f "$FAKE_DIR/nats-lingers" ]; then
          rm -f -- "$FAKE_DIR/nats-lingers"
          echo pod/nats-2
        else
          jq -r '.items[] | select(.metadata.deletionTimestamp == null) | "pod/\(.metadata.name)"' "$FAKE_DIR/pods.role.nats.json"
        fi
        ;;
      # The drive's pod while its Job lasts (the fake create below writes it, its delete removes it).
      # The migrate Job's pod stays once the Job has ended, under the role that its template gives it.
      *"-o name"*)
        [[ $sel != *dispatch-loadtest/role=drive ]] || [ ! -f "$FAKE_DIR/pods.role.drive.json" ] || echo pod/drive-x7k2p
        [ ! -f "$FAKE_DIR/migrate-job.json" ] ||
          jq -r --arg sel "$sel" '.spec.template.metadata.labels["dispatch-loadtest/role"] as $role
            | select($sel | endswith("dispatch-loadtest/role=\($role)")) | "pod/migrate-4h8zt"' "$FAKE_DIR/migrate-job.json"
        ;;
      *jsonpath*) printf 'runner\trunner: requests {"cpu":"8"}, limits {"cpu":"8"}\n' ;;
      *) echo "No resources found in $FAKE_NS namespace." >&2 ;;
    esac
    ;;
  create)
    input=$(cat)
    if grep -q dispatch-loadtest-lock <<<"$input"; then
      if [ -f "$FAKE_DIR/lock.json" ]; then
        echo 'Error from server (AlreadyExists): configmaps "dispatch-loadtest-lock" already exists' >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$FAKE_DIR/lock.json"
    elif jq -e '.kind == "Job" and .metadata.name == "migrate"' <<<"$input" >/dev/null 2>&1; then
      if [ -f "$FAKE_DIR/migrate-job.json" ]; then
        echo 'Error from server (AlreadyExists): jobs.batch "migrate" already exists' >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$FAKE_DIR/migrate-job.json"
    elif grep -q '^kind: Job$' <<<"$input"; then
      # The drive's Job (manifests/drive.yaml): kept in created.yaml, and its one pod, drive-x7k2p,
      # running until the Job is deleted. AlreadyExists when a previous drive Job was left behind.
      # drive-job.log holds "create LINE": the call's line in kubectl.log.
      if [ -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo 'Error from server (AlreadyExists): jobs.batch "drive" already exists' >&2
        exit 1
      fi
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      jq -n '{items: [{metadata: {name: "drive-x7k2p", labels: {"dispatch-loadtest/role": "drive"}},
        spec: {nodeName: "node-2", containers: [{name: "drive", image: "example.io/x@sha256:00", resources: {}}]},
        status: {phase: "Running", containerStatuses: [{name: "drive", restartCount: 0, lastState: {}}]}}]}' >"$FAKE_DIR/pods.role.drive.json"
      printf 'create %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/drive-job.log"
    else
      # Every other create is the runner pod's (apply_manifest runner.yaml create -f -), kept as
      # an apply's render is kept in applied.yaml.
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
    fi
    ;;
  apply)
    input=$(cat)
    printf '%s\n' "$input" >>"$FAKE_DIR/applied.yaml"
    printf -- '---\n' >>"$FAKE_DIR/applied.yaml"
    ;;
  delete)
    # The drive's Job, by the run's and the role's labels: its pod goes with it, and drive-job.log
    # holds "delete LINE" as it holds the create.
    if [[ $sel == *,dispatch-loadtest/role=drive ]]; then
      rm -f "$FAKE_DIR/pods.role.drive.json"
      printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/drive-job.log"
      exit 0
    fi
    rm -f "$FAKE_DIR/migrate-job.json"
    [[ $sel != *,dispatch-loadtest/role=migrate ]] || exit 0
    run=${sel#dispatch-loadtest/run=}
    if [ -f "$FAKE_DIR/lock.json" ] && [ "$(jq -r .data.run "$FAKE_DIR/lock.json")" = "$run" ]; then
      rm -f "$FAKE_DIR/lock.json"
    fi
    ;;
  exec)
    # FAKE_RUNNER_EXEC_FAIL=FILE: once FILE exists, every exec into the runner pod fails the way
    # kubectl answers an exec into a pod that has gone -- the reads of a job's .rc and .log and
    # the kill by its recorded pid alike, so nothing of that pod can be read or killed any more.
    if [ -n "${FAKE_RUNNER_EXEC_FAIL:-}" ] && [ -f "$FAKE_RUNNER_EXEC_FAIL" ] && [[ " $* " == *" exec runner "* ]]; then
      echo 'error: cannot exec into a container in a completed pod; current phase is Failed' >&2
      exit 1
    fi
    # The drive's pod, drive-x7k2p: its sampling stream gives one block of the drive's container
    # (memory.max 8Gi) and then stays open; every other exec runs here as it would there, with each
    # /work of its arguments mapped to FAKE_DIR/drive/work, which the fake cp fills. So the start
    # runs cluster.sh's own script on its standard input, and the job it starts is the run's fake
    # loadgen open-docs, whose pid, log and exit status files are the ones cluster.sh then reads and
    # signals.
    drive_re=' exec (-i )?(drive-[a-z0-9]+) -c '
    if [[ " $* " =~ $drive_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      case $c in
        "cat /work/out/"*)
          if [ "${cmd[1]##*/}" = "${FAKE_DRIVE_COPY_FAIL:-}" ]; then
            echo 'error: evidence read refused' >&2
            exit 1
          fi
          ;;
        "sh -c while :; do"*)
          printf 'usage_usec 2000000\nthrottled_usec 0\ncpu_max 400000 100000\nmemory_current 1073741824\ninactive_file 4096\nmemory_max 8589934592\nend\n'
          while [ -d "$FAKE_DIR" ]; do
            read -r -t 1 || :
          done <>"$FAKE_DIR/sample-hold"
          exit 0
          ;;
      esac
      mkdir -p "$FAKE_DIR/drive/work"
      "${cmd[@]//\/work/$FAKE_DIR/drive/work}"
      exit $?
    fi
    case $c in
      "sh -c while :; do"*)
        # Keep the idle exec stream open on a read/write FIFO without a child.
        # sample_role_once sends TERM to this PID when parse_samples stops reading.
        while [ -d "$FAKE_DIR" ]; do
          read -r -t 1 || :
        done <>"$FAKE_DIR/sample-hold"
        ;;
      # A runner job's start (runner_start). One started with the copy's credentials (-c) runs the
      # runner's own script here, on the fake runner's /work with this call's standard input, so
      # the script itself writes the credentials and its job's EXIT trap removes them; the job it
      # starts is credential_reader, in place of the loadgen command the start line names.
      # FAKE_RUNNER_EXEC_FAIL_AT_START: the pod goes away once the job runs in it, so the start is
      # the last exec of the runner that answers, and a step has nothing left but its wait.
      "sh -c name="*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/runner-starts"
        if [[ ${cmd[2]} == *'read -r v'* ]]; then
          mkdir -p "$FAKE_DIR/runner/work"
          # The directory the start claims is in its script (runner_start -c DIR), and it is the
          # one the job's -…-file flags name.
          [[ ${cmd[2]} =~ secrets=\'(/work/secrets/[A-Za-z0-9._-]+)\' ]] || { echo "fake kubectl exec: a start given credentials names no directory: $c" >&2; exit 1; }
          claimed=${BASH_REMATCH[1]}
          flags_name_dir "$claimed" "${cmd[@]:5}" || exit 1
          sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "${cmd[4]}" \
            sh -c "$credential_reader" sh "${cmd[4]}" "$FAKE_DIR/runner$claimed" "$FAKE_DIR/runner-credentials" || exit $?
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_START:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        ;;
      # replay_checksum: the runner's own script too, with credential_reader and then the checksum
      # line standing in for loadgen replay-checksum.
      'sh -c secrets=$1; '*)
        if [ "${cmd[5]:-} ${cmd[6]:-}" != "/work/loadgen replay-checksum" ]; then
          echo "fake kubectl exec: unexpected command given the copy's credentials: $c" >&2
          exit 1
        fi
        flags_name_dir "${cmd[4]}" "${cmd[@]:5}" || exit 1
        mkdir -p "$FAKE_DIR/runner/work"
        sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "$FAKE_DIR/runner${cmd[4]}" \
          sh -c "$credential_reader"' && echo "{\"issues\": 1047, \"md5\": \"fakemd5\"}"' \
          sh replay-checksum "$FAKE_DIR/runner${cmd[4]}" "$FAKE_DIR/runner-credentials"
        exit $?
        ;;
      # The job a stop names (runner_stop, runner_wait's bound, typing_stop) and, in a file of
      # its own so that every exact check of runner-stops keeps reading one job name per line,
      # the job a SIGKILL names (runner_wait past its grace).
      # FAKE_RUNNER_EXEC_FAIL_AT_STOP: the pod goes away with that signal, so the stop is the
      # last exec of the runner that answers (the TERM left this pod, and nothing after it does).
      # FAKE_RUNNER_EXEC_FAIL_AT_KILL: the same at the SIGKILL alone -- the TERM is answered and
      # the job ignores it (FAKE_RC_UNTIL_KILL), the SIGKILL reaches the job, and no exec of the
      # runner answers after it, so the exit status that SIGKILL makes the job record is one no
      # read can ever bring back.
      "sh -c pid="*)
        printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-stops"
        if [[ ${cmd[2]} == *"kill -KILL"* ]]; then
          printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-kills"
          [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_KILL:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_STOP:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        ;;
      # replay-prepare: the dump streamed into the Postgres pod, its sha256 there, the restore.
      'sh -c cat >"$1" sh '*) cat >"$FAKE_DIR/pod-dump" ;;
      "sha256sum "*) sha256sum "$FAKE_DIR/pod-dump" ;;
      pg_restore*) ;;
      "rm -f /var/lib/postgresql/copy/replay-seed.dump") ;;
      # runner_has: the runner's file (FAKE_DIR/runner, which cp fills) when it passes the test.
      'sh -c test "$1" "$2" && sha256sum "$2" sh '*)
        f=$FAKE_DIR/runner${cmd[5]}
        test "${cmd[4]}" "$f" && sha256sum "$f" || exit 1
        ;;
      # A step's directory and copy-meta file, removed from the runner once copied back.
      "rm -rf /work/steps/"*) ;;
      # Browser typing: the step's document list removed from the runner when typing stops. No
      # call writes a credential of the copy there, so a token write would reach the catch-all
      # below and fail the call.
      "rm -f /work/typing/"*) ;;
      # A replay step: the runner's directories, the bundle copied in and verified there.
      "sh -c rm -rf /work/bundle"*) ;;
      "tar -C /work -xf -") cat >/dev/null ;;
      "/work/loadgen replay-verify-bundle "*) echo '{"files": 28}' ;;
      # The listener's 400 answer names the role no claim can name; identity-probes records the
      # container the call names.
      'sh -c printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" |'*)
        printf '%s\n' "$ctr" >>"$FAKE_DIR/identity-probes"
        printf '%s\n%s' '{"error":"role \"-identity-probe\" is no role a claim can name","expected":["role"]}' 400
        ;;
      *"/metrics")
        [ "${FAKE_AWARENESS_READ_FAIL:-}" != 1 ] || exit 1
        read_count=0
        [ ! -f "$FAKE_DIR/awareness-$pod" ] || read -r read_count <"$FAKE_DIR/awareness-$pod"
        read_count=$((read_count + 1))
        printf '%s\n' "$read_count" >"$FAKE_DIR/awareness-$pod"
        count=$((read_count * 37))
        printf 'envoy_dispatch_room_sync_sends_total{channel="dispatch_doc_awareness"} %s\n' "$count"
        ;;
      *"/healthz")
        printf '%s\n' "$pod" >>"$FAKE_DIR/healthz.log"
        if [ "$pod" = "${FAKE_LATE_POD:-}" ] && [ "$(grep -cxF -- "$pod" "$FAKE_DIR/healthz.log")" = 1 ]; then
          echo '{"ok":true,"nats":false,"schema_version":20261101182501}'
          exit 0
        fi
        echo '{"ok":true,"nats":true,"schema_version":20261101182501}'
        # FAKE_QUIET: two good reads of an idle Dispatch, 40 s apart, after any quiet check's start.
        if [ -n "${FAKE_QUIET:-}" ] && [ -f "$FAKE_DIR/lock.json" ]; then
          for at in 2099-01-01T00:00:00.000000Z 2099-01-01T00:00:40.000000Z; do
            printf '{"at":"%s","role":"dispatch","pod":"dispatch-5d9c","container":"envoy-dispatch","usage_usec":5000000,"throttled_usec":0,"cpu_max":"1600000 100000","memory_current":1048576,"inactive_file":0,"memory_max":"34359738368","error":""}\n' \
              "$at" >>"$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$FAKE_DIR/lock.json")/cgroup.jsonl"
          done
        fi
        ;;
      'sh -c seconds=$1; '*)
        PATH="$FAKE_DIR/pod-bin:$PATH" "${cmd[@]}"
        exit $?
        ;;
      *"from doc_room_state where owner is not null"*)
        echo '[{"doc":"doc-0-0","at":"2026-10-28T10:00:01.000001Z","owner":"owner-a","fence":4}]'
        : >"$FAKE_DIR/owners-read"
        [ ! -f "$FAKE_DIR/listens" ] || [ -f "$FAKE_DIR/count-ended" ] || : >"$FAKE_DIR/owners-read-in-count"
        ;;
      *"select dealloc from pg_stat_statements_info"*) echo "${FAKE_DEALLOC:-0}" ;;
      *"from pg_stat_statements"*)
        echo '[{"database":"dispatch","calls":9,"query":"select pg_notify($1, $2)"},{"database":"dispatch","calls":4,"query":"select count(*) from pg_stat_activity"},{"database":"dispatch","calls":7,"query":"select min(backend_xmin) from pg_stat_activity"}]'
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream info "*" --json") echo '{"config":{"num_replicas":3}}' ;;
      # The fixture's marker stream is listed while the fake fixturebuckets has made it and no stream
      # rm has removed it since.
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream ls --names")
        echo ENVOY_NOTIFICATIONS
        [ ! -f "$FAKE_DIR/fixture-marker" ] || echo ENVOY_TEST_FIXTURE
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream rm ENVOY_TEST_FIXTURE -f") rm -f "$FAKE_DIR/fixture-marker" ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 kv ls --names") echo interests ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 "*) ;;
      # A restored seed with no older id map to move.
      *"to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null"*) echo f
        ;;
      *"public.loadtest_replay_ids"*) cat "$FAKE_DIR/replay-ids" ;;
      *"datname = 'dispatch_seed'"*) if [ -f "$FAKE_DIR/seeded" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_seed"*) : >"$FAKE_DIR/seeded" ;;
      *"datname = 'dispatch_replay'"*) if [ -f "$FAKE_DIR/replay-template" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_replay"*) : >"$FAKE_DIR/replay-template" ;;
      *"drop database if exists dispatch_replay"*) rm -f "$FAKE_DIR/replay-template" ;;
      *"to_regclass('pg_catalog.pg_stat_checkpointer')"*) echo f ;;
      *pg_stat_bgwriter*) echo '{"at": "2026-10-28T12:00:00+00:00", "bgwriter": {"buffers_clean": 0, "maxwritten_clean": 0}}' ;;
      *"select version()"*) echo 'PostgreSQL 18.6 (fake)' ;;
      *"show all"*) echo 'max_connections|800|Sets the maximum number of concurrent connections.' ;;
      *"select coalesce(json_agg(version order by version)"*) echo '[121,20261101182501]' ;;
      *"max(version)"*) echo 20261101182501 ;;
      # The seed's counts: every key of common.sh's SEED_COUNTS_SQL (FAKE_DIR/seed-counts.sql) is
      # answered only for exactly that query, so a cluster.sh that counts less than stack.sh does
      # writes a seed.meta.json that lacks those counts; any other json_build_object read gets the
      # short object.
      *json_build_object*)
        if [ "${cmd[-1]}" = "$(<"$FAKE_DIR/seed-counts.sql")" ]; then
          echo '{"projects": 4, "issues": 1000, "comments": 2000, "artifacts": 300, "artifact_versions": 900, "ref_targets": 20, "ref_target_versions": 60, "ref_sources": 5, "artifact_refs": 40, "events": 8000}'
        else
          echo '{"projects": 4, "issues": 1000}'
        fi
        ;;
      # Dispatch's migrations give its role a 30 s statement_timeout, which a vacuum of a whole seed passes.
      psql*"vacuum analyze" | psql*loadtest_event_commits*)
        if [[ $c != *" -c set statement_timeout = 0 -c "* ]]; then
          echo 'ERROR:  canceling statement due to statement timeout' >&2
          exit 1
        fi
        ;;
      psql*) ;;
      *cpuinfo*) printf 'model name\t: Fake CPU @ 2.00GHz\n' ;;
      # Dispatch's container keeps its 16-core limit; Postgres's reads FAKE_DIR/cpu.max.
      "cat /sys/fs/cgroup/cpu.max") if [ "$ctr" = envoy-dispatch ]; then echo '1600000 100000'; else cat "$FAKE_DIR/cpu.max"; fi ;;
      # The Postgres data volume (pg_disk). FAKE_PG_DF_SEQ names a file of `size used avail`
      # lines, one per read, the last repeated; with none, a 100Gi volume a tenth used.
      # FAKE_PG_DF_DELAY=S: this read takes a while -- it leaves FAKE_DIR/pg-df-started behind
      # and answers once the test has written FAKE_DIR/pg-df-go, or S seconds have passed. It
      # waits in 0.05 s naps, which the fake sleep hands to the real one whatever
      # FAKE_FAST_SLEEP shortens, so a signal sent once the marker is there lands while the
      # caller is inside this exec, with every other sleep of its loop still fast.
      "df -B1 --output=size,used,avail /var/lib/postgresql/copy")
        if [ -n "${FAKE_PG_DF_DELAY:-}" ]; then
          : >"$FAKE_DIR/pg-df-started"
          df_until=$((EPOCHSECONDS + FAKE_PG_DF_DELAY))
          until [ -f "$FAKE_DIR/pg-df-go" ] || ((EPOCHSECONDS >= df_until)); do sleep 0.05; done
        fi
        df_line='107374182400 10737418240 96636764160'
        if [ -n "${FAKE_PG_DF_SEQ:-}" ] && [ -s "$FAKE_PG_DF_SEQ" ]; then
          df_line=$(head -n1 "$FAKE_PG_DF_SEQ")
          [ "$(wc -l <"$FAKE_PG_DF_SEQ")" -le 1 ] || sed -i 1d "$FAKE_PG_DF_SEQ"
        fi
        printf '%s %s %s\n%s\n' 1B-blocks Used Avail "$df_line"
        ;;
      # browsertype's exit status (FAKE_TYPING_RC, default 0) and its peer lines: with exit 1, a
      # third peer that failed to connect.
      "cat /work/logs/typing-"*.rc) echo "${FAKE_TYPING_RC:-0}" ;;
      "cat /work/logs/typing-"*.log)
        printf 'artifact=a peer=0 sent=40 skipped=1 errors=0 error=""\nartifact=a peer=1 sent=38 skipped=0 errors=0 error=""\n'
        [ "${FAKE_TYPING_RC:-0}" = 0 ] || printf 'artifact=b peer=0 sent=0 skipped=0 errors=1 error="websocket: bad handshake"\n'
        ;;
      "cat /work/logs/"*.rc)
        # FAKE_RC_UNTIL_STOP: the job has no exit status until something stops it (the disk
        # watcher), as a job that still runs has none. At most 200 reads, so a watcher that never
        # fires fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_STOP:-}" ] && [ ! -s "$FAKE_DIR/runner-stops" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-polls" ] || polls=$(cat "$FAKE_DIR/rc-polls")
          if [ "$polls" -lt 200 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        # FAKE_RC_UNTIL_KILL: the job ignores the SIGTERM, so it records no exit status until a
        # SIGKILL reaches it (runner-kills), which is what the runner's sh wrapper does. The
        # wait polls the file on while the grace it gives the TERM runs out, so the cap here is
        # 2000 reads, again so that a wait that never kills fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_KILL:-}" ] && [ ! -s "$FAKE_DIR/runner-kills" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-kill-polls" ] || polls=$(cat "$FAKE_DIR/rc-kill-polls")
          if [ "$polls" -lt 2000 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-kill-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        echo 0
        ;;
      "cat /work/logs/"*) echo 'fake runner log' ;;
      "cat /work/seed.json") echo '{"projects": ["LGA"]}' ;;
      "tar -C /work/steps/"*)
        # Each step's meta.json starts now, so the steps' start order is the order they ran.
        jq --arg start "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" '.start = $start' "$FAKE_DIR/stepdir/meta.json" >"$FAKE_DIR/meta.tmp"
        mv "$FAKE_DIR/meta.tmp" "$FAKE_DIR/stepdir/meta.json"
        # The copy-back streams everything but heap.txt, compressed; heap.txt comes separately.
        tar -C "$FAKE_DIR/stepdir" --exclude=./heap.txt -czf - .
        ;;
      "sh -c if test -f "*)
        if [ -f "$FAKE_DIR/stepdir/heap.txt" ]; then echo yes; else echo no; fi
        ;;
      "gzip -1 -c /work/steps/"*)
        gzip -1 -c "$FAKE_DIR/stepdir/heap.txt"
        ;;
      chmod* | mkdir*) ;;
      # The stored-order check: the runner's own script, on the fake runner's /work (where cp put
      # the fake envoy-dispatch), with this call's standard input and its exit status.
      "sh -c IFS= read -r DATABASE_URL;"*)
        sh -c "${cmd[2]//\/work\//$FAKE_DIR/runner/work/}" "${cmd[@]:3}"
        exit $?
        ;;
      *)
        echo "fake kubectl exec: unexpected command: $c" >&2
        exit 1
        ;;
    esac
    ;;
  logs) echo 'fake log line' ;;
  # A port-forward: the lines kubectl prints once it listens, on the port this fake always takes,
  # and then held until it is killed, as kubectl holds one.
  port-forward)
    printf 'Forwarding from 127.0.0.1:14222 -> 4222\nForwarding from [::1]:14222 -> 4222\n'
    exec tail -f /dev/null
    ;;
  cp)
    # A copy into the runner lands under FAKE_DIR/runner, where runner_has reads it, and one into
    # the drive's pod under FAKE_DIR/drive, where that pod's execs run.
    case $5 in
      drive-*:*) dst=$FAKE_DIR/drive${5#*:} ;;
      *) dst=$FAKE_DIR/runner${5#runner:} ;;
    esac
    mkdir -p "${dst%/*}" && cp "$4" "$dst"
    ;;
  rollout)
    if [[ $* == *"rollout status deployment/dispatch"* ]] && [ -n "${FAKE_ROLLOUT_LOSE_LOCK:-}" ]; then
      jq '.data.run = "lt-20261028t080000-beef"' "$FAKE_DIR/lock.json" >"$FAKE_DIR/lock.next"
      mv -- "$FAKE_DIR/lock.next" "$FAKE_DIR/lock.json"
    fi
    if [[ $* == *"rollout status deployment/dispatch"* ]] && [ -n "${FAKE_ROLLOUT_GATE:-}" ]; then
      : >"$FAKE_DIR/rollout-started"
      until [ -e "$FAKE_ROLLOUT_GATE" ]; do sleep 0.05; done
    fi
    ;;
  scale) ;;
  patch)
    if [[ $* == *" patch statefulset nats "* ]]; then
      case $(jq -r '"\(.metadata.resourceVersion) \(.spec.replicas)"' <<<"${*: -1}") in
        "23 0")
          : >"$FAKE_DIR/nats-lingers"
          change_pods '(.items[] | select(.metadata.labels["dispatch-loadtest/role"] == "nats") | .metadata.deletionTimestamp) = "2026-10-28T10:00:00Z"'
          ;;
        "23 3")
          change_pods 'del(.items[].metadata.deletionTimestamp)
            | (.items[] | select(.metadata.labels["dispatch-loadtest/role"] == "listener") | .status.containerStatuses[0])
              |= (.restartCount += 1 | .lastState = {terminated: {reason: "Error"}})'
          : >"$FAKE_DIR/nats-back"
          ;;
        *)
          echo "fake kubectl: unexpected patch of statefulset nats: ${*: -1}" >&2
          exit 1
          ;;
      esac
    fi
    if [[ $* == *" patch deployment dispatch "* ]]; then
      if [ -n "${FAKE_DISPATCH_PATCH_FAIL:-}" ]; then
        echo 'Error from server (Forbidden): deployment patch refused' >&2
        exit 1
      fi
      if [ -n "${FAKE_DISPATCH_RESOURCE_CONFLICT:-}" ] &&
        jq -e '.metadata.resourceVersion == "17"' <<<"${*: -1}" >/dev/null; then
        echo 'Error from server (Conflict): the object has been modified' >&2
        exit 1
      fi
      if [ -n "${FAKE_DISPATCH_PATCH_LOSE_LOCK:-}" ]; then
        jq '.data.run = "lt-20261028t080000-beef"' "$FAKE_DIR/lock.json" >"$FAKE_DIR/lock.next"
        mv -- "$FAKE_DIR/lock.next" "$FAKE_DIR/lock.json"
      fi
      printf '%s\n' "${*: -1}" >>"$FAKE_DIR/dispatch-patches"
      if [ -n "${FAKE_DISPATCH_PATCH_GATE:-}" ]; then
        : >"$FAKE_DIR/dispatch-patch-started"
        until [ -e "$FAKE_DISPATCH_PATCH_GATE" ]; do sleep 0.05; done
      fi
      if [[ ${*: -1} == *'"image"'* ]]; then
        jq -c --arg crash "${FAKE_ROLL_CRASH:-}" --arg lost "${FAKE_WATCH_LOST:-}" '.items[] | select(.metadata.name != $lost)
          | (select(.metadata.name == $crash) | .status.containerStatuses[0]) |= (.restartCount += 1 | .lastState = {terminated: {reason: "Error"}})
          | .metadata += {deletionTimestamp: "2026-10-28T10:00:35Z", deletionGracePeriodSeconds: 35}
          | .status.containerStatuses |= map(.state = {terminated: {exitCode: (if .name == "pprof" then 143 else 0 end), finishedAt: "2026-10-28T10:00:06Z"}})
          | {type: "DELETED", object: .}' "$FAKE_DIR/pods.role.dispatch.json" >>"$FAKE_DIR/pod-removals"
        change_pods '(.items[].metadata.name) |= ({"dispatch-5d9c": "dispatch-8r4b", "dispatch-7k2q": "dispatch-9m4x",
          "dispatch-8r4b": "dispatch-2c6t", "dispatch-9m4x": "dispatch-4w8z"}[.] // .)'
      fi
    fi
    ;;
  wait) ;;
  *)
    echo "fake kubectl: unexpected call: $*" >&2
    exit 1
    ;;
esac
exit 0
EOF

cat >"$bin/gh" <<'EOF'
#!/usr/bin/env bash
# The fake gh: the production repository's two files.
printf '%s\n' "$*" >>"$FAKE_DIR/gh.log"
case $* in
  *contents/dispatch/database.go*) printf 'const (\n\tdatabaseVersion = "POSTGRES_18"\n)\n' ;;
  *contents/dispatch/Pulumi.prod.yaml*) printf 'config:\n  example:listenerImage: ghcr.io/cybermonklabs/legion/envoy@sha256:%064d\n' 1 ;;
  *)
    echo "fake gh: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/curl" <<'EOF'
#!/usr/bin/env bash
# The fake curl: a registry manifest read answers 200 with a digest; a token read answers a token;
# a Dispatch artifact list by slug answers the slug's artifact beside another; a version download
# of that artifact (-o OUT) writes FAKE_DIR/parts/<slug>; each reads the bearer header from its
# standard input; the metadata server's project id answers example-project
# to a read that sends Metadata-Flavor: Google.
url=${*: -1}
case $url in
  */token\?*) echo '{"token": "anonymous"}' ;;
  */api/v2/issues/*/artifacts\?slug=*)
    cat >/dev/null
    slug=${url##*slug=}
    [ -f "$FAKE_DIR/parts/$slug" ] || exit 22
    printf '{"items":[{"id":"id-of-other","slug":"other"},{"id":"id-of-%s","slug":"%s"}],"total":2,"limit":50,"offset":0}\n' "$slug" "$slug"
    ;;
  */api/v2/artifacts/id-of-*/versions/*)
    cat >/dev/null
    out="" prev=""
    for a in "$@"; do
      [ "$prev" = -o ] && out=$a
      prev=$a
    done
    slug=${url#*/artifacts/id-of-}
    cp "$FAKE_DIR/parts/${slug%%/versions/*}" "$out" || exit 22
    ;;
  */manifests/*)
    ref=${url##*/manifests/}
    if [ "$ref" = "${FAKE_UNPUBLISHED_COMMIT:-}" ]; then
      printf 'HTTP/2 404 \r\n\r\n'
      exit 0
    fi
    if [[ $ref == sha256:* ]]; then
      printf 'HTTP/2 200 \r\ndocker-content-digest: %s\r\n\r\n' "$ref"
    else
      printf 'HTTP/2 200 \r\ndocker-content-digest: sha256:%s\r\n\r\n' "$(printf '%s' "$url" | sha256sum | cut -c1-64)"
    fi
    ;;
  http://metadata.google.internal/computeMetadata/v1/project/project-id)
    [[ " $* " == *" -H Metadata-Flavor: Google "* ]] || {
      echo "fake curl: a metadata server read without Metadata-Flavor: Google: $*" >&2
      exit 22
    }
    echo example-project
    ;;
  *)
    echo "fake curl: unexpected call: $*" >&2
    exit 22
    ;;
esac
EOF

cat >"$bin/go" <<'EOF'
#!/usr/bin/env bash
# The fake go: `go build -o PATH ./loadtest` writes a fake loadgen to PATH, `go build ... -o PATH
# ./cmd/dispatch`, in a directory that holds cmd/dispatch/storedorder.go, a fake envoy-dispatch,
# with GOWORK and CGO_ENABLED recorded in FAKE_DIR/go-dispatch.log, and
# `go build ... -o PATH ./loadtest/browsertype`, in a directory that holds loadtest/browsertype, a
# fake browsertype, recorded so in FAKE_DIR/go-browsertype.log.
out=""
prev=""
for a in "$@"; do
  [ "$prev" = -o ] && out=$a
  prev=$a
done
[ "${1:-}" = build ] && [ -n "$out" ] || {
  echo "fake go: unexpected call: $*" >&2
  exit 1
}
if [ "${*: -1}" = ./loadtest/browsertype ]; then
  [ -d loadtest/browsertype ] || {
    echo "fake go: $PWD holds no loadtest/browsertype" >&2
    exit 1
  }
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-browsertype.log"
  # Its -help lists -protect and -person; FAKE_BT_NO_PERSON=1 builds one without -person.
  if [ -n "${FAKE_BT_NO_PERSON:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  else
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; echo "  -person string"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  fi
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./internal/testnats/cmd/fixturebuckets ]; then
  cat >"$out" <<'FIXTUREBUCKETS'
#!/usr/bin/env bash
# The fake fixturebuckets: as the real one, it leaves a server that holds the fixture's marker
# stream (FAKE_DIR/fixture-marker, which the fake nats-box lists and removes) as it is, and on any
# other makes the buckets and the marker.
[ -f "$FAKE_DIR/fixture-marker" ] || : >"$FAKE_DIR/fixture-marker"
FIXTUREBUCKETS
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./cmd/dispatch ]; then
  [ -f cmd/dispatch/storedorder.go ] || {
    echo "fake go: $PWD holds no cmd/dispatch/storedorder.go" >&2
    exit 1
  }
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-dispatch.log"
  cat >"$out" <<'DISPATCH'
#!/usr/bin/env bash
# The fake envoy-dispatch: stored-order records its arguments and DATABASE_URL, then answers as
# FAKE_STORED_ORDER says: clean (the default) or nosummary.
printf 'args %s\nDATABASE_URL %s\n' "$*" "${DATABASE_URL:-}" >>"$FAKE_DIR/stored-order.log"
case ${FAKE_STORED_ORDER:-clean} in
  clean)
    echo 'stored-order: 11111111-1111-4111-8111-111111111111 base=4 updates_checked=9 updates_skipped=3 versions_checked=2 versions_skipped=1 mismatches=0'
    echo 'stored-order: 22222222-2222-4222-8222-222222222222 base=0 updates_checked=5 updates_skipped=0 versions_checked=1 versions_skipped=0 mismatches=0'
    echo 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0'
    ;;
  nosummary)
    echo 'stored-order: open database: failed to connect: connection refused' >&2
    exit 1
    ;;
esac
DISPATCH
  chmod +x "$out"
  exit 0
fi
cat >"$out" <<'LOADGEN'
#!/usr/bin/env bash
# up's check of what loadgen takes (loadgen_mints): oidc-mint -h prints its usage without adding a
# subcommand to loadgen.log.
if [ "$*" = "oidc-mint -h" ]; then
  echo 'usage: loadgen oidc-mint -issuer <url> -audience <aud> -lifetime <duration> -sub <subject>=<file> [-sub <subject>=<file>]...' >&2
  exit 0
fi
printf '%s\n' "$*" >>"$FAKE_DIR/loadgen.log"
if [ "${FAKE_LOADGEN_FAIL:-}" = "$1" ]; then
  echo "fake loadgen: $1 failed" >&2
  exit 1
fi
out="" prev=""
for a in "$@"; do
  [ "$prev" = -out ] && out=$a
  prev=$a
done
case $1 in
  # The fake plan-docs: the seed's spec documents, each with the planned versions
  # FAKE_PLAN_VERSIONS names (whitespace-separated, in the seed's order; 100 for the rest), most
  # versions first, the first -top of them; with -json the objects, else one artifact id per line.
  plan-docs)
    seed="" top=20 json=false prev=""
    for a in "$@"; do
      case $prev in
        -seed) seed=$a ;;
        -top) top=$a ;;
      esac
      [ "$a" != -json ] || json=true
      prev=$a
    done
    jq -r --argjson top "$top" --argjson json "$json" --arg counts "${FAKE_PLAN_VERSIONS:-}" '
      ($counts | split(" ") | map(select(. != "") | tonumber)) as $c
      | [.issues[] | .artifact_id] | to_entries
      | map(($c[.key] // 100) as $v | {artifact: .value, edits: ($v - ($v / 3 | floor)), uploads: ($v / 3 | floor), versions: $v})
      | sort_by(-.versions, .artifact) | .[:$top]
      | if $json then tojson else map(.artifact) | .[] end' "$seed"
    ;;
  series-sessions) echo 400 ;;
  replay-unpack)
    # The bundle: its meta, and FAKE_DIR/bundle-fixture's files (state.json, window.jsonl) when the
    # test wrote them.
    mkdir -p "$out"
    echo '{"project": "FAKE"}' >"$out/bundle.meta.json"
    [ ! -d "$FAKE_DIR/bundle-fixture" ] || cp "$FAKE_DIR/bundle-fixture"/* "$out/"
    ;;
  replay-verify-bundle) echo '{"bundle_meta_sha256": "feed", "files": 1}' ;;
  tables) [ -z "$out" ] || echo '# Load test tables' >"$out" ;;
  curves)
    mkdir -p "$out"
    echo '# Scaling curves' >"$out/CURVES.md"
    echo '# Knees' >"$out/KNEES.md"
    : >"$out/refine.txt"
    ;;
  codepaths) echo '# Code paths' >"$out/CODEPATHS.md" ;;
  # The fake oidc-mint: for each -sub <subject>=<file>, a token of the shape loadgen's own writes
  # (three dot-joined segments), or FAKE_MINT_TOKEN's, written to that file by printf, a builtin, so
  # the token is in no argument the jq stand-in could record in part path. It then prints the
  # key id and point (43 base64url characters each).
  oidc-mint)
    prev=""
    for a in "$@"; do
      [ "$prev" != -sub ] || printf '%s' "${FAKE_MINT_TOKEN-fake-jose-header.fake-mint-claims.fake-mint-signature}" >"${a#*=}"
      prev=$a
    done
    printf '{"kid":"%s","x":"%s","y":"%s"}\n' "$(printf 'K%.0s' {1..43})" "$(printf 'X%.0s' {1..43})" "$(printf 'Y%.0s' {1..43})"
    ;;
  open-docs)
    if [ "${2:-}" = -recount ]; then
      [ "${FAKE_RECOUNT_FAIL:-}" != 1 ] || exit 1
      exit 0
    fi
    mix="" token_file="" pg_file="" multiple=1 markers="" termed="" prev=""
    for a in "$@"; do
      [ "$a" != -markers ] || markers=1
      case $prev in
        -mix) mix=$a ;;
        -token-file) token_file=$a ;;
        -pg-file) pg_file=$a ;;
        -multiple) multiple=$a ;;
      esac
      prev=$a
    done
    mkdir -p "$out"
    dir_mode=$(stat -c %a "${token_file%/*}")
    case $dir_mode in ????) dir_mode=${dir_mode#?} ;; esac
    printf '%s %s %s\n' "$(stat -c %a "$token_file")" "$dir_mode" "$(cat "$token_file")" >>"$FAKE_DIR/drive-credentials"
    [ -z "$pg_file" ] || printf '%s %s\n' "$(stat -c %a "$pg_file")" "$(cat "$pg_file")" >"$FAKE_DIR/drive-database"
    docs=$(jq -c --argjson m "$multiple" '[range($m) as $c | .rows | to_entries[]
      | {id: "doc-\($c)-\(.key)", row: .key, target_bytes: .value.bytes, stored_bytes: .value.bytes, sockets: .value.sockets}]' "$mix")
    started=${FAKE_DRIVE_STARTED:-$(date -u -d '2 seconds ago' +%Y-%m-%dT%H:%M:%S.000000Z)}
    measured_to=$(date -u -d "$started + 1 hour" +%Y-%m-%dT%H:%M:%S.000000Z)
    printf 'open-docs: measured from=%s to=%s\n' "$started" "$measured_to"
    echo "open-docs: seeding $(jq length <<<"$docs") documents" >&2
    printf 'open-docs: holding %s documents, %s sockets\n' "$(jq length <<<"$docs")" "$(jq 'map(.sockets) | add' <<<"$docs")"
    # Keep the drive alive on TERM until it writes open-docs.json.
    trap 'termed=1' TERM
    for ((naps = 0; naps < 1200; naps++)); do
      if [ -n "${FAKE_DRIVE_HOLD:-}" ]; then
        [ -z "$termed" ] && [ ! -e "$FAKE_DRIVE_HOLD" ] || break
      elif [ -n "${FAKE_DRIVE_SAMPLED:-}" ]; then
        ! grep -qF '"error":""' "$FAKE_DRIVE_SAMPLED" 2>/dev/null || break
      else
        break
      fi
      sleep 0.05
    done
    now=$(date -u +%Y-%m-%dT%H:%M:%S.000000Z)
    jq -n --argjson docs "$docs" --argjson m "$multiple" --arg mix "$mix" --arg started "$started" --arg now "$now" '{multiple: $m, mix_file: $mix,
      warmup_s: 0, duration_s: 3600, person_prefix: "opendocs", started: $started, holding_at: $started, ended: $now, documents: $docs, awareness_sent: 37,
      sockets: [$docs[] as $d | range($d.sockets) as $k | {doc: $d.id, caller: "opendocs-\($d.id)-\($k)", process: "dispatch-5d9c", opened: $started, closed: $now}]}' \
      >"$out/open-docs.json"
    if [ -n "$markers" ]; then
      echo '{"nonce":7,"documents":[]}' >"$out/markers.json"
      echo '{"id":"doc-0-0","text":"lgm0000000071x"}' >"$out/stored-text.jsonl"
    fi
    exit "${FAKE_DRIVE_RC:-0}"
    ;;
  cgroup-merge)
    [[ $2 != */outage ]] ||
      jq '((.window_end | fromdate) - (.window_start | fromdate)) as $s
        | {failed: false, roles: {postgres: {limit_cores: 40, minutes: [range(1; ($s / 60 | floor) + 1) | {cores: .}]}}}' "$2/meta.json" >"$2/cgroup.json"
    ;;
  # The fake open-docs-series: series.json in -out, its target the -drive report's documents, its
  # window -from and -to (else fixed times), two readings of the drive's documents, and one Dispatch
  # process whose peak is 2 GiB of its 32 GiB limit.
  open-docs-series)
    drive="" from=2026-12-02T10:05:00Z to=2026-12-02T11:05:00Z prev=""
    for a in "$@"; do
      case $prev in
        -drive) drive=$a ;;
        -from) from=$a ;;
        -to) to=$a ;;
      esac
      prev=$a
    done
    jq --arg from "$from" --arg to "$to" '(.documents | length) as $t | {schema: 1, kind: "run", source: "cloud-logging",
      cadence_s: {memory: 15, documents: 15}, target: $t, measured: {from: $from, to: $to},
      drive: {caller_prefix: .person_prefix, seeded_at: .started, started: .started, warmup_s: .warmup_s, duration_s: .duration_s,
        sockets: (.sockets | length), lines_missing: 0},
      documents: [{at: $from, all: ($t + 2), drive: $t}, {at: $to, all: ($t + 1), drive: ($t - 1)}],
      processes: [{name: "dispatch-5d9c", first: $from, last: $to, ended: "running",
        readings: [{at: $from, working_set: 1073741824, limit: 34359738368}, {at: $to, working_set: 2147483648, limit: 34359738368}]}]}' \
      "$drive" >"$out/series.json"
    ;;
  # The fake open-docs-judge: its lines on stdout and in -out's judge.txt, and its verdict in
  # open-docs-judge.json.
  open-docs-judge)
    verdict=pass
    lines=$(printf '%s\n' "documents: the drive's documents: lowest 69 of the target 70 — $verdict" \
      'dispatch-5d9c: peak 2147483648 of 34359738368 (6.25%) at 2026-12-02T11:05:00Z' "verdict: ${verdict^^}")
    printf '%s\n' "$lines"
    if [ -n "$out" ]; then
      printf '%s\n' "$lines" >"$out/judge.txt"
      jq -n --arg v "$verdict" '{verdict: $v, clauses: []}' >"$out/open-docs-judge.json"
    fi
    ;;
esac
exit 0
LOADGEN
chmod +x "$out"
EOF

cat >"$bin/git" <<'EOF'
#!/usr/bin/env bash
# The fake git: the git store holds a commit SHA when FAKE_DIR/git-trees/SHA lists its tree's files,
# and its tree holds each listed file and each directory above one, each file empty unless
# FAKE_DIR/git-files/SHA/<path> holds its content; `cat-file -p SHA:PATH` prints a file,
# `ls-tree --name-only SHA:DIR` names the files under DIR and fails when there is none,
# `ls-tree --name-only SHA -- PATH...` prints those PATHs that the tree lists, and
# `archive SHA PATH...` writes a tar of those files under the PATHs.
printf '%s\n' "$*" >>"$FAKE_DIR/git.log"
[ "${1:-}" != -C ] || shift 2
case ${1:-} in
  cat-file)
    obj=$3
    case $2:$obj in
      -e:*'^{commit}') [ -f "$FAKE_DIR/git-trees/${obj%'^{commit}'}" ] ;;
      -e:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && { grep -qxF -- "$path" "$tree" || awk -v p="$path/" 'index($0, p) == 1 { f = 1 } END { exit !f }' "$tree"; }
        ;;
      -p:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && grep -qxF -- "$path" "$tree" || {
          echo "fatal: path '$path' does not exist in '${obj%%:*}'" >&2
          exit 128
        }
        content=$FAKE_DIR/git-files/${obj%%:*}/$path
        [ ! -f "$content" ] || cat -- "$content"
        ;;
      *) exit 1 ;;
    esac
    ;;
  ls-tree)
    shift
    [ "${1:-}" != --name-only ] || shift
    if [[ $1 == *:* ]]; then
      dir=${1#*:}/ found=''
      while IFS= read -r file; do
        [[ $file != "$dir"* ]] || { printf '%s\n' "${file##*/}" && found=1; }
      done < <(cat -- "$FAKE_DIR/git-trees/${1%%:*}" 2>/dev/null)
      [ -n "$found" ] || {
        echo "fatal: Not a valid object name $1" >&2
        exit 128
      }
      exit
    fi
    sha=$1
    shift
    [ "${1:-}" != -- ] || shift
    [ -f "$FAKE_DIR/git-trees/$sha" ] || exit 128
    for path in "$@"; do
      if grep -qxF -- "$path" "$FAKE_DIR/git-trees/$sha"; then
        printf '%s\n' "$path"
      fi
    done
    ;;
  archive)
    [ -f "$FAKE_DIR/git-trees/$2" ] || {
      echo "fatal: not a valid object name $2" >&2
      exit 128
    }
    d=$(mktemp -d)
    while read -r p; do
      mkdir -p "$d/${p%/*}" && : >"$d/$p"
      [ ! -f "$FAKE_DIR/git-files/$2/$p" ] || cp -- "$FAKE_DIR/git-files/$2/$p" "$d/$p"
    done <"$FAKE_DIR/git-trees/$2"
    tar -C "$d" -cf - "${@:3}"
    rc=$?
    rm -rf "$d"
    exit "$rc"
    ;;
  *)
    echo "fake git: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/uv" <<'EOF'
#!/usr/bin/env bash
case ${!#} in
  *copy_stream*) exec cat ;;
esac
EOF

cat >"$bin/dispatch" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF

cat >"$bin/hostname" <<'EOF'
#!/usr/bin/env bash
echo test-worker-0
EOF

cat >"$bin/sleep" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s %s\n' "\$PPID" "\$*" >>"\$FAKE_DIR/naps.log"
if [ "\$*" = 60 ] && [ -n "\${FAKE_SLEEP_GATE:-}" ]; then
  until [ -e "\$FAKE_SLEEP_GATE" ] || [ ! -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
fi
if [ "\$*" = "\${FAKE_SLEEP_HOLD:-}" ] && grep -qxF -- "\$*" "\$FAKE_DIR/sleep.log" 2>/dev/null; then
  while [ -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
  exit 0
fi
if [ "\$*" = 3 ] || [[ " \${FAKE_FAST_SLEEP:-none} " == *" \$* "* ]]; then
  printf '%s\n' "\$*" >>"\$FAKE_DIR/sleep.log"
  # One writer at a time (flock), and each new second published whole by a rename, so a wait that
  # reads the clock while another process's wait moves it never reads it empty or half written,
  # and two waits that move it at once lose neither's seconds.
  if [ -f "\$FAKE_DIR/clock" ] && [[ \$* =~ ^[0-9]+\$ ]]; then
    {
      flock 9
      printf '%s\n' "\$((\$(<"\$FAKE_DIR/clock") + \$*))" >"\$FAKE_DIR/clock.\$\$"
      mv -f -- "\$FAKE_DIR/clock.\$\$" "\$FAKE_DIR/clock"
    } 9>>"\$FAKE_DIR/clock.lock"
  fi
  exit 0
fi
exec $real_sleep "\$@"
EOF

mkdir -p "$fake/pod-bin"
cat >"$fake/pod-bin/psql" <<'EOF'
#!/usr/bin/env bash
told=""
while IFS= read -r line; do
  case $line in
    'listen "'*) printf '%s\n' "$line" >>"$FAKE_DIR/listens" ;;
    'notify "'*)
      line=${line#*'"'}
      line=${line%'";'}
      [ -n "${FAKE_PSQL_DEAF:-}" ] || ! grep -qF "\"$line\"" "$FAKE_DIR/listens" ||
        printf 'Asynchronous notification "%s" received from server process with PID 9.\n' "$line"
      ;;
    *began*) echo "began ${FAKE_COUNT_BEGAN:-$(date -u +%Y-%m-%dT%H:%M:%S.%6NZ)}" ;;
    *ended*)
      : >"$FAKE_DIR/count-ended"
      echo "ended $(date -u +%Y-%m-%dT%H:%M:%S.%6NZ)"
      ;;
    'select 1;')
      echo 1
      [ -z "${FAKE_PSQL_LOST:-}" ] || { : >"$FAKE_DIR/count-ended"; exit 2; }
      [ -n "$told${FAKE_PSQL_QUIET:-}" ] || printf 'Asynchronous notification "%s" with payload "{}" received from server process with PID 9.\n' \
        dispatch_doc_awareness dispatch_doc_awareness dispatch_doc_awareness
      told=1
      ;;
  esac
done
EOF
chmod +x "$fake/pod-bin/psql"

real_jq=$(PATH=$real_path command -v jq)
cat >"$tmp/jq-stand-in" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s\n' "\$*" >>"\$FAKE_DIR/jq-argv.log"
if [ -n "\${FAKE_DAEMON_START_NAPS:-}" ] && [[ \${!#} == */state.json ]]; then
  case \$(tr '\0' ' ' <"/proc/\$PPID/cmdline" 2>/dev/null) in
    *" _heartbeat --namespace "*) held=heartbeat ;;
    *" _sampler --namespace "*) held=sampler ;;
    *) held="" ;;
  esac
  run_dir=\${!#}
  run_dir=\${run_dir%/state.json}
  if [ -n "\$held" ] && [ ! -e "\$run_dir/\$held.pid" ] && ! grep -qxF -- "\$held \$run_dir" "\$FAKE_DIR/daemon-start-holds" 2>/dev/null; then
    printf '%s %s\n' "\$held" "\$run_dir" >>"\$FAKE_DIR/daemon-start-holds"
    # The waiter: up from jq's parent past every process that runs the daemon's command line (the
    # daemon, and a subshell of it where the call is a command substitution).
    waiter=\$PPID
    while tr '\0' ' ' <"/proc/\$waiter/cmdline" 2>/dev/null | grep -q -- " _\$held --namespace "; do
      stat=\$(<"/proc/\$waiter/stat")
      read -r _ waiter _ <<<"\${stat##*) }"
    done
    naps() { awk -v p="\$waiter" '\$1 == p { n++ } END { print n + 0 }' "\$FAKE_DIR/naps.log" 2>/dev/null || echo 0; }
    from=\$(naps)
    released=gone
    while [ -d "/proc/\$waiter" ] && [ -d "\$FAKE_DIR" ]; do
      n=\$(naps)
      if ((n >= from + FAKE_DAEMON_START_NAPS)); then released=\$((n - from)); break; fi
      $real_sleep 0.01
    done
    [ ! -d "\$FAKE_DIR" ] || printf '%s %s %s\n' "\$held" "\$run_dir" "\$released" >>"\$FAKE_DIR/daemon-start-releases"
  fi
fi
exec $real_jq "\$@"
EOF
chmod +x "$bin"/* "$tmp/jq-stand-in"

export FAKE_DIR=$fake FAKE_NS=$ns
export LOADTEST_CLUSTER_ROOT=$tmp/root
export POD_UID=00000000-1111-2222-3333-444444444444 LEGION_ISSUE=TEST-1
export PATH="$bin:$PATH"
unset FAKE_LOADGEN_FAIL FAKE_QUIET FAKE_STORED_ORDER \
  FAKE_FAST_SLEEP FAKE_TYPING_RC \
  FAKE_PG_DF_SEQ FAKE_PG_DF_DELAY FAKE_RC_UNTIL_STOP FAKE_RC_UNTIL_KILL \
  FAKE_RUNNER_EXEC_FAIL FAKE_RUNNER_EXEC_FAIL_AT_STOP FAKE_RUNNER_EXEC_FAIL_AT_KILL FAKE_RUNNER_EXEC_FAIL_AT_START \
  FAKE_SLEEP_GATE FAKE_SLEEP_HOLD FAKE_MINT_TOKEN FAKE_DAEMON_START_NAPS \
  FAKE_DRIVE_SAMPLED FAKE_DRIVE_HOLD FAKE_DRIVE_RC FAKE_PSQL_LOST FAKE_PSQL_QUIET FAKE_LATE_POD FAKE_ROLL_CRASH FAKE_WATCH_LOST \
  FAKE_DRIVE_COPY_FAIL FAKE_DISPATCH_PATCH_FAIL FAKE_DISPATCH_PATCH_LOSE_LOCK FAKE_RECOUNT_FAIL \
  FAKE_AWARENESS_READ_FAIL \
  FAKE_DEPLOYMENT_RUN FAKE_DISPATCH_RESOURCE_CONFLICT FAKE_DISPATCH_PATCH_GATE FAKE_DISPATCH_GET_LOSE_LOCK FAKE_ROLLOUT_LOSE_LOCK \
  FAKE_MIGRATE_END
unset FAKE_DRIVE_STARTED
unset OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID
export DISPATCH_URL=http://dispatch.invalid DISPATCH_TOKEN_FILE=$fake/token
export LOADTEST_REPLAY_ISSUE=INFRA-639
echo fake-token >"$fake/token"
(
  # shellcheck source=packages/envoy/loadtest/common.sh
  source "$here/../common.sh"
  printf '%s' "$SEED_COUNTS_SQL"
) >"$fake/seed-counts.sql"

readonly commit_ok=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
mkdir -p "$fake/git-trees"
so_files=(packages/envoy/internal/dispatch/docs/storedorder.go packages/envoy/cmd/dispatch/storedorder.go)
so_registry=packages/envoy/cmd/dispatch/subcommands.go
so_opener='var subcommands = []subcommand{'
so_census=$'\t{"census", func(ctx context.Context, _ []string, env settingValues, stdout, stderr io.Writer) int {\n\t\treturn census(ctx, env.get("DATABASE_URL"), stdout, stderr)\n\t}},'
so_entry=$'\t{"stored-order", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {\n\t\treturn storedOrder(ctx, args, env.get("DATABASE_URL"), stdout)\n\t}},'
fake_tree() {
  local sha=$1 table=$2
  shift 2
  printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go packages/envoy/internal/dispatch/store/migrations/0121_old.up.sql \
    packages/envoy/internal/dispatch/store/migrations/20261101182501_document_search_backfill.up.sql "$so_registry" "$@" >"$fake/git-trees/$sha"
  mkdir -p "$fake/git-files/$sha/${so_registry%/*}"
  printf 'package main\n\n%s\n' "$table" >"$fake/git-files/$sha/$so_registry"
}
fake_tree "$commit_ok" "$(printf '%s\n' "$so_opener" "$so_census" "$so_entry" '}')" "${so_files[@]}"
readonly commit_bt=abababababababababababababababababababab
printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go packages/envoy/loadtest/browsertype/main.go >"$fake/git-trees/$commit_bt"
jq -n '{window_start: "2026-10-28T10:00:00Z", window_end: "2026-10-28T10:01:00Z"}' >"$fake/stepdir/meta.json"
echo '{"config": {"step": "fake"}}' >"$fake/stepdir/summary.json"
printf 'heap profile: fake\n# runtime.MemStats\n# HeapInuse = 1\n' >"$fake/stepdir/heap.txt"

mkdir -p "$fake/parts"
for slug in fake-replay-tar-zst-part00 fake-replay-tar-zst-part01 fake-seed-dump-part00; do
  head -c 3000 /dev/urandom >"$fake/parts/$slug"
done

part_entry() {
  jq -n --arg f "$1" --arg s "$2" --arg sha "$(sha256sum <"$fake/parts/$2" | cut -d' ' -f1)" --argjson b "$(stat -c %s "$fake/parts/$2")" \
    '{file: $f, slug: $s, version: 1, bytes: $b, sha256: $sha}'
}

write_manifest() {
  jq -n --argjson b0 "$(part_entry fake-replay.tar.zst.part00 fake-replay-tar-zst-part00)" \
    --argjson b1 "$(part_entry fake-replay.tar.zst.part01 fake-replay-tar-zst-part01)" \
    --argjson s0 "$(part_entry fake-seed.dump.part00 fake-seed-dump-part00)" \
    --arg tar "$(cat "$fake/parts/fake-replay-tar-zst-part00" "$fake/parts/fake-replay-tar-zst-part01" | sha256sum | cut -d' ' -f1)" \
    --arg dump "$(sha256sum <"$fake/parts/fake-seed-dump-part00" | cut -d' ' -f1)" \
    '{schema: 1, project: "FAKE", window: {from: "2026-10-26T22:55:00Z", to: "2026-10-26T23:34:00Z"},
      bundle: {tar_zst_sha256: $tar, parts: [$b0, $b1]},
      seed: {dump_sha256: $dump, migration: 20261101182501,
        check: {passed: true, version_size_mismatches: 0, anchors_outside_logged_block: 0}, parts: [$s0]}}' >"$1"
}
readonly seeded=$fake/replay-seeded.json
write_manifest "$seeded"

write_pods() {
  local role roles
  local filter='if $role == "" then . else .items |= map(select(.metadata.labels["dispatch-loadtest/role"] == $role)) end'
  jq -n --argjson replicas "${1:-1}" '
    def c($name): {name: $name, restartCount: 0, lastState: {}, containerID: ("container://" + $name)};
    def pod($name; $role; $containers): {metadata: {name: $name, uid: $name, labels: {"dispatch-loadtest/role": $role}},
      spec: {nodeName: "node-1", containers: [$containers[] | {name, image: "example.io/x@sha256:00", resources: {}}]},
      status: {phase: "Running", containerStatuses: $containers}};
    {items: [
      (["dispatch-5d9c", "dispatch-7k2q"][:$replicas][] | pod(.; "dispatch"; [c("envoy-dispatch"), c("pprof")])),
      pod("postgres-0"; "postgres"; [c("postgres")]),
      pod("nats-0"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-1"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-2"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-box-7f6d"; "nats-box"; [c("nats-box")]),
      pod("listener-6b8f"; "listener"; [c("envoy-listener")]),
      pod("runner"; "runner"; [c("runner")])]}' >"$fake/pods.json"
  roles=$(jq -r '[.items[].metadata.labels["dispatch-loadtest/role"]] | unique[]' "$fake/pods.json")
  while IFS= read -r role; do
    jq --arg role "$role" "$filter" "$fake/pods.json" >"$fake/pods.role.$role.json"
  done <<<"$roles"
  jq --arg role '__missing__' "$filter" "$fake/pods.json" >"$fake/pods-empty.json"
}

reset_fake() {
  rm -f -- "$fake/lock.json" "$fake/applied.yaml" "$fake/created.yaml" "$fake/kubectl.log" "$fake/jq-argv.log" "$fake/seeded" "$fake/runner-starts" "$fake/runner-credentials" "$fake/loadgen.log" \
    "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls" "$fake/rc-kill-polls" "$fake/df-seq" \
    "$fake/sleep.log" "$fake/replay-template" "$fake/pod-dump" \
    "$fake/stored-order.log" "$fake/go-dispatch.log" "$fake/go-browsertype.log" "$fake/git.log" \
    "$fake/runner-exec-fail" "$fake/pg-df-started" "$fake/pg-df-go" \
    "$fake/fixture-marker" \
    "$fake/identity-probes" "$fake/clock" \
    "$fake/naps.log" "$fake/daemon-start-holds" "$fake/daemon-start-releases" \
    "$fake/drive-job.log" "$fake/drive-credentials" \
    "$fake/pods.role.drive.json" "$fake/healthz.log" \
    "$fake/dispatch-patches" "$fake/nats-lingers" "$fake/nats-back" "$fake/listens" "$fake/count-ended" "$fake/drive-release" "$fake/drive-database" "$fake/owners-read" "$fake/owners-read-in-count" "$fake/rollout-started" \
    "$fake/dispatch-patch-started" "$fake/dispatch-patch-release" "$fake/dispatch-reads" "$fake/migrate-job.json"
  rm -rf -- "$fake/runner" "$fake/bundle-fixture" "$fake/drive"
  write_pods
  : >"$fake/pod-removals"
  echo '1600000 100000' >"$fake/cpu.max"
}

run_cluster() {
  set +e
  bash "$cluster" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

readonly clock_start=1800000000
cat >"$tmp/cluster-fake-clock.sh" <<EOF
source "$cluster"
now() { printf %s "\$(<"\$FAKE_DIR/clock")"; }
utc_now() { date -u -d "@\$(now)" +%Y-%m-%dT%H:%M:%SZ; }
main "\$@"
EOF
run_cluster_fake_clock() {
  printf '%s\n' "$clock_start" >"$fake/clock"
  set +e
  bash "$tmp/cluster-fake-clock.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

no_create() {
  ! grep -qE "^-n $ns (create|apply) " "$fake/kubectl.log" 2>/dev/null
}

logged_steps() {
  local words=() w names=()
  read -ra words < <(grep -- "^$1 " "$fake/loadgen.log" | tail -n1)
  for w in "${words[@]}"; do
    if [[ $w == */steps/* ]]; then names+=("${w##*/}"); fi
  done
  printf '%s\n' "${names[*]}"
}

up_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy)
readonly session_id=0198c3a2-7d4e-7b61-9f0a-5c2e8d4b1a37
readonly billing_label_key=accounting.example/session
unset LOADTEST_BILLING_LABEL_KEY OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID

pod_sessions() {
  awk -v billing_key="\"$billing_label_key\"" '
    function flush() {
      if (kind == "Deployment" || kind == "StatefulSet" || kind == "Job" || kind == "Pod") print kind "/" name, (value == "" ? "-" : value)
      kind = name = value = ""
      n = 0
      block = -1
    }
    BEGIN { block = -1 }
    /^---$/ { flush(); next }
    /^[[:space:]]*(#.*)?$/ { next }
    {
      indent = match($0, /[^ ]/) - 1
      if (block >= 0) {
        if (indent > block) next
        block = -1
      }
      line = substr($0, indent + 1)
      if (line ~ /^- /) {
        while (n > 0 && (ind[n] > indent || (ind[n] == indent && key[n] == "-"))) n--
        n++; ind[n] = indent; key[n] = "-"
        indent += 2
        line = substr(line, 3)
      }
      if (!match(line, /^[^ :#][^:]*:( |$)/)) next
      k = substr(line, 1, RLENGTH)
      sub(/: ?$/, "", k)
      v = substr(line, RLENGTH + 1)
      while (n > 0 && ind[n] >= indent) n--
      n++; ind[n] = indent; key[n] = k
      path = key[1]
      for (i = 2; i <= n; i++) path = path "/" key[i]
      if (path == "kind") kind = v
      else if (path == "metadata/name") name = v
      else if (path == (kind == "Pod" ? "" : "spec/template/") "metadata/labels/" billing_key) value = v
      if (v ~ /^[|>][-+0-9]*$/) block = indent
    }
    END { flush() }'
}

pods_with() {
  local pod
  for pod in Deployment/dispatch Deployment/listener Deployment/nats-box Deployment/oidc-issuer Pod/runner StatefulSet/nats StatefulSet/postgres; do
    printf '%s %s\n' "$pod" "$1"
  done
}

checker_refused() {
  no_create || fail "up created something before refusing $1"
  [ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing $1"
  [ ! -s "$fake/go-dispatch.log" ] || fail "up built envoy-dispatch before refusing $1"
  [ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after refusing $1"
}

readonly pg_size=161061273600 pg_used_high=144955146240 pg_free_high=16106127360
df_seq() {
  printf '%s\n' "$@" >"$fake/df-seq"
  rm -f -- "$fake/rc-polls" "$fake/runner-stops"
}

write_lock() {
  jq -n --arg run "$1" --arg hb "$2" --arg uid "${3:-99999999-8888-7777-6666-555555555555}" \
    '{metadata: {name: "dispatch-loadtest-lock"}, data: {"holder-pod": "other-worker-3", "holder-uid": $uid,
      issue: "OTHER-9", run: $run, started: $hb, heartbeat: $hb}}' >"$fake/lock.json"
}
readonly other_run=lt-20261028t080000-beef

session_live() {
  local stat line state sid pid last='' found=1
  for stat in /proc/[0-9]*/stat; do
    [ "$stat" != "$last" ] || continue
    last=$stat
    { read -r line <"$stat"; } 2>/dev/null || continue
    read -r state _ _ sid _ <<<"${line##*) }"
    if [ "$sid" != "$1" ] || [ "$state" = Z ]; then continue; fi
    pid=${stat#/proc/}
    pid=${pid%/stat}
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
    found=0
  done
  return "$found"
}

session_gone() { ! session_live "$1"; }

copy_credentials() {
  local dt lt pw
  dt=$(jq -r '.secrets.dispatch_token // empty' "$run_dir/state.json")
  lt=$(jq -r '.secrets.listener_token // empty' "$run_dir/state.json")
  pw=$(jq -r '.secrets.pg_password // empty' "$run_dir/state.json")
  [ -n "$dt" ] && [ -n "$lt" ] && [ -n "$pw" ] || fail "$run_dir/state.json lacks a credential of the copy"
  printf '%s\n' "dispatch-token $dt" "listener-token $lt" "pg-url postgres://dispatch:$pw@postgres.$ns.svc:5432/dispatch?sslmode=disable"
}

assert_dispatch_checker() {
  checker=$(jq -c .stored_order "$run_dir/state.json")
  jq -e --arg c "$commit_ok" --arg s "$(sha256sum <"$run_dir/envoy-dispatch" | cut -d' ' -f1)" \
    '. == {dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: true, sha256: $s}' \
    <<<"$checker" >/dev/null || fail "$1 does not record the checker built from the dispatch commit and its sha256: $checker"
}

job_credentials() {
  local job=$1 naps=0 file value creds
  creds=$(copy_credentials)
  while compgen -G "$fake/runner/work/secrets/$job.*" >/dev/null; do
    ((++naps <= 200)) || fail "runner job $job's credentials are still in the runner after it ended: $(ls -ld "$fake/runner/work/secrets/$job".*)"
    sleep 0.05
  done
  while read -r file value; do
    grep -qxF -- "$job $file 600 700 $value" "$fake/runner-credentials" 2>/dev/null ||
      fail "runner job $job read no $file of mode 600, in a directory of mode 700, holding the copy's own value: $(grep "^$job " "$fake/runner-credentials" 2>/dev/null)"
  done <<<"$creds"
}

line_of() {
  local n
  n=$(grep -nF -- "$1" "$fake/kubectl.log" | cut -d: -f1 | if [ "${2:-first}" = last ]; then tail -n1; else head -n1; fi)
  [ -n "$n" ] || fail "kubectl.log has no '$1'"
  printf '%s\n' "$n"
}

readonly typing_l1=10000000-0000-4000-8000-000000000001 typing_l2=10000000-0000-4000-8000-000000000002
readonly typing_l3=10000000-0000-4000-8000-000000000003
typing_event() {
  jq -nc --arg t "$1" --arg k "$2" --arg at "$3" --arg a "$4" --argjson named "${5:-false}" --argjson diff "${6:-\"@@ -1 +1 @@\"}" \
    '{id: 1, issue_key: "FAKE-1", artifact_id: $a, project: "FAKE", seq: 1, type: $t, actor: {kind: $k, id: "s-1"}, notify: false,
      created_at: $at, payload: {artifact_id: $a, name: "doc", diff: $diff, version: {named: $named, size: 10}}}'
}
write_typing_bundle() {
  local v=artifact.version t
  mkdir -p "$1"
  jq -n '{project: "FAKE", at: "2026-10-26T22:55:00Z", until: "2026-10-26T23:34:00Z", issues: [{key: "FAKE-1", number: 1, exists: true,
    created_at: "2026-10-01T00:00:00Z", artifacts: ([("doc-1", "doc-2", "doc-3", "doc-4") | {id: ., name: ., slug: ., kind: "doc"}]
      + [{id: "file-1", name: "f", slug: "f", kind: "file"}])}]}' >"$1/state.json"
  {
    typing_event "$v" session 2026-10-26T22:55:10Z doc-1
    typing_event "$v" session 2026-10-26T22:55:20.5Z doc-1
    typing_event "$v" session 2026-10-26T22:56:00+00:00 doc-1
    typing_event "$v" session 2026-10-26T22:57:00Z doc-2
    typing_event "$v" user 2026-10-26T22:57:30Z doc-2
    typing_event "$v" user 2026-10-26T22:57:31Z doc-2
    typing_event "$v" session 2026-10-26T22:58:00Z doc-2
    typing_event "$v" session 2026-10-26T22:59:00Z doc-2 true null
    typing_event "$v" session 2026-10-26T22:54:00Z doc-3
    typing_event "$v" session 2026-10-26T22:56:30Z doc-3
    typing_event "$v" session 2026-10-26T22:59:59.999Z doc-3
    for t in 23:01:00 23:02:00 23:03:00; do typing_event "$v" session "2026-10-26T${t}Z" doc-3; done
    for t in 22:55:01 22:55:02 22:55:03; do typing_event comment.created session "2026-10-26T${t}Z" doc-3; done
    for t in 22:56:01 22:56:02 22:56:03 22:56:04; do typing_event "$v" session "2026-10-26T${t}Z" doc-4; done
    for t in 22:57:01 22:57:02 22:57:03 22:57:04 22:57:05; do typing_event "$v" session "2026-10-26T${t}Z" file-1; done
    for t in 22:58:01 22:58:02 22:58:03 22:58:04 22:58:05; do typing_event "$v" session "2026-10-26T${t}Z" doc-5; done
  } >"$1/window.jsonl"
  printf '%s\n' "doc-1|$typing_l1" "doc-2|$typing_l2" "doc-3|$typing_l3" "doc-5|10000000-0000-4000-8000-000000000005" \
    "file-1|10000000-0000-4000-8000-00000000000f" >"$2"
}

part_end_check() {
  local label=$1 mark=$2 fake_dir=$3 check_pid=$BASHPID scan=$3/part-processes count
  part_processes_gone term >/dev/null || true
  wait_for "the remaining processes of part $label to end (PIDs at the last poll)" part_processes_gone wait
  if [ -s "$fake_dir/kubectl-no-ns.log" ]; then
    fail "part $label: kubectl was called without -n $ns: $(head -n 5 "$fake_dir/kubectl-no-ns.log")"
  fi
  [ -s "$fake_dir/kubectl-count" ] || fail "part $label: no kubectl call was recorded"
  count=$(wc -c <"$fake_dir/kubectl-count")
  pass "part $label: every kubectl call of the part ($count of them, the daemons' included) carries -n $ns"
}

all_gone() {
  local pid
  for pid in "$@"; do
    if kill -0 "$pid" 2>/dev/null; then return 1; fi
  done
}

part_refusals() {
reset_fake
FAKE_BT_NO_PERSON=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype with no -person"
grep -qF -- "has no -person flag" "$tmp/out" || fail "up's refusal of a browsertype without -person does not say so: $(tail -3 "$tmp/out")"
grep -qF -- "67ac05a4" "$tmp/out" || fail "up's refusal of a browsertype without -person names no commit that has the flag: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype without -person"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype without -person"
pass "up refuses a browsertype with no -person before the lock, naming the flag and the commit that has it"

reset_fake
write_lock "$other_run" "$(date -u -d "@$((clock_start - 120))" +%Y-%m-%dT%H:%M:%SZ)"
run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 2)) || fail "up while the lock exists exited $RC, not 2"
grep -q 'holder pod other-worker-3' "$tmp/out" || fail "up's lock refusal does not name the holder"
grep -qE 'last heartbeat [^ ]+, 120 s ago' "$tmp/out" || fail "up's lock refusal does not give the heartbeat's age"
! grep -q stale "$tmp/out" || fail "up called a 2-minute-old heartbeat stale"
no_create || fail "up created something while the lock existed"
[ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after the lock refused it"
pass "up refuses with exit 2 while the lock exists, naming the holder and the heartbeat's age, and removes the checker it built"

}

part_path() {

ln -s -- ../jq-stand-in "$bin/jq"
hash -r

reset_fake
OMP_SESSION_ID=$session_id FAKE_UNPUBLISHED_COMMIT="$commit_ok" run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
applied=$(cat "$fake/applied.yaml" "$fake/created.yaml") || fail "up produced no manifests to check for billing"
! grep -qF -- ": \"$session_id\"" <<<"$applied" ||
  fail "up attributed spend when LOADTEST_BILLING_LABEL_KEY was unset"
candidate_digest=$(printf '%s' "https://ghcr.io/v2/cybermonklabs/legion/envoy/manifests/test-$commit_ok" | sha256sum | cut -c1-64)
grep -qF -- "ghcr.io/cybermonklabs/legion/envoy@sha256:$candidate_digest" "$fake/applied.yaml" ||
  fail "up did not use the branch candidate's digest when the production tag was absent"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
[ "$(jq -r '.data."holder-pod"' "$fake/lock.json")" = test-worker-0 ] || fail "the lock does not name this pod"
for key in holder-pod holder-uid issue run started heartbeat; do
  [ -n "$(jq -r --arg k "$key" '.data[$k] // empty' "$fake/lock.json")" ] || fail "the lock has no $key"
done
[ "$(stat -c %a "$run_dir/state.json")" = 600 ] || fail "state.json is not mode 600"
pg_password=$(jq -r .secrets.pg_password "$run_dir/state.json")
checker=$(jq -c .stored_order "$run_dir/state.json")

no_credential_in_args() {
  local log name value
  for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
    [ -s "$log" ] || fail "no call wrote $log, so no_credential_in_args can see no argument in it"
  done
  while read -r name value; do
    [ -n "$value" ] || fail "$run_dir/state.json has no $name"
    for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
      ! grep -qF -- "$value" "$log" ||
        fail "a ${log##*/} call carries the copy's $name on its command line: $(grep -m1 -F -- "$value" "$log" | cut -c1-300)"
    done
  done < <(jq -r '.secrets | to_entries[] | "\(.key) \(.value)"' "$run_dir/state.json")
  [ "$(jq '.secrets | length' "$run_dir/state.json")" = 5 ] || fail "$run_dir/state.json does not hold the copy's five secrets"
}

no_credential_in_args
pass "up writes the copy's five secrets into state.json with no kubectl or jq call carrying one as an argument"

applied_env() { awk -v n="$1" '$1 == "-" && $2 == "name:" && $3 == n { getline; sub(/^ *value: */, ""); print; exit }' "$fake/applied.yaml"; }
configmap_doc() { sed -n "s/^  $1: '\\(.*\\)'\$/\\1/p" "$fake/applied.yaml" | head -n1; }
issuer=http://oidc-issuer.$ns.svc:8080
! grep -q -- ' get --raw ' "$fake/kubectl.log" || fail "up still reads the cluster's own token issuer, which no pod of the copy can reach: $(grep -m1 -- ' get --raw ' "$fake/kubectl.log")"
[ "$(grep -c '^oidc-mint ' "$fake/loadgen.log")" = 1 ] || fail "up did not run loadgen oidc-mint once: $(grep '^oidc-mint' "$fake/loadgen.log")"
want="oidc-mint -issuer $(applied_env ENVOY_OIDC_ISSUER) -audience $(applied_env ENVOY_OIDC_AUDIENCE) -lifetime 168h -sub $(applied_env ENVOY_DISPATCH_PRINCIPAL)=$run_dir/tmp/account-token."
mint_line=$(grep '^oidc-mint ' "$fake/loadgen.log")
[[ $mint_line == "$want"?????? && ${#mint_line} == $((${#want} + 6)) ]] ||
  fail "loadgen oidc-mint was not given the listener's issuer, audience and principal, and a token file of the run's: $mint_line, want $want<6 characters>"
[ "$(applied_env ENVOY_OIDC_ISSUER)" = "$issuer" ] && [ "$(applied_env ENVOY_DISPATCH_PRINCIPAL)" = "system:serviceaccount:$ns:default" ] ||
  fail "the listener does not verify against the copy's own issuer $issuer for system:serviceaccount:$ns:default"
jq -e --arg i "$issuer" '.oidc_issuer == $i and .oidc_key == {kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the copy's issuer and the minted key: $(jq -c '{oidc_issuer, oidc_key}' "$run_dir/state.json")"
[ "$(jq -r .secrets.account_token "$run_dir/state.json")" = fake-jose-header.fake-mint-claims.fake-mint-signature ] ||
  fail "state.json does not keep the minted token as secrets.account_token"
[ -z "$(find "$run_dir/tmp" -name 'account-token.*')" ] || fail "up left the file loadgen oidc-mint wrote Dispatch's token to in $run_dir/tmp"
jq -e --arg i "$issuer" '. == {issuer: $i, jwks_uri: ($i + "/jwks"), response_types_supported: ["id_token"], subject_types_supported: ["public"], id_token_signing_alg_values_supported: ["ES256"]}' \
  <<<"$(configmap_doc openid-configuration)" >/dev/null || fail "the issuer's discovery document does not name $issuer: $(configmap_doc openid-configuration)"
jq -e '.keys == [{kty: "EC", crv: "P-256", alg: "ES256", use: "sig", kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}]' <<<"$(configmap_doc jwks)" >/dev/null ||
  fail "the issuer's key set is not the minted key: $(configmap_doc jwks)"
awk '/^kind: Service$/ { s = 1 } s && /^  name: oidc-issuer$/ { n = 1 } n && /port: 8080$/ { found = 1 } /^---$/ { s = n = 0 } END { exit !found }' "$fake/applied.yaml" ||
  fail "no Service oidc-issuer on port 8080, the one $issuer names"
grep -qxF '  ENVOY_ACCOUNT_TOKEN: fake-jose-header.fake-mint-claims.fake-mint-signature' "$fake/applied.yaml" ||
  fail "the run's Secret does not hold the minted token as ENVOY_ACCOUNT_TOKEN"
! grep -q serviceAccountToken "$fake/applied.yaml" || fail "a manifest still projects the cluster's ServiceAccount token, whose issuer no pod of the copy can reach"
grep -A5 -- '- name: envoy-listener-token$' "$fake/applied.yaml" | tr -d ' \n' | grep -qF -- '-name:envoy-listener-tokensecret:secretName:dispatch-credentialsitems:-key:ENVOY_ACCOUNT_TOKENpath:token' ||
  fail "Dispatch's envoy-listener-token volume is not the run's Secret's ENVOY_ACCOUNT_TOKEN as file token"
issuer_at=$(grep -n -m1 '^# oidc-issuer.yaml:' "$fake/applied.yaml" | cut -d: -f1)
listener_at=$(grep -n -m1 '^# listener.yaml:' "$fake/applied.yaml" | cut -d: -f1)
[ -n "$issuer_at" ] && [ -n "$listener_at" ] && ((issuer_at < listener_at)) || fail "up did not apply manifests/oidc-issuer.yaml before manifests/listener.yaml"
rollout_at=$(grep -n -m1 -- 'rollout status deployment/oidc-issuer' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 -- 'scale deployment listener --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
probe_at=$(grep -n -m1 -- 'printf "Authorization: Bearer' "$fake/kubectl.log" | cut -d: -f1)
dispatch_at=$(grep -n -m1 -- 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
[ -n "$rollout_at" ] && [ -n "$scale_at" ] && ((rollout_at < scale_at)) || fail "up did not wait for the issuer's rollout before it scaled the listener"
[ -n "$probe_at" ] && [ -n "$dispatch_at" ] && ((dispatch_at < probe_at)) || fail "up did not check Dispatch's identity once Dispatch was up"
[ "$(cat "$fake/identity-probes")" = envoy-dispatch ] || fail "up did not check Dispatch's identity once, from Dispatch's container: $(cat "$fake/identity-probes" 2>/dev/null)"
grep -qF "the listener takes a send's role mark from Dispatch's token: system:serviceaccount:$ns:default, issued by $issuer" "$tmp/out" ||
  fail "up did not say the listener takes the role mark from Dispatch's token"
pass "up mints the copy's own token issuer, serves its key inside the namespace before the listener starts, gives Dispatch the minted token for the listener's issuer, principal and audience, and checks the listener takes the role mark from it"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
[ -f "$run_dir/seed.json" ] || fail "seed kept no seed.json in the run directory"
for k in artifact_versions ref_targets ref_target_versions ref_sources artifact_refs; do
  jq -e --arg k "$k" '.counts | has($k)' "$run_dir/seed.meta.json" >/dev/null ||
    fail "seed.meta.json's counts lack $k, which common.sh's SEED_COUNTS_SQL counts: $(jq -c .counts "$run_dir/seed.meta.json" 2>/dev/null)"
done
for job in seed seed-refs seed-finish; do
  start=$(grep "^$job /work/loadgen " "$fake/runner-starts") || fail "the seed started no loadgen $job in the runner"
  wants=("-pg-file /work/secrets/$job\.[0-9a-f]+/pg-url ")
  [ "$job" = seed-finish ] ||
    wants+=("-token-file /work/secrets/$job\.[0-9a-f]+/dispatch-token " "-listener-token-file /work/secrets/$job\.[0-9a-f]+/listener-token ")
  for want in "${wants[@]}"; do
    [[ "$start " =~ \ $want ]] || fail "loadgen $job is not given '$want': $start"
  done
  for gone in "-token " "-listener-token " "-pg "; do
    [[ "$start " != *" $gone"* ]] || fail "loadgen $job is still given ${gone% } as a value: $start"
  done
  job_credentials "$job"
done
no_credential_in_args
pass "seed's loadgen jobs read the copy's credentials from files of mode 600 the runner writes for each job alone and removes when it ends, and no kubectl call carries one"

run_cluster step --namespace "$ns" smoke 1 --duration 1m
((RC == 0)) || fail "step exited $RC"
for f in reset.json copy-meta.json meta.json summary.json postgres-settings.txt containers-before.tsv containers-after.tsv pg-stats-before.json pg-stats-after.json; do
  [ -f "$run_dir/steps/smoke/$f" ] || fail "the step directory has no $f"
done
[ ! -f "$run_dir/steps/smoke/step-failed.json" ] || fail "a step with no restart was marked failed"
cmp -s "$fake/stepdir/heap.txt" "$run_dir/steps/smoke/heap.txt" || fail "heap.txt did not come back from the runner"
grep -q -- 'gzip -1 -c /work/steps/smoke/heap.txt' "$fake/kubectl.log" || fail "heap.txt did not come back by its own stream"
start=$(grep '^step-smoke ' "$fake/runner-starts") || fail "the step started no loadgen run in the runner"
for want in "run -allow-foreign" "-events 4 " "-sessions 400 " "-requests 60 " "-duration 1m " "-warmup 30s " "-grace 20s " \
  "-rng-seed 1 " "-copy-meta /work/meta/smoke.json" "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
[[ $start =~ \ -token-file\ (/work/secrets/step-smoke\.[0-9a-f]+)/dispatch-token\  ]] || fail "the step's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
job_credentials step-smoke
no_credential_in_args
jq -e '.namespace == "'"$ns"'" and .postgres.version != "" and .postgres.settings_sha256 != "" and .node_cpu_model.dispatch == "Fake CPU @ 2.00GHz" and (.pods | length) == 8' \
  "$run_dir/steps/smoke/copy-meta.json" >/dev/null || fail "copy-meta.json lacks a field: $(cat "$run_dir/steps/smoke/copy-meta.json")"
jq -e '.phase == "steps" and .reads_only == false' "$run_dir/steps/smoke/copy-meta.json" >/dev/null ||
  fail "copy-meta.json does not record the step's phase and reads_only: $(cat "$run_dir/steps/smoke/copy-meta.json")"
jq -e '.bgwriter.buffers_clean == 0' "$run_dir/steps/smoke/pg-stats-after.json" >/dev/null ||
  fail "pg-stats-after.json does not hold pg_stat_bgwriter: $(cat "$run_dir/steps/smoke/pg-stats-after.json")"
grep -qx -- "args stored-order --since 2026-10-28T10:00:00Z" "$fake/stored-order.log" ||
  fail "envoy-dispatch was not run as stored-order --since the window start: $(cat "$fake/stored-order.log" 2>/dev/null)"
grep -qxF -- "DATABASE_URL postgres://dispatch:$pg_password@postgres.$ns.svc:5432/dispatch?sslmode=disable" "$fake/stored-order.log" ||
  fail "stored-order ran without the copy's DATABASE_URL"
so_call=$(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log") || fail "no kubectl call ran stored-order in the runner"
[[ $so_call == "-n $ns exec -i runner -c runner -- sh -c "*" sh 7200 2026-10-28T10:00:00Z" ]] ||
  fail "stored-order's kubectl call is not an exec -i in the runner bounded at 7200 s since the window start, over every document: $so_call"
[ ! -e "$run_dir/steps/smoke/stored-order-typed.json" ] || fail "a step that did not type ran the typed stored-order call"
! grep -qF -- "$pg_password" <<<"$so_call" || fail "stored-order's kubectl call carries the Postgres password"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$run_dir/steps/smoke/stored-order.txt" ||
  fail "stored-order.txt does not hold the command's output: $(cat "$run_dir/steps/smoke/stored-order.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null, evidence: []}' \
  "$run_dir/steps/smoke/stored-order.json" >/dev/null || fail "a clean run's stored-order.json is wrong: $(cat "$run_dir/steps/smoke/stored-order.json" 2>/dev/null)"
grep -qF "step smoke: stored-order (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2 mismatched=0 refused=0 failed=0" "$tmp/out" ||
  fail "step smoke did not print the stored-order counts"
! grep -qF -- '\copy' "$fake/kubectl.log" || fail "a clean stored-order run exported evidence: $(grep -F -- '\copy' "$fake/kubectl.log")"
[ ! -e "$run_dir/steps/smoke/stored-order-evidence" ] || fail "a clean stored-order run wrote stored-order-evidence/"

logged_after() { awk -v m="$1" -v p="$2" 'NR > m && index($0, p) { found = 1 } END { exit !found }' "$fake/kubectl.log"; }
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare exited $RC"
logged_after "$mark" pg_restore || fail "replay-prepare made its template without restoring the seed"
prepared=$(<"$run_dir/replay-prepared.json")
mark=$(wc -l <"$fake/kubectl.log")
run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare of an existing template exited $RC"
{ ! logged_after "$mark" pg_restore && [ "$(<"$run_dir/replay-prepared.json")" = "$prepared" ]; } ||
  fail "replay-prepare did not reuse the template"
pass "replay-prepare makes the template once and reuses it, with no second restore"

FAKE_STORED_ORDER=nosummary run_cluster replay --namespace "$ns" r16
((RC == 0)) || fail "replay r16 exited $RC"
jq -e --argjson k "$checker" '. == $k + {exit: 1, since: "2026-10-28T10:00:00Z", documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null, evidence: []}' \
  "$run_dir/steps/r16/stored-order.json" >/dev/null || fail "a stored-order run with no summary line does not record null counts: $(cat "$run_dir/steps/r16/stored-order.json" 2>/dev/null)"
grep -qF 'stored-order: open database: failed to connect' "$run_dir/steps/r16/stored-order.txt" || fail "stored-order.txt does not hold the command's standard error"
[ "$(grep -c -- "^-n $ns cp $run_dir/envoy-dispatch runner:/work/envoy-dispatch " "$fake/kubectl.log")" = 1 ] ||
  fail "envoy-dispatch was copied into the runner again although the runner held it since up"
! grep -rlF -- "$pg_password" "$run_dir"/steps/*/stored-order.txt "$run_dir"/steps/*/stored-order.json || fail "a stored-order file holds the Postgres password"
start=$(grep '^replay-r16 ' "$fake/runner-starts") || fail "replay r16 started no loadgen run in the runner"
for want in "env LOADTEST_ROOT=/work/root LOADTEST_GOMAXPROCS=16 /work/loadgen run -allow-foreign -source replay " \
  "-events 0 -requests 0 -replay-inputs /work/bundle -replay-rate 1 -replay-from 0 -replay-to 39m -rng-seed 1 -warmup 30s " \
  "-copy-meta /work/meta/r16.json" "-pprof http://dispatch-pprof.$ns.svc:6061" "-metrics http://dispatch.$ns.svc:8766" \
  "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
[[ $start =~ \ -token-file\ (/work/secrets/replay-r16\.[0-9a-f]+)/dispatch-token\  ]] || fail "replay r16's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
job_credentials replay-r16
job_credentials replay-checksum
grep -qE -- "sh /work/secrets/replay-checksum\.[0-9a-f]+ /work/loadgen replay-checksum -allow-foreign -url http://dispatch\.$ns\.svc:8766 -token-file /work/secrets/replay-checksum\.[0-9a-f]+/dispatch-token " "$fake/kubectl.log" ||
  fail "no loadgen replay-checksum was given its credentials' files: $(grep -F 'replay-checksum' "$fake/kubectl.log" | tail -n1)"
no_credential_in_args
pass "replay and replay-checksum read the copy's credentials from files the runner writes for each and removes when it ends, and no kubectl or jq call of up, seed, step, replay-prepare or replay carries one"

run_cluster collect --namespace "$ns" --upload-issue TEST-1
((RC == 0)) || fail "collect exited $RC"
! grep -qF -- "$pg_password" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md holds the Postgres password"

jq -e --arg session "$session_id" 'has("billing_label_key") and .billing_label_key == null and .session == $session' \
  "$run_dir/state.json" >/dev/null || fail "up did not record that billing was off"
(umask 077 && jq 'del(.billing_label_key)' "$run_dir/state.json" >"$tmp/legacy-state.json") &&
  mv -- "$tmp/legacy-state.json" "$run_dir/state.json"
mark=$(wc -l <"$fake/kubectl.log")
for billing in omitted empty; do
  if [[ $billing == omitted ]]; then
    run_cluster db-size --namespace "$ns" 16 60Gi
  else
    LOADTEST_BILLING_LABEL_KEY= run_cluster db-size --namespace "$ns" 16 60Gi
  fi
  [[ $RC == 1 ]] && grep -qF 'already attributes spend and requires LOADTEST_BILLING_LABEL_KEY' "$tmp/out" ||
    fail "db-size did not refuse a legacy attributed run with an $billing key"
done
awk -v start="$mark" 'NR > start && $3 ~ /^(scale|apply)$/ { changed = 1 } END { exit changed }' "$fake/kubectl.log" ||
  fail "db-size changed the copy while refusing to drop legacy attribution"
mark=$(wc -l <"$fake/applied.yaml")
LOADTEST_BILLING_LABEL_KEY=$billing_label_key OMP_SESSION_ID=other-session run_cluster db-size --namespace "$ns" 16 60Gi
((RC == 0)) || fail "db-size could not use the deployment key for a legacy run"
applied=$(sed -n "$((mark + 1)),\$p" "$fake/applied.yaml")
[ "$(pod_sessions <<<"$applied")" = "StatefulSet/postgres \"$session_id\"" ] ||
  fail "db-size did not keep the legacy run's originating session"
pass "db-size requires a deployment key for an older attributed run and reuses its originating session"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC"
}
part_typing() {


reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-typing
write_typing_bundle "$fake/bundle-fixture" "$fake/replay-ids"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC == 0)) || fail "up --browsertype-commit exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
assert_dispatch_checker "the typing run's state.json"
jq -e --arg c "$commit_bt" --arg s "$(sha256sum <"$run_dir/browsertype" | cut -d' ' -f1)" '.browsertype == {commit: $c, sha256: $s}' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the browsertype commit and binary's sha256: $(jq -c .browsertype "$run_dir/state.json")"
grep -qx -- "-C $(cd -- "$here/../../../.." && pwd) archive $commit_bt packages/envoy" "$fake/git.log" ||
  fail "up did not git archive packages/envoy of $commit_bt: $(cat "$fake/git.log")"
grep -qxE -- "GOWORK=off CGO_ENABLED=0 go build -buildvcs=false -o $LOADTEST_CLUSTER_ROOT/\.checker\.[^/]+/browsertype \./loadtest/browsertype" "$fake/go-browsertype.log" ||
  fail "up did not build a static browsertype with build_at_commit before the lock: $(cat "$fake/go-browsertype.log" 2>/dev/null)"
[ -x "$run_dir/browsertype" ] || fail "up did not move browsertype into $run_dir"
{ [ -s "$fake/go-dispatch.log" ] && [ -x "$run_dir/envoy-dispatch" ]; } || fail "up --browsertype-commit did not build the stored-order checker too"
[ -z "$(find "$run_dir" -maxdepth 1 -name '.build-src.*')" ] || fail "up left a build's scratch source in the run directory"
[ "$(grep -c -- "^-n $ns cp $run_dir/browsertype runner:/work/browsertype " "$fake/kubectl.log")" = 1 ] || fail "up did not copy browsertype into the runner"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
jq -n '{projects: ["LGA"], issues: [3, 1, 5, 2, 4 | {key: "LGA-\(.)", project: "LGA", artifact_id: "20000000-0000-4000-8000-00000000000\(.)"}]}' >"$run_dir/seed.json"
for c in "--typing-rate 0|--typing-rate '0' is not a number" "--typing-peers x|--typing-peers 'x' is not a whole number" \
  "--typing-docs 0|--typing-docs '0' is not a whole number"; do
  read -ra words <<<"${c%%|*}"
  run_cluster step --namespace "$ns" bad 1 --typing "${words[@]}"
  { ((RC != 0)) && grep -qF -- "${c#*|}" "$tmp/out"; } || fail "step accepted --typing ${c%%|*}"
  [ ! -e "$run_dir/steps/bad" ] || fail "step --typing ${c%%|*} made its step directory"
done

FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing 10 --duration 1m --typing --typing-docs 3 --typing-peers 3 --typing-rate 2.5
((RC == 0)) || fail "step --typing exited $RC"
tdir=$run_dir/steps/10x-typing
want_docs=$(printf '20000000-0000-4000-8000-00000000000%s\n' 4 3 2)
grep -qxF -- "plan-docs -json -seed $run_dir/seed.json -sessions 400 -top 3 -events 40 -warmup 30s -duration 1m -rng-seed 1" "$fake/loadgen.log" ||
  fail "the step did not choose its typing documents with loadgen plan-docs over its own flags: $(grep '^plan-docs' "$fake/loadgen.log")"
[ "$(cat "$fake/runner/work/typing/10x-typing.docs")" = "$want_docs" ] ||
  fail "the step's typing documents are not the 3 plan-docs plans the most versions for: $(cat "$fake/runner/work/typing/10x-typing.docs" 2>/dev/null)"
! grep -q 'WARNING: step 10x-typing:' "$tmp/out" ||
  fail "a step whose 3rd typed document has 30 planned versions warned: $(grep 'WARNING: step 10x-typing:' "$tmp/out")"
grep -qxF -- "typing-10x-typing /work/browsertype -url http://dispatch.$ns.svc:8766 -identity-header X-Dispatch-User -person browsertype -artifacts-file /work/typing/10x-typing.docs -peers 3 -rate 2.5 -duration 8810s -seed 1 -protect Revision token" \
  "$fake/runner-starts" || fail "browsertype did not start with the step's flags: $(grep '^typing-' "$fake/runner-starts")"
bt_start=$(grep -F 'typing-10x-typing /work/browsertype ' "$fake/runner-starts")
{ [[ $bt_start != *-token-file* ]] && [[ $bt_start != *-session* ]]; } ||
  fail "browsertype still starts with the agent token's flags: $bt_start"
[[ $bt_start == *" -person browsertype "* ]] || fail "browsertype's start line names no -person: $bt_start"
# shellcheck disable=SC2016 # the runner script an older cluster.sh wrote the token with
! grep -qF 'cat >"$1/token"' "$fake/kubectl.log" ||
  fail "a kubectl call of the typing path wrote a token into the runner: $(grep -F 'cat >"$1/token"' "$fake/kubectl.log" | tail -n1)"
[ ! -e "$fake/runner/work/typing/token" ] ||
  fail "the typing path left a token in the runner: $(cat "$fake/runner/work/typing/token")"
grep -E 'browsertype|/work/typing|sh typing-' "$fake/kubectl.log" >"$tmp/typing-calls" || fail "kubectl.log holds no browsertype call"
! grep -qF -- "$dispatch_token" "$tmp/typing-calls" || fail "a browsertype kubectl call carries the agent token on its command line"
job_credentials step-10x-typing
! grep -q '^typing-' "$fake/runner-credentials" ||
  fail "a browsertype job was given the copy's credentials: $(grep '^typing-' "$fake/runner-credentials")"
! grep -rqF -- "$dispatch_token" "$tdir" || fail "a file under the step directory holds the agent token: $(grep -rlF -- "$dispatch_token" "$tdir")"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "step --typing printed the agent token"
docs_at=$(line_of 'runner:/work/typing/10x-typing.docs') bt_at=$(line_of 'sh typing-10x-typing /work/browsertype ') lg_at=$(line_of ' sh step-10x-typing ')
so_at=$(line_of '/work/envoy-dispatch stored-order' last) kill_at=$(line_of 'kill -TERM' last)
grep -n -- 'kill -TERM' "$fake/kubectl.log" | tail -n1 | grep -qF 'sh typing-10x-typing' || fail "the SIGTERM did not go to typing-10x-typing"
((docs_at < bt_at && bt_at < lg_at && lg_at < so_at && so_at < kill_at)) ||
  fail "the order is not the document list, browsertype, loadgen, stored-order, SIGTERM (kubectl.log lines $docs_at, $bt_at, $lg_at, $so_at, $kill_at)"
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log")
[ "${#so_calls[@]}" = 2 ] ||
  fail "a typing step ran ${#so_calls[@]} stored-order commands, not the typed documents' and then every document's: $(printf '%s\n' "${so_calls[@]}")"
mapfile -t want_docs_a <<<"$want_docs"
typed_args=$(printf -- ' --artifact %s' "${want_docs_a[@]}")
[[ ${so_calls[0]} == *" sh 7200 2026-10-28T10:00:00Z$typed_args" ]] ||
  fail "the first stored-order call is not the typed documents' within the bound: ${so_calls[0]}"
{ [[ ${so_calls[1]} =~ \ sh\ ([0-9]+)\ 2026-10-28T10:00:00Z$ ]] && ((BASH_REMATCH[1] > 0 && BASH_REMATCH[1] <= 7200)); } ||
  fail "the second stored-order call is not the run over every document within what is left of the bound: ${so_calls[1]}"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$tdir/stored-order-typed.txt" ||
  fail "stored-order-typed.txt does not hold the typed call's output: $(cat "$tdir/stored-order-typed.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null}' \
  "$tdir/stored-order-typed.json" >/dev/null || fail "the typed call's stored-order-typed.json is wrong: $(cat "$tdir/stored-order-typed.json" 2>/dev/null)"
grep -qF 'step 10x-typing: stored-order over the 3 typed documents (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2' "$tmp/out" ||
  fail "the typed stored-order call printed no line of its own"
grep -qx 'artifact=a peer=1 sent=38 skipped=0 errors=0 error=""' "$tdir/browsertype.txt" || fail "browsertype.txt does not hold browsertype's output"
jq -e --arg c "$commit_bt" --argjson d "$(jq -Rn '[inputs]' <<<"$want_docs")" \
  --argjson p "$(jq -nc --args '{($ARGS.positional[0]): 60, ($ARGS.positional[1]): 40, ($ARGS.positional[2]): 30}' "${want_docs_a[@]}")" \
  '. == {commit: $c, docs: $d, planned_versions: $p, peers: 3, rate: 2.5, exit: 0, sent: 78, skipped: 1, errors: 0}' "$tdir/browsertype.json" >/dev/null ||
  fail "browsertype.json is wrong: $(cat "$tdir/browsertype.json")"
grep -qF 'step 10x-typing: browsertype exit 0: sent=78 skipped=1 errors=0' "$tmp/out" || fail "step --typing did not print browsertype's sums"
[ ! -f "$tdir/step-failed.json" ] || fail "a typing step was marked failed: $(cat "$tdir/step-failed.json")"

FAKE_TYPING_RC=1 FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing-err 10 --duration 1m --typing
((RC == 0)) || fail "step --typing with a peer error exited $RC"
grep -qF 'WARNING: step 10x-typing-err: typed document number 20 has 0 planned versions, under the 10 versions INFRA-707'"'"'s acceptance 2 needs of every typed document (loadgen plan-docs named 5 documents of --typing-docs 20); the step runs on' "$tmp/out" ||
  fail "a step whose 20th typed document has no planned version did not warn: $(grep WARNING "$tmp/out")"
grep -q '^typing-10x-typing-err .* -peers 2 -rate 5 ' "$fake/runner-starts" || fail "step --typing's defaults are not 2 peers at 5 keystrokes/s"
jq -e '.exit == 1 and .errors == 1 and .sent == 78 and (.docs | length) == 5 and (.planned_versions | length) == 5
  and .planned_versions["20000000-0000-4000-8000-000000000005"] == 7' "$run_dir/steps/10x-typing-err/browsertype.json" >/dev/null ||
  fail "browsertype.json with a peer error is wrong: $(cat "$run_dir/steps/10x-typing-err/browsertype.json")"

FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare for the typing replay exited $RC"
run_cluster replay --namespace "$ns" r16-typing --to 5m --typing --typing-docs 2
((RC == 0)) || fail "replay --typing exited $RC"
grep -qF -- "-d dispatch -v ON_ERROR_STOP=1 -At -c select logged_id, local_id from public.loadtest_replay_ids where kind = 'artifact'" "$fake/kubectl.log" ||
  fail "replay --typing did not read public.loadtest_replay_ids from database dispatch"
jq -e --arg a "$typing_l1" --arg b "$typing_l2" '.docs == [$a, $b] and .exit == 0 and .planned_versions == null' "$run_dir/steps/r16-typing/browsertype.json" >/dev/null ||
  fail "replay --typing did not type into the 2 documents the window writes most, with no planned versions: $(cat "$run_dir/steps/r16-typing/browsertype.json")"
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log" | tail -n2)
[[ ${so_calls[0]} == *" --artifact $typing_l1 --artifact $typing_l2" && ${so_calls[1]} != *--artifact* ]] ||
  fail "replay --typing did not run the typed documents' stored-order call first: $(printf '%s\n' "${so_calls[@]}")"
bt_at=$(line_of 'sh typing-r16-typing /work/browsertype ') lg_at=$(line_of ' sh replay-r16-typing ') kill_at=$(line_of 'kill -TERM' last)
so_at=$(line_of '/work/envoy-dispatch stored-order' last)
((bt_at < lg_at && lg_at < so_at && so_at < kill_at)) || fail "replay --typing's order is not browsertype, loadgen, stored-order, SIGTERM"

run_cluster step --namespace "$ns" plain 1 --duration 1m
((RC == 0)) || fail "step plain exited $RC"
{ [ ! -e "$run_dir/steps/plain/browsertype.json" ] && ! grep -q '^typing-plain ' "$fake/runner-starts"; } || fail "a step without --typing ran browsertype"
run_cluster collect --namespace "$ns"
((RC == 0)) || fail "collect of the typing run exited $RC"
grep -qF "built from commit $commit_bt" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md does not name the browsertype commit"
sed -n '/^| --- /,$p' "$run_dir/STORED-ORDER.md" | tail -n +2 | awk -F' [|] ' '{ print $1 " " $(NF - 6) " " $NF }' >"$tmp/typing-column"
printf '%s\n' '| 10x-typing 2 78 |' '| 10x-typing-err 2 78 |' '| r16-typing 2 78 |' '| plain none none |' | diff -u - "$tmp/typing-column" >&2 ||
  fail "STORED-ORDER.md's typed documents and typing columns are not each step's typed count and sent updates, or none"
[ "$(logged_steps 'curves -out')" = plain ] || fail "collect's curves took a typing step: '$(logged_steps 'curves -out')'"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the typing run exited $RC"
pass "up --browsertype-commit builds browsertype; step and replay --typing start it before loadgen as people (-identity-header, -person, no token anywhere), type into the documents their own writes plan the most versions for, stop it after the stored-order commands, and record browsertype.txt and browsertype.json; a peer error is no step failure; collect's STORED-ORDER.md has the typed and typing columns and its curves leave typing steps out"
}

part_open_docs() {


local mix run job dispatch_token mark odir create_line delete_line copy_at start want
mix=$here/../open-docs-2026-11-30.json
export FAKE_FAST_SLEEP="1 10"
job_doc() { awk '/^# drive\.yaml:/ { doc = ""; on = 1 } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml"; }
job_at() { awk -v w="$1" '$1 == w { v = $2 } END { print v }' "$fake/drive-job.log" 2>/dev/null; }
od_line() {
  local n
  n=$(awk -v m="$1" -v p="$2" 'NR > m && index($0, p) { n = NR } END { if (n) print n }' "$fake/kubectl.log")
  [ -n "$n" ] || fail "kubectl.log has no '$2' after line $1"
  printf '%s\n' "$n"
}
# shellcheck disable=SC2329 # wait_for calls it by name
no_drive_secrets() { ! compgen -G "$fake/drive/work/secrets/drive.*" >/dev/null; }

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-open-docs
LOADTEST_BILLING_LABEL_KEY=$billing_label_key OMP_SESSION_ID=$session_id DISPATCH_SESSION_ID=other-session \
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-memory 21Gi --attribute-spend
((RC == 0)) || fail "up --dispatch-memory 21Gi exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
applied=$(cat "$fake/applied.yaml" "$fake/created.yaml") || fail "up produced no manifests to check for billing"
[ "$(pod_sessions <<<"$applied" | LC_ALL=C sort)" = "$(pods_with "\"$session_id\"")" ] ||
  fail "up did not label each pod template and the bare runner with the selected session"
jq -e --arg key "$billing_label_key" --arg session "$session_id" \
  '.billing_label_key == $key and .session == $session' "$run_dir/state.json" >/dev/null ||
  fail "up did not record the billing key and originating session"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$run"
  mapfile -t values < <(manifest_values)
  job=$(render_manifest "$here/manifests/drive.yaml" "${values[@]}" DRIVE_DEADLINE=5400) || fail "drive.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$job" || fail "drive.yaml keeps a placeholder once rendered: $job"
  for want in 'apiVersion: batch/v1' 'kind: Job' '  name: drive' "  namespace: $ns" '  backoffLimit: 0' '  activeDeadlineSeconds: 5400' \
    '      restartPolicy: Never' '      automountServiceAccountToken: false' '      enableServiceLinks: false' \
    "          image: $(state .images.runner)" '          command: [sleep, "5400"]' '              mountPath: /work' '          emptyDir:'; do
    grep -qxF -- "$want" <<<"$job" || fail "drive.yaml renders no line '$want': $job"
  done
  for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
    "\"$billing_label_key\": \"$session_id\""; do
    [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "drive.yaml does not label both the Job and its pod with '$want': $job"
  done
  { [ "$(grep -cxF '              cpu: "4"' <<<"$job")" = 2 ] && [ "$(grep -cxF '              memory: 8Gi' <<<"$job")" = 2 ] &&
    [ "$(grep -cxF '              ephemeral-storage: 5Gi' <<<"$job")" = 2 ]; } ||
    fail "drive.yaml's container does not request and limit 4 CPU, 8Gi and 5Gi of ephemeral storage: $job"
  for bad in 0 9x; do
    refusal=$( (render_manifest "$here/manifests/drive.yaml" "${values[@]}" "DRIVE_DEADLINE=$bad") 2>&1) &&
      fail "drive.yaml rendered a deadline of '$bad'"
    [[ $refusal == *"DRIVE_DEADLINE value '$bad' is not a valid drive_deadline"* ]] ||
      fail "the refusal of a deadline of '$bad' does not name it: $refusal"
  done
)
pass "drive.yaml renders a batch/v1 Job of the run's labels on the Job and its pod, the runner's image, backoffLimit 0, the deadline as activeDeadlineSeconds and its container's sleep, 4 CPU / 8Gi request = limit and /work an emptyDir; a deadline of another shape is refused"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")

cp -- "$run_dir/state.json" "$tmp/attributed-state.json"
(umask 077 && jq 'del(.billing_label_key)' "$run_dir/state.json" >"$tmp/legacy-drive-state.json") &&
  mv -- "$tmp/legacy-drive-state.json" "$run_dir/state.json"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster open-docs --namespace "$ns" od-missing-key --multiple 2
[[ $RC == 1 ]] && grep -qF 'already attributes spend and requires LOADTEST_BILLING_LABEL_KEY' "$tmp/out" ||
  fail "open-docs did not require a deployment key for the legacy run"
awk -v start="$mark" 'NR > start && $3 ~ /^(apply|create|delete|scale)$/ { changed = 1 } END { exit changed }' "$fake/kubectl.log" ||
  fail "open-docs changed the copy before refusing to drop legacy attribution"
[ ! -e "$run_dir/steps/od-missing-key" ] || fail "open-docs started the step before validating billing"
mv -- "$tmp/attributed-state.json" "$run_dir/state.json"
pass "open-docs refuses a missing legacy billing key before resetting the copy"

mark=$(wc -l <"$fake/kubectl.log")
odir=$run_dir/steps/od-pass
OMP_SESSION_ID=other-session LOADTEST_BILLING_LABEL_KEY=other.example/session FAKE_DRIVE_SAMPLED=$odir/drive-cgroup.jsonl \
  run_cluster open-docs --namespace "$ns" od-pass --multiple 2 --warmup 1m --duration 2m --updates-per-minute 0.5
((RC == 0)) || fail "open-docs od-pass exited $RC"
[ ! -e "$odir/step-failed.json" ] || fail "a drive that ended on its own left a step failure: $(cat "$odir/step-failed.json")"
job=$(job_doc)
for want in 'kind: Job' '  activeDeadlineSeconds: 1980' '          command: [sleep, "1980"]'; do
  grep -qxF -- "$want" <<<"$job" || fail "open-docs created no Job of the drive's deadline (1m + 2m + 30 min) with '$want': $job"
done
for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
  "\"$billing_label_key\": \"$session_id\""; do
  [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "the drive's Job and its pod do not both carry '$want': $job"
done
[ "$(pod_sessions <<<"$job")" = "Job/drive \"$session_id\"" ] ||
  fail "open-docs did not label the drive's pod with the originating session"
create_line=$(job_at create) delete_line=$(job_at delete)
((mark < create_line && create_line < delete_line)) || fail "open-docs did not create the drive's Job and then delete it (kubectl.log lines $create_line, $delete_line)"
grep -qxF -- "-n $ns cp $run_dir/loadgen drive-x7k2p:/work/loadgen -c drive" "$fake/kubectl.log" ||
  fail "open-docs did not copy the run's loadgen into the drive's pod"
cmp -s -- "$mix" "$fake/drive/work/open-docs-2026-11-30.json" || fail "open-docs did not copy the reading file into the drive's pod"
start=$(awk -v m="$mark" 'NR > m && index($0, " exec -i drive-x7k2p -c drive -- sh -c ") && index($0, "/work/loadgen open-docs ")' "$fake/kubectl.log" | tail -n1)
want=" sh (/work/secrets/drive\\.[0-9a-f]{16}) /work/loadgen open-docs -url http://dispatch\\.$ns\\.svc:8766 -multiple 2 -mix /work/open-docs-2026-11-30\\.json -project LGD -token-file (/work/secrets/drive\\.[0-9a-f]{16})/dispatch-token -warmup 1m -duration 2m -updates-per-minute 0\\.5 -out /work/out$"
{ [[ $start =~ $want ]] && [ "${BASH_REMATCH[1]}" = "${BASH_REMATCH[2]}" ]; } ||
  fail "open-docs did not start loadgen open-docs in the drive's pod, on an exec given its standard input, with the drive's flags and its token's file in the directory that start claims: $start"
grep -qxF -- "600 700 $dispatch_token" "$fake/drive-credentials" ||
  fail "the drive did not read the copy's Dispatch agent token from a file of mode 600 in a directory of mode 700: $(cat "$fake/drive-credentials" 2>/dev/null)"
! grep -qF -- "$dispatch_token" "$fake/kubectl.log" || fail "a kubectl call carries the copy's Dispatch agent token as an argument: $(grep -F -- "$dispatch_token" "$fake/kubectl.log" | head -n1)"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "open-docs printed the copy's Dispatch agent token"
! grep -rqF -- "$dispatch_token" "$odir" || fail "a file of the step directory holds the copy's Dispatch agent token: $(grep -rlF -- "$dispatch_token" "$odir")"
wait_for "the drive's token directory to be removed once the drive ended" no_drive_secrets
cmp -s -- "$fake/drive/work/out/open-docs.json" "$odir/open-docs.json" || fail "open-docs did not copy the drive's report back"
grep -qx 'open-docs: holding 70 documents, 98 sockets' "$odir/open-docs.log" || fail "open-docs did not copy the drive's log back: $(cat "$odir/open-docs.log" 2>/dev/null)"
copy_at=$(od_line "$mark" "exec drive-x7k2p -c drive -- cat /work/out/open-docs.json")
((copy_at < delete_line)) || fail "the drive's report was read (kubectl.log line $copy_at) after its Job was deleted (line $delete_line)"
pass "open-docs creates the drive's Job with the run's labels and the session, copies loadgen and the reading file into its pod, gives it the token on an exec's standard input (a file of mode 600 in a directory of mode 700, removed once the drive ends) and never as an argument, starts loadgen open-docs with the drive's flags, and copies the report and log back before it deletes the Job"

odir=$run_dir/steps/od-failed
FAKE_DRIVE_RC=1 run_cluster open-docs --namespace "$ns" od-failed --multiple 1
grep -qxF 'verdict: PASS' "$odir/judge.txt" || fail "the judge of the failed drive does not pass: $(cat "$odir/judge.txt" 2>/dev/null)"
jq -e '.reasons | map(select(.kind == "open_docs" and (.detail | contains("exit status 1")))) | length == 1' "$odir/step-failed.json" >/dev/null ||
  fail "a drive that failed is no failure of the step: $(cat "$odir/step-failed.json" 2>/dev/null)"
[[ $RC == 1 ]] || fail "open-docs exited $RC for a drive that failed, beside a judge that passes"
pass "open-docs exits 1 where the step failed, though the judge passes"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the drive's run exited $RC"
unset FAKE_FAST_SLEEP
}
part_units() {

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  RUN_DIR=$tmp/seed-guards
  STATE=$RUN_DIR/state.json
  NS=$ns RUN=seed-guards
  mkdir -p -- "$RUN_DIR/logs" "$RUN_DIR/replay/bundle"
  echo '{}' >"$RUN_DIR/replay/bundle/bundle.meta.json"
  local_trace=$RUN_DIR/actions
  deployed=1111111111111111111111111111111111111111
  redeployed=2222222222222222222222222222222222222222
  current_ledger='[114,20261101182501,20261109120100,20261117100016,20261124011834,20261201082431,20261203101734,20261204124952,20261205103102,20261206010102,20261206095644,20261225111033]'
  creator_gap='[114,20261206095644,20261225111033]'
  seed_ledger=$current_ledger
  databases='dispatch_seed dispatch_replay'
  existence_answers=()

  deploy() { printf '{"dispatch_commit":"%s"}\n' "$1" >"$STATE"; }
  build_holds() {
    printf 'packages/envoy/internal/dispatch/store/migrations/%s_fixture.up.sql\n' "${@:2}" >"$fake/git-trees/$1"
  }
  unexpected_sql() {
    printf '%s\n' "$*" >>"$RUN_DIR/unexpected-sql"
    return 1
  }
  read_existence() {
    local name=$1 count=0 reads answer
    printf '%s\n' "$name" >>"$RUN_DIR/existence-reads"
    if ((${#existence_answers[@]} == 0)); then
      [[ " $databases " != *" $name "* ]] || count=1
      printf '%s\n' "$count"
      return 0
    fi
    reads=$(wc -l <"$RUN_DIR/existence-reads")
    answer="${existence_answers[reads - 1]-|1}"
    printf '%s\n' "${answer%|*}"
    return "${answer##*|}"
  }
  psql_at() {
    local db=$1 sql=$2 name
    if [ "$db" = postgres ] && [[ $sql == "select count(*) from pg_database where datname = '"*"'" ]]; then
      name=${sql#*\'}
      read_existence "${name%\'}"
      return
    fi
    [[ " $databases " == *" $db "* ]] || unexpected_sql "$db: $sql" || return 1
    case $sql in
      "select coalesce(json_agg(version order by version), '[]'::json) from public.schema_migrations") printf '%s\n' "$seed_ledger" ;;
      'select max(version) from schema_migrations') jq max <<<"$seed_ledger" ;;
      *) unexpected_sql "$db: $sql" ;;
    esac
  }
  stop_copy() { printf 'stop\n' >>"$local_trace"; }
  psql_write() { [ "$1" != postgres ] || printf 'write %s\n' "$2" >>"$local_trace"; }
  start_copy() { printf 'start\n' >>"$local_trace"; }
  find_pod() { :; }
  nats_purge() { :; }
  kv_replicas() { echo '{}'; }
  replay_checksum() { echo '{}'; }
  use_run() { :; }
  require_own_issuer() { :; }
  image_for_commit() { echo image; }
  ensure_daemons() { printf 'daemons\n' >>"$local_trace"; }
  scale_to() { printf 'scale\n' >>"$local_trace"; }
  apply_manifest() { printf 'apply\n' >>"$local_trace"; }
  wait_dispatch_healthy() { exit 0; }
  put_loadgen() { printf 'loadgen\n' >>"$local_trace"; }
  container_snapshot() { exit 0; }
  replay_get_bundle() { printf 'download\n' >>"$local_trace"; }
  replay_fetch_parts() { printf 'download-seed\n' >>"$local_trace"; }

  run_guarded() {
    : >"$local_trace"
    : >"$RUN_DIR/existence-reads"
    isolated "$@" 2>"$RUN_DIR/error"
  }
  accepts() {
    local what=$1 want=$2
    run_guarded "${@:3}"
    ((ISOLATED_RC == 0)) || fail "$what was refused: $(<"$RUN_DIR/error")"
    [ "$(<"$local_trace")" = "$want" ] || fail "$what did not run exactly its own actions: $(<"$local_trace")"
  }
  refuses() {
    local what=$1 want=$2
    run_guarded "${@:3}"
    ((ISOLATED_RC != 0)) || fail "$what was accepted"
    [ ! -s "$local_trace" ] || fail "$what changed the copy before its refusal: $(<"$local_trace")"
    grep -qF -- "$want" "$RUN_DIR/error" || fail "the refusal of $what does not say '$want': $(<"$RUN_DIR/error")"
  }
  reset_actions() {
    printf '%s\n' stop 'write drop database if exists dispatch with (force)' "write create database dispatch template $1" start
  }

  deploy "$deployed"
  build_holds "$deployed" 114 20261101182501 20261206095644 20261225111033
  accepts 'a compatible reset' "$(reset_actions dispatch_seed)" reset_copy "$RUN_DIR/reset.json"
  seed_ledger=$creator_gap
  refuses 'a reset with a creator gap below the highest migration' 20261101182501 reset_copy "$RUN_DIR/refused.json"
  seed_ledger=error
  refuses 'a reset with an unreadable ledger' 'invalid schema_migrations ledger' reset_copy "$RUN_DIR/unreadable.json"
  seed_ledger='[1,114]'
  build_holds "$deployed" 1 114
  accepts 'a reset of a matching old build and seed' "$(reset_actions dispatch_seed)" reset_copy "$RUN_DIR/old.json"

  redeploy() { cmd_redeploy --namespace "$ns" --dispatch-commit "$redeployed"; }
  build_holds "$redeployed" 114 20261101182501 20261206095644 20261225111033
  seed_ledger=$creator_gap
  refuses 'a redeploy to a build that holds a creator the seed lacks' 20261101182501 redeploy
  seed_ledger=$current_ledger
  for answer in '|1' '1|1' '|0' 'f|0' '2|0' $'1\n1|0'; do
    existence_answers=("$answer" '1|0' '1|0')
    refuses "a redeploy whose seed lookup answers '$answer'" 'holds database dispatch_seed' redeploy
    [ "$(state .dispatch_commit)" = "$deployed" ] || fail "a redeploy whose seed lookup answers '$answer' changed the recorded commit"
  done
  databases=''
  existence_answers=('0|0' '1|0')
  accepts 'a redeploy of a copy with no seed' $'daemons\nscale\napply\nstart' redeploy
  [ "$(state .dispatch_commit)" = "$redeployed" ] || fail 'a redeploy of a copy with no seed did not record its commit'
  databases='dispatch_seed dispatch_replay'
  deploy "$deployed"
  existence_answers=('1|0')
  accepts 'a redeploy of a copy with a compatible seed' $'daemons\nscale\napply\n'"$(reset_actions dispatch_seed)" redeploy
  [ "$(state .dispatch_commit)" = "$redeployed" ] || fail 'a redeploy of a copy with a compatible seed did not record its commit'
  existence_answers=('|1')
  refuses 'a seed whose template lookup fails' 'holds database dispatch_seed' seed_run
  refuses 'a reset whose template lookup fails' 'holds database dispatch_seed' reset_copy "$RUN_DIR/unread.json"
  existence_answers=('0|0')
  refuses 'a reset of a copy with no seed' 'cluster.sh seed first' reset_copy "$RUN_DIR/absent.json"
  existence_answers=()

  replay_seed_at() { printf '{"seed":{"migration":%s,"dump_sha256":"old"}}\n' "$1" >"$RUN_DIR/manifest.json"; }
  cached_prepare() { replay_prepare_run "$RUN_DIR/manifest.json" ''; }
  replay_step() { run_replay "$1" 0 39m replay; }
  restored_prepare() {
    rm -f -- "$RUN_DIR/replay-prepared.json"
    replay_get_bundle() { REPLAY_BUNDLE_VERIFIED='{}'; }
    replay_fetch_parts() { REPLAY_PARTS=("$RUN_DIR/manifest.json"); }
    postgres_exec() { [[ " $* " != *' -i '* ]] || cat >/dev/null; }
    kube_for() { printf 'old  dump\n'; }
    replay_prepare_move_ids() {
      printf 'checked\n' >>"$local_trace"
      exit 0
    }
    cached_prepare
  }
  replay_prepared() { printf '{"seed_dump_sha256":"old"}\n' >"$RUN_DIR/replay-prepared.json"; }
  restore_actions=$(printf '%s\n' daemons stop 'write drop database if exists dispatch_replay with (force)' \
    'write drop database if exists dispatch with (force)' 'write create database dispatch')
  replay_actions=$'daemons\nloadgen\n'$(reset_actions dispatch_replay)
  deploy "$deployed"
  existence_answers=()

  build_holds "$deployed" 114 20261101182501
  seed_ledger=$current_ledger
  replay_seed_at 114
  replay_prepared
  refuses 'a replay manifest below a creator the build holds' 20261101182501 cached_prepare
  replay_seed_at 20261225111033
  seed_ledger='[1,114]'
  refuses 'a replay template that lacks a creator its high manifest migration covers' 20261101182501 cached_prepare
  seed_ledger=$current_ledger
  existence_answers=('|1')
  refuses 'a replay-prepare whose template lookup fails' 'holds database dispatch_replay' cached_prepare
  existence_answers=()

  accepts 'a current build on a cached replay template' '' cached_prepare
  accepts 'a replay of a current build' "$replay_actions" replay_step current
  databases=dispatch
  accepts 'a current build on a restored replay seed' "$restore_actions"$'\nchecked' restored_prepare
  seed_ledger=$creator_gap
  run_guarded restored_prepare
  ((ISOLATED_RC != 0)) || fail 'replay-prepare took a restored seed that lacks a creator the build holds'
  [ "$(<"$local_trace")" = "$restore_actions" ] || fail "replay-prepare went on after it refused a restored seed: $(<"$local_trace")"
  grep -qF 20261101182501 "$RUN_DIR/error" || fail "replay-prepare's refusal of a restored seed does not name the creator it lacks: $(<"$RUN_DIR/error")"
  seed_ledger=$current_ledger
  databases='dispatch_seed dispatch_replay'
  replay_prepared

  build_holds "$deployed" 1 114
  seed_ledger='[1,114]'
  replay_seed_at 114
  accepts 'a matching old build on its cached replay template' '' cached_prepare
  accepts 'a replay of a matching old build and seed' "$replay_actions" replay_step old
  seed_ledger=error
  refuses 'an old build on a replay template with an unreadable ledger' 'invalid schema_migrations ledger' cached_prepare
  refuses 'a replay of an old build on a template with an unreadable ledger' 'invalid schema_migrations ledger' replay_step old-unreadable
  seed_ledger='[1,114]'
  databases=dispatch
  accepts 'a matching old build on its restored replay seed' "$restore_actions"$'\nchecked' restored_prepare
  databases='dispatch_seed dispatch_replay'
  replay_prepared
  rm -- "$fake/git-trees/$deployed"
  refuses 'a replay-prepare for a build whose migrations cannot be read' "$deployed" cached_prepare
  refuses 'a replay of a build whose migrations cannot be read' "$deployed" replay_step unread
  existence_answers=('0|0')
  refuses 'a seed by a build whose migrations cannot be read' "$deployed" seed_run
  existence_answers=()
  printf '%s\n' packages/envoy/go.mod packages/envoy/internal/dispatch/store/migrations/README.md >"$fake/git-trees/$deployed"
  refuses 'a replay-prepare for a build with no migrations' 'migration set' cached_prepare
  refuses 'a replay of a build with no migrations' 'migration set' replay_step no-migrations
  for name in old-unreadable unread no-migrations; do
    [ ! -e "$RUN_DIR/steps/$name" ] || fail "the refused replay $name left a step directory"
  done
  [ ! -s "$RUN_DIR/unexpected-sql" ] || fail "a guard read something else: $(<"$RUN_DIR/unexpected-sql")"

  : >"$local_trace"
  owned=false
  copy_is_ours() { "$owned"; }
  clock=0
  now() { echo "$clock"; }
  sleep() { clock=$((clock + 3)); }
  psql_at() { echo 1; }
  psql_write() { printf 'write %s\n' "$2" >>"$local_trace"; }
  rolled=1
  kube() {
    case "$1 $2" in
      'get deployment') jq -n --arg run "$RUN" '{metadata: {labels: {"dispatch-loadtest/run": $run}}, spec: {template: {spec: {containers: [{name: "envoy-dispatch", resources: {}}]}}}}' ;;
      'get job') echo '{"status":{"conditions":[{"type":"Complete","status":"True"}]}}' ;;
      'delete job') ;;
      'create -f') printf 'step\n' >>"$local_trace" ;;
      'scale deployment') printf 'scale\n' >>"$local_trace" ;;
      'rollout status') return "$rolled" ;;
      *) fail "unexpected rollout action: $*" ;;
    esac
  }
  if (replay_prepare_start_dispatch 3) 2>"$RUN_DIR/error"; then fail 'rollout ignored the ownership guard'; fi
  [ ! -s "$local_trace" ] || fail 'rollout scaled an unowned deployment'
  owned=true
  if (replay_prepare_start_dispatch 3) 2>"$RUN_DIR/error"; then fail 'rollout ignored its deadline'; fi
  [[ $(<"$local_trace") == $'step\nscale' ]] || fail 'failed rollout ran a repair or restarted a pod'
  grep -qF 'not ready within 3 s' "$RUN_DIR/error" || fail 'rollout failure omitted its deadline'
  : >"$local_trace"
  rolled=0
  replay_prepare_start_dispatch 3
  [[ $(<"$local_trace") == $'step\nscale' ]] || fail 'successful rollout did not scale once'
)
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  RUN_DIR=$tmp/all-seed-guards
  STATE=$RUN_DIR/state.json
  mkdir -p -- "$RUN_DIR"
  local_trace=$RUN_DIR/actions
  : >"$local_trace"
  printf '{"dispatch_commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}\n' >"$STATE"
  commit_migration_versions() { printf '114\n20261101182501\n'; }
  up_run() { :; }
  seed_run() { :; }
  run_series() { :; }
  pack_phase() { :; }
  run_step_logged() { :; }
  resize_postgres() { :; }
  collect_run() { :; }
  down_run() { :; }
  run_replay_logged() { printf 'replay\n' >>"$local_trace"; }
  replay_get_bundle() { printf 'download\n' >>"$local_trace"; }
  replay_fetch_parts() { printf 'download-seed\n' >>"$local_trace"; }
  jq '.seed.migration = 114' "$seeded" >"$RUN_DIR/default.json"
  trap - EXIT
  cmd_all --namespace "$ns" --profile quick --manifest "$RUN_DIR/default.json" 2>"$RUN_DIR/notes"
  trap - EXIT
  [ ! -s "$local_trace" ] || fail 'all downloaded the default seed or ran a replay'
  grep -qF 'skipped phase replay r16' "$RUN_DIR/notes" && grep -qF 'skipped phase replay r4' "$RUN_DIR/notes" ||
    fail 'all did not report both default replay skips'
)
pass "seed lookups and creator membership are checked before reset, redeploy, seed and replay change the copy, and matching old builds still reset and replay"

for case_ in fail shape; do
  reset_fake
  if [ "$case_" = fail ]; then
    FAKE_LOADGEN_FAIL=oidc-mint run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint failed, so the copy has no token issuer for its listener"
  else
    FAKE_MINT_TOKEN=not-a-token run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint answered no P-256 key id, point and token of the shapes the copy's issuer serves"
    ! grep -qF not-a-token "$tmp/out" || fail "up's refusal of the minted token repeats it"
  fi
  ((RC == 1)) || fail "up with a mint that $case_ exited $RC, not 1"
  grep -qF "$want" "$tmp/out" || fail "up's refusal of a mint that $case_ does not say: $want"
  ! grep -q "^-n $ns apply " "$fake/kubectl.log" && [ ! -s "$fake/applied.yaml" ] || fail "up applied a manifest after a mint that $case_"
  mint_run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
  [ -d "$mint_run_dir/tmp" ] && [ -z "$(find "$mint_run_dir/tmp" -name 'account-token.*')" ] ||
    fail "up left the file for Dispatch's minted token in $mint_run_dir/tmp after a mint that $case_"
  run_cluster down --namespace "$ns"
  ((RC == 0)) || fail "down after the up whose mint $case_ exited $RC"
done
pass "up stops before any manifest when loadgen oidc-mint fails or answers a token of another shape, leaving no answer file"


(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  digest=sha256:$(printf '%064d' 7)
  values=(NAMESPACE=loadtest RUN_ID=lt-20261028t120000-abcd STORAGE_CLASS=premium-rwo
    "OIDC_ISSUER=http://oidc-issuer.$ns.svc:8080"
    "ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest" "LISTENER_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest"
    "PG_IMAGE=mirror.gcr.io/pgvector/pgvector@$digest" "SOCAT_IMAGE=mirror.gcr.io/alpine/socat@$digest"
    "RUNNER_IMAGE=mirror.gcr.io/library/debian@$digest")
  mapfile -t -O "${#values[@]}" values < <(pg_tier 16 60 | jq -r '"PG_TIER=\(.tier)", "PG_CPU=\(.cpu)", "PG_MEMORY=\(.memory)",
    (.settings | to_entries[] | "PG_\(.key | ascii_upcase)=\(.value)")')
  values+=(PG_VOLUME=100Gi DISPATCH_MEMORY=32Gi
    "PG_PASSWORD=$(random_hex 24)" "DISPATCH_TOKEN=$(random_hex 32)" "LISTENER_TOKEN=$(random_hex 32)" "SIGNING_KEY=$(random_hex 32)"
    "ACCOUNT_JWT=fake-jose-header.fake-claims.fake-signature" "OIDC_KEY_ID=$(printf 'k%.0s' {1..43})"
    "OIDC_KEY_X=$(printf 'x%.0s' {1..43})" "OIDC_KEY_Y=$(printf 'y%.0s' {1..43})")
  manifests=("$MANIFESTS"/*.yaml "$MANIFESTS"/*.yaml.tmpl)
  values+=(DRIVE_DEADLINE=5400)
  attributed=("${values[@]}" "BILLING_LABEL_KEY=$billing_label_key" "OMP_SESSION=$session_id")
  grep -q 'shared_buffers=20480MB' <(render_manifest "$MANIFESTS/postgres.yaml" "${attributed[@]}") ||
    fail "postgres.yaml does not carry db-custom-16-61440's shared_buffers"
  render_all() {
    local m
    for m in "${manifests[@]}"; do
      render_manifest "$m" "$@" || return 1
      printf -- '---\n'
    done
  }
  rendered=$(render_all "${attributed[@]}") || fail "the manifests did not render with a billing key and session"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$rendered" || fail "a manifest keeps a placeholder once rendered"
  if grep -E '^[[:space:]]*image:' <<<"$rendered" | grep -vqE '@sha256:[0-9a-f]{64}$'; then
    fail "a manifest names an image not by digest"
  fi
  expected=$(printf '%s\n' "$(pods_with "\"$session_id\"")" "Job/drive \"$session_id\"" | LC_ALL=C sort)
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$expected" ] ||
    fail "the pod templates do not all carry the billing label: $(pod_sessions <<<"$rendered")"
  [ "$(grep -cF -- ": \"$session_id\"" <<<"$rendered")" = 9 ] ||
    fail "billing label count differs from eight pods plus the drive Job"
  expected=$(printf '%s\n' "$(pods_with -)" 'Job/drive -' | LC_ALL=C sort)
  for billing in omitted empty; do
    input=("${values[@]}" "OMP_SESSION=$session_id")
    if [[ $billing == empty ]]; then input+=(BILLING_LABEL_KEY=); fi
    rendered=$(render_all "${input[@]}") || fail "the manifests did not render with an $billing billing key"
    [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$expected" ] &&
      ! grep -qF -- ": \"$session_id\"" <<<"$rendered" ||
      fail "a manifest got a billing label with an $billing key"
  done
  grep -qxF '    "123": "123"' <(render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" BILLING_LABEL_KEY=123 OMP_SESSION=123) ||
    fail "runner.yaml does not write a billing key or value of digits in double quotes"
  (render_manifest "$MANIFESTS/runner.yaml" "${attributed[@]}" "OMP_SESSION=$(printf 'a%.0s' {1..63})") >/dev/null 2>&1 ||
    fail "render refused a session of 63 characters, the most a label value holds"
  for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
    refusal=$( (render_manifest "$MANIFESTS/runner.yaml" "${attributed[@]}" "OMP_SESSION=$bad") 2>&1) &&
      fail "render accepted the session '$bad', which is no label value"
    [[ $refusal == *"OMP_SESSION value '$bad' is not a valid label_value"* ]] ||
      fail "render's refusal of the session '$bad' does not name it: $refusal"
  done
  if (render_manifest "$MANIFESTS/runner.yaml" "${attributed[@]}" RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim) 2>/dev/null; then
    fail "render accepted an image given by tag"
  fi
  if (render_manifest "$MANIFESTS/runner.yaml" NAMESPACE=loadtest) 2>/dev/null; then
    fail "render accepted a manifest with placeholders left"
  fi
  if (render_manifest "$MANIFESTS/listener.yaml" "${attributed[@]}" \
    OIDC_ISSUER=https://container.googleapis.com/v1/projects/example-project/locations/us-west1/clusters/example) 2>/dev/null; then
    fail "render accepted a listener issuer outside the namespace"
  fi
  refusal=$( (render_manifest "$MANIFESTS/listener.yaml" "${attributed[@]}" OIDC_ISSUER=http://oidc-issuer.kube-system.svc:8080) 2>&1) &&
    fail "render accepted another namespace's issuer, http://oidc-issuer.kube-system.svc:8080"
  [[ $refusal == *"OIDC_ISSUER value 'http://oidc-issuer.kube-system.svc:8080' is not a valid issuer"* ]] ||
    fail "render's refusal of another namespace's issuer does not name it: $refusal"
  if (render_manifest "$MANIFESTS/oidc-issuer.yaml" "${attributed[@]}" "OIDC_KEY_X=x'y") 2>/dev/null; then
    fail "render accepted a key coordinate that is not 43 base64url characters"
  fi
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${attributed[@]}" 'ACCOUNT_JWT=a.b.c|x') 2>&1) &&
    fail "render accepted an account token that is not three base64url segments"
  [[ $refusal == *"ACCOUNT_JWT value '<redacted>' is not a valid jwt"* && $refusal != *'a.b.c|x'* ]] ||
    fail "render's refusal of an account token does not name it redacted: $refusal"
)
pass "every manifest renders with pinned images and no leftover placeholders, the pod templates get the configured billing label, and omitting or emptying the key leaves no billing label"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-badsession
for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
  OMP_SESSION_ID=$bad DISPATCH_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  ((RC != 0)) || fail "up accepted OMP_SESSION_ID '$bad', which is no Kubernetes label value"
  grep -qF "up: OMP_SESSION_ID '$bad' is not a Kubernetes label value (at most 63 characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit)" "$tmp/out" ||
    fail "up's refusal of OMP_SESSION_ID '$bad' does not name the variable and the rule: $(cat "$tmp/out")"
  checker_refused "OMP_SESSION_ID '$bad'"
done
pass "up refuses a session that is no Kubernetes label value, naming its variable, before anything is created or built"

for billing in omitted empty; do
  reset_fake
  if [[ $billing == omitted ]]; then
    unset LOADTEST_BILLING_LABEL_KEY
  else
    export LOADTEST_BILLING_LABEL_KEY=
  fi
  OMP_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --attribute-spend
  [[ $RC == 1 ]] && grep -qF -- '--attribute-spend requires a nonempty LOADTEST_BILLING_LABEL_KEY' "$tmp/out" ||
    fail "up did not refuse required attribution with an $billing key"
  checker_refused "required attribution with an $billing key"
done
unset LOADTEST_BILLING_LABEL_KEY
for bad in 'Bad.example/session' 'accounting..example/session' 'accounting.example/two/slashes' \
  'accounting.example/-starts-with-punctuation' "accounting.example/$(printf 'a%.0s' {1..64})" \
  'dispatch-loadtest/run' 'app.kubernetes.io/part-of' 'helm.sh/chart'; do
  reset_fake
  OMP_SESSION_ID=$session_id LOADTEST_BILLING_LABEL_KEY=$bad run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  [[ $RC == 1 ]] && grep -qF -- "LOADTEST_BILLING_LABEL_KEY '$bad' is not an available Kubernetes label key" "$tmp/out" ||
    fail "up did not refuse invalid or reserved billing key '$bad'"
  checker_refused "billing key '$bad'"
done
reset_fake
LOADTEST_BILLING_LABEL_KEY=$billing_label_key run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
[[ $RC == 1 ]] && grep -qF -- 'LOADTEST_BILLING_LABEL_KEY requires a session' "$tmp/out" ||
  fail "up did not refuse a configured billing key without a session"
checker_refused "a billing key without a session"
pass "up refuses missing billing inputs when attribution is requested and refuses invalid or reserved billing keys"


command -v dash >/dev/null ||
  fail "(g2) needs dash, the runner image's sh, to run the runner's credential scripts as the runner does; install dash (Debian and Ubuntu: apt-get install dash)"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  secrets_root=$tmp/secrets-work/secrets
  creds=$'agent-token\nlistener-token\npostgres://dispatch:pw@postgres/dispatch'
  endpoints seed
  first=$JOB_SECRETS
  endpoints seed
  [[ $first == /work/secrets/seed.* && $JOB_SECRETS == /work/secrets/seed.* && $first != "$JOB_SECRETS" ]] ||
    fail "two starts of the job seed were given the directories $first and $JOB_SECRETS, not one of their own each"
  mkdir -p "$secrets_root/seed.taken"
  printf 'keep\n' >"$secrets_root/seed.taken/dispatch-token"
  rc=0
  # shellcheck disable=SC2016 # expanded by dash
  dash -c 'secrets=$1; '"$RUNNER_CREDENTIALS"'; echo started' sh "$secrets_root/seed.taken" <<<"$creds" >"$tmp/claim.out" 2>&1 || rc=$?
  ((rc == 1)) || fail "a start given a directory that is there ended with $rc, not 1"
  [ "$(cat "$secrets_root/seed.taken/dispatch-token")" = keep ] || fail "a start wrote into a directory another start holds"
  ! grep -q started "$tmp/claim.out" || fail "a start whose claim failed went on to start its job"
  # shellcheck disable=SC2317 # wait_for calls it by name
  credentials_written() {
    [ -f "$1/pg-url" ] && return 0
    kill -0 "$2" 2>/dev/null || wait_impossible="the shell (pid $2) ended before it wrote $1/pg-url"
    return 1
  }
  # shellcheck disable=SC2016 # expanded by dash, and by the job's sh
  for case in foreground:TERM foreground:HUP foreground:INT detached:TERM detached:HUP detached:INT; do
    wrapper=${case%:*} sig=${case#*:}
    dir=$secrets_root/job-$wrapper-$sig
    start_cmd=(dash)
    case $wrapper in
      foreground)
        script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; '"$RUNNER_SECRETS_CLEANUP"'"$@"'
        start_cmd=(env --default-signal=INT dash)
        ;;
      detached) script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; trap - HUP INT TERM; '"$RUNNER_SECRETS_CLEANUP"'"$@" & wait $!' ;;
    esac
    gate=$tmp/gate-$wrapper-$sig
    mkfifo "$gate"
    exec {gate_fd}<>"$gate"
    "${start_cmd[@]}" -c "$script" sh "$dir" \
      sh -c 'read -r _ <"$1"; if [ -d "$2" ]; then echo kept; else echo gone; fi >"$3"' job "$gate" "$dir" "$dir.job" \
      <<<"$creds" &
    pid=$!
    wait_for "the $wrapper shell to write its job's credentials into $dir" credentials_written "$dir" "$pid"
    [ "$(perm_bits "$dir")" = 700 ] && [ "$(stat -c %a "$dir/pg-url")" = 600 ] ||
      fail "the $wrapper shell's directory is mode $(perm_bits "$dir") and its pg-url $(stat -c %a "$dir/pg-url"), not 700 and 600"
    kill -"$sig" "$pid"
    printf 'go\n' >&"$gate_fd"
    exec {gate_fd}>&-
    rc=0
    wait "$pid" || rc=$?
    if [ "$case" = detached:INT ]; then
      ((rc == 0)) || fail "the detached shell given an INT ended with $rc, not its job's 0: the INT ended it"
      [ "$(cat "$dir.job" 2>/dev/null)" = kept ] ||
        fail "the detached shell's job, let go after the INT, found its credentials '$(cat "$dir.job" 2>/dev/null)', not kept: the INT removed them while the job ran"
    else
      ((rc == 143)) || fail "the $wrapper shell ended with $rc on a $sig, not 143"
    fi
    [ ! -e "$dir" ] || fail "the $wrapper shell left its job's credentials in $dir after a $sig"
  done
)
pass "two starts of one runner job name get directories of their own, a start never writes into or removes one it did not claim, and the shell that waits on a job removes its directory on a TERM or a HUP, and a foreground one on an INT, while an INT leaves a detached one running until its job ends"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-orphan FAKE_FAST_SLEEP=60
FAKE_SLEEP_GATE=$fake/root-orphan.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
orphan_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
orphan_hb=$(<"$orphan_dir/heartbeat.pid")
kill -0 "$orphan_hb" 2>/dev/null ||
  fail "the heartbeat up started (pid $orphan_hb) is not running, though the gate holds it in its first period: $(cat "$orphan_dir/logs/heartbeat.log")"
: >"$fake/root-orphan.gate"
for ((i = 0; i < 50; i++)); do
  kill -0 "$orphan_hb" 2>/dev/null || break
  sleep 0.1
done
orphan_alive=no
kill -0 "$orphan_hb" 2>/dev/null && orphan_alive=yes
[ "$orphan_alive" = no ] ||
  fail "the heartbeat daemon (pid $orphan_hb) still runs 5 s after the last command of its run ended: it renews the lock for ever, so the lock never goes stale and the copy is never reclaimed"
orphan_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
wait_for "the heartbeat (pid $orphan_hb) and every process of its session to end after up has returned" \
  session_gone "$orphan_hb"
orphan_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
run_cluster down --namespace "$ns"
[ "$orphan_patches_after" = "$orphan_patches" ] ||
  fail "the lock was patched $((orphan_patches_after - orphan_patches)) more times after the last command of the run ended: an abandoned run keeps its lock fresh"
unset FAKE_FAST_SLEEP
pass "the heartbeat stops once no command of its run is alive, so an abandoned run's lock goes stale"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  key_cases=$here/../../internal/dispatch/text/testdata/cases/keys.json
  key_rows=$(jq -r '.[] | "\(.issue_key)\t\(.project_key)\t\(.input)"' "$key_cases") ||
    fail "jq could not read the key cases $key_cases"
  [ -n "$key_rows" ] || fail "the key cases $key_cases hold no row"
  while IFS=$'\t' read -r want_issue want_project input; do
    got=false
    if valid issue "$input"; then got=true; fi
    [ "$got" = "$want_issue" ] || fail "valid issue '$input' answers $got, want the key cases' issue_key $want_issue"
    got=false
    if valid project "$input"; then got=true; fi
    [ "$got" = "$want_project" ] || fail "valid project '$input' answers $got, want the key cases' project_key $want_project"
  done <<<"$key_rows"
)
pass "valid issue and valid project take each input of the shared key cases as its issue_key and project_key columns do"

}

part_daemons() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sampler-stop FAKE_FAST_SLEEP=60
FAKE_SLEEP_GATE=$fake/root-sampler-stop.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
sampler_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
sampler_pid=$(<"$sampler_dir/sampler.pid")
kill -0 "$sampler_pid" 2>/dev/null ||
  fail "the sampler up started (pid $sampler_pid) is not running, though the gate holds it in its first period: $(cat "$sampler_dir/logs/sampler.log")"
: >"$fake/root-sampler-stop.gate"
sampler_alive=yes
for ((i = 0; i < 200; i++)); do
  kill -0 "$sampler_pid" 2>/dev/null || {
    sampler_alive=no
    break
  }
  sleep 0.1
done
[ "$sampler_alive" = no ] ||
  fail "the sampler daemon (pid $sampler_pid) still runs 20 s after the last command of its run ended and its heartbeat stopped: its eight kubectl execs stay open and it appends an error line of each to cgroup.jsonl every 5 s for ever"
sampler_lines=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
wait_for "the sampler (pid $sampler_pid) and every role loop and kubectl exec of its session to end after the heartbeat stops" \
  session_gone "$sampler_pid"
sampler_lines_after=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
[ ! -f "$sampler_dir/sampler.pid" ] || fail "the sampler that stopped left its pidfile $sampler_dir/sampler.pid"
run_cluster down --namespace "$ns"
[ "$sampler_lines_after" = "$sampler_lines" ] ||
  fail "cgroup.jsonl grew by $((sampler_lines_after - sampler_lines)) lines while the sampler's session was ending: a role loop of it still sampled"
unset FAKE_FAST_SLEEP
pass "the sampler stops once no heartbeat of its run is alive, with the kubectl exec of every role loop, and removes its pidfile"

(
  race_dir=$tmp/stop-race race_run=lt-20261128t000000-race
  mkdir -p "$race_dir"
  (
    set +m
    setsid bash -c 'trap "exit 0" TERM; while :; do "$0" 0.1; done' "$real_sleep" \
      _heartbeat --namespace "$ns" --run "$race_run" </dev/null >/dev/null 2>&1 &
    printf '%s\n' "$!" >"$race_dir/heartbeat.pid"
  )
  race_hb=$(<"$race_dir/heartbeat.pid")
  race_named() { tr '\0' ' ' <"/proc/$1/cmdline" 2>/dev/null | grep -qF -- "_heartbeat --namespace $ns --run $race_run"; }
  wait_for "the stand-in heartbeat (pid $race_hb) to carry the heartbeat's command line" race_named "$race_hb"
  race_rc=0
  bash -c 'source "$1"
    NS=$2 RUN=$3 RUN_DIR=$4
    cat() {
      command cat "$@" || return
      [ "$*" != "-- $RUN_DIR/heartbeat.pid" ] || rm -f -- "$RUN_DIR/heartbeat.pid"
    }
    stop_daemon heartbeat' bash "$cluster" "$ns" "$race_run" "$race_dir" >"$tmp/stop-race.out" 2>&1 || race_rc=$?
  ((race_rc == 0)) || fail "stop_daemon exited $race_rc when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -s "$tmp/stop-race.out" ] || fail "stop_daemon wrote output when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -e "$race_dir/heartbeat.pid" ] || fail "the pidfile $race_dir/heartbeat.pid is back after stop_daemon"
  wait_for "the stand-in heartbeat (pid $race_hb), which stop_daemon's one read of its pidfile named, to end after its TERM" \
    all_gone "$race_hb"
)
pass "stop_daemon stops the daemon that its one read of the pidfile names, writes nothing and exits 0 when the daemon's pidfile goes right after that read"

}
part_waits() {

# shellcheck disable=SC2317 # timer_now runs where cluster.sh's waits call it, by name
keep_timer_readings() {
  timer_readings=$1
  : >"$timer_readings"
  timer_now() {
    if [ -f "$FAKE_DIR/clock" ]; then NOW=$(<"$FAKE_DIR/clock"); else NOW=$EPOCHSECONDS; fi
    printf '%s %s\n' "$*" "$NOW" >>"$timer_readings"
  }
}

timer_lags() {
  awk -v p="$1 " 'index($0, p) == 1 { d = $0; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d); print $NF - d }' \
    "$timer_readings"
}

ends_at_bound() {
  timer_lags "$1" | awk -v b="$2" '
    { lag[NR] = $1 }
    END {
      ok = NR > 0 && lag[NR] >= b
      for (i = 1; i < NR; i++) if (lag[i] >= b) ok = 0
      if (!ok) { for (i = 1; i <= NR; i++) printf "%s ", lag[i]; exit 1 }
    }'
}

armed_after() {
  awk -v at="$1 " -v next_="$2 " -v s="$3" '
    index($0, at) == 1 { t = $NF; armed = ""; seen = 1; next }
    seen && armed == "" && index($0, next_) == 1 { armed = $0 }
    END {
      d = armed; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d)
      if (!seen || armed == "" || d + 0 != t + s) { printf "%s at %s, then %s", at, t, armed; exit 1 }
    }' "$timer_readings"
}

stop_watchdog() {
  rm -f -- "$fake/stop-late"
  stop_guard=""
  [ -n "$proof_deadline_ms" ] || return 0
  (
    left=$(((LEGION_PROOF_DEADLINE_MS - $(proof_now_ms) + 999) / 1000))
    ((left > 0)) || left=0
    "$real_sleep" "$left" &
    nap=$!
    trap 'kill "$nap" 2>/dev/null; exit 0' TERM
    wait "$nap"
    kill -KILL "$1" 2>/dev/null || true
    : >"$fake/stop-late"
  ) &
  stop_guard=$!
}
stop_watchdog_end() {
  [ -n "$stop_guard" ] || return 0
  kill "$stop_guard" 2>/dev/null || true
  wait "$stop_guard" 2>/dev/null || true
}
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-unreach
FAKE_SLEEP_GATE=$fake/root-unreach.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
unreach_run=$(jq -r .data.run "$fake/lock.json")
unreach_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgterm
unreach_read_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgread
unreach_fail=$fake/runner-exec-fail
unreach_out=$tmp/unreachable.out
unreach_print=$tmp/unreachable.print
unreach_rc=$tmp/unreachable.rc
unreach_stop=$tmp/unreachable-stop.out
unreach_step=$tmp/unreachable-step.out
stop_tries() { grep -c -- 'exec runner -c runner -- sh -c pid=' "$fake/kubectl.log" || true; }
kill_tries() { grep -c -- 'kill -KILL' "$fake/kubectl.log" || true; }
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  keep_timer_readings "$tmp/timer-unreach"
  NS=$ns
  set_run "$unreach_run"
  mkdir -p "$RUN_DIR/logs" "$unreach_dir"
  self=$BASHPID
  self_start=$(proc_start "$self")
  printf '%s\n' "$clock_start" >"$fake/clock"
  export FAKE_FAST_SLEEP="2 15"
  RUNNER_STOP_GRACE_SECONDS=3
  export FAKE_RUNNER_EXEC_FAIL=$unreach_fail
  rm -f -- "$fake/runner-stops" "$fake/runner-kills"
  : >"$unreach_fail"
  (
    rc=0
    runner_wait step-unreach 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait past its deadline had not ended at the CI step's deadline while every exec of the runner pod failed: it polls for an exit status nothing can record, and its step never returns"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no TERM reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  armed=$(armed_after "wait step-unreach start" "wait step-unreach poll" 0) ||
    fail "that wait did not take its deadline, 0 s, as when its TERM fell due, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-unreach unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its TERM at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the TERM fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "that wait recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls"
  export FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL_AT_STOP=1
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-termed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose TERM was the last exec the runner pod answered had not ended at the CI step's deadline: it polls for an exit status the SIGKILL it cannot send would have made"
  grep -qx 'step-termed' "$fake/runner-stops" ||
    fail "that wait sent no TERM at its deadline, so this case never reached the pod going away: $(cat "$unreach_out")"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no SIGKILL reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  armed=$(armed_after "wait step-termed sent" "wait step-termed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not take the SIGKILL as due $RUNNER_STOP_GRACE_SECONDS s after its TERM left, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-termed unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its SIGKILL at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the SIGKILL fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one attempt its second grace leaves room for: $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_STOP FAKE_RUNNER_EXEC_FAIL_AT_STOP
  RUNNER_STOP_GRACE_SECONDS=45
  export FAKE_RC_UNTIL_KILL=1 FAKE_RUNNER_EXEC_FAIL_AT_KILL=1
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-kill-polls"
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-killed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose SIGKILL was the last exec the runner pod answered had not ended at the CI step's deadline: it polls on for an exit status no read of that pod can bring back"
  grep -qx 'step-killed' "$fake/runner-kills" ||
    fail "that wait sent no SIGKILL, so this case never reached the pod going away with it: $(cat "$unreach_out")"
  armed=$(armed_after "wait step-killed sent" "wait step-killed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give the killed job $RUNNER_STOP_GRACE_SECONDS s after its SIGKILL to record an exit status, by its own clock: $armed"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although it read no exit status after the SIGKILL it sent: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  lags=$(ends_at_bound "wait step-killed poll signal=none" 0) ||
    fail "that wait did not end at its first reading at or past a grace after its SIGKILL (seconds past it at each poll, by its own clock: $lags): it ended inside the grace, bounding nothing, or polled on past it: $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one a job that ignored the TERM gets: $(cat "$unreach_out")"
  grep -qF 'no exit status was read from the runner pod' "$unreach_out" ||
    fail "that wait's note does not say that no exit status was read from the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_KILL FAKE_RUNNER_EXEC_FAIL_AT_KILL
  rm -f -- "$unreach_fail" "$fake/clock"
  export FAKE_PG_DF_SEQ=$fake/df-seq FAKE_RC_UNTIL_STOP=1
  df_seq "$pg_size $pg_used_high $pg_free_high"
  rm -f -- "$fake/runner-stops" "$unreach_dir/step-failed.json"
  : >"$unreach_fail"
  stops=$(stop_tries)
  : >"$fake/sleep.log"
  export FAKE_FAST_SLEEP="2 30" FAKE_SLEEP_HOLD=30
  pg_disk_watch pgterm "$unreach_dir" step-pgterm "$unreach_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgterm
  watcher=$PG_DISK_WATCHER
  until [ -f "$unreach_dir/step-failed.json" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$unreach_dir/step-failed.json" ] ||
    fail "the watcher ended before it recorded the step failed, so no TERM of this case lands after an act that failed: $(cat "$unreach_out")"
  PG_DISK_STOP_SECONDS=5
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent between the watcher's failed act and its next nap: $(cat "$unreach_stop")"
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM between its failed act and its next nap was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$unreach_dir/step-failed.json" >/dev/null 2>&1 ||
    fail "the watcher recorded $(jq -r '[.reasons[] | select(.kind == "pg_disk")] | length' "$unreach_dir/step-failed.json" 2>/dev/null) pg_disk failure(s), not the one it records however many polls the stop takes: $(cat "$unreach_dir/step-failed.json" 2>/dev/null)"
  [ "$(($(stop_tries) - stops))" = 1 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kills of its job, not the one act it made before the TERM: it acted again after it"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  unset FAKE_SLEEP_HOLD
  export FAKE_PG_DF_DELAY=60 FAKE_FAST_SLEEP="2 30"
  rm -f -- "$unreach_fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/runner-stops" "$fake/runner-kills"
  df_seq "$pg_size $pg_used_high $pg_free_high"
  mkdir -p "$unreach_read_dir"
  TYPING=1
  stops=$(stop_tries)
  pg_disk_watch pgread "$unreach_read_dir" step-pgread "$unreach_read_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgread
  watcher=$PG_DISK_WATCHER
  until [ -f "$fake/pg-df-started" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$fake/pg-df-started" ] ||
    fail "the watcher ended before its read of the volume began, so no TERM of this case lands inside one: $(cat "$unreach_out")"
  kill -TERM "$watcher"
  : >"$fake/pg-df-go"
  PG_DISK_STOP_SECONDS=30
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent while the watcher was inside its read of the volume: $(cat "$unreach_stop")"
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM that landed inside its read of the volume was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  [ ! -f "$unreach_read_dir/step-failed.json" ] ||
    fail "the watcher recorded the step failed although its TERM landed inside the volume read it would have acted on: $(cat "$unreach_read_dir/step-failed.json")"
  [ "$(($(stop_tries) - stops))" = 0 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kill(s) of a job although its TERM landed inside its volume read: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher stopped the step's loadgen run or its browser typing after a TERM that landed inside its volume read: $(cat "$fake/runner-stops")"
  [ ! -f "$unreach_read_dir/browsertype.txt" ] ||
    fail "the watcher stopped the step's browser typing after a TERM that landed inside its volume read"
  unset FAKE_PG_DF_DELAY
)
rm -f -- "$unreach_fail"
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -TERM -- "-$unreach_hb" 2>/dev/null || true
until ! kill -0 "$unreach_hb" 2>/dev/null; do sleep 0.05; done
cat >"$tmp/step-bounded.sh" <<EOF
source "$cluster"
RUNNER_RUN_SLACK_SECONDS=9
RUNNER_STOP_GRACE_SECONDS=3
timer_now() { NOW=\$(<"\$FAKE_DIR/clock"); printf '%s %s\n' "\$*" "\$NOW" >>"$tmp/timer-step"; }
main "\$@"
EOF
rm -f -- "$tmp/timer-step"
rm -f -- "$fake/runner-starts" "$fake/runner-stops" "$fake/rc-polls"
printf '%s\n' "$clock_start" >"$fake/clock"
FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL=$unreach_fail FAKE_RUNNER_EXEC_FAIL_AT_START=1 FAKE_FAST_SLEEP="1 15 60" \
  FAKE_SLEEP_GATE=$fake/root-unreach-step.gate \
  bash "$tmp/step-bounded.sh" step --namespace "$ns" unreach 1 --duration 1s >"$unreach_step" 2>&1 &
unreach_pid=$!
until grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null || ! kill -0 "$unreach_pid" 2>/dev/null; do sleep 0.05; done
grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null ||
  fail "the step command ended before it started its loadgen run, so no runner pod of it went away: $(cat "$unreach_step")"
stop_watchdog "$unreach_pid"
unreach_step_rc=0
wait "$unreach_pid" 2>/dev/null || unreach_step_rc=$?
stop_watchdog_end
rm -f -- "$fake/clock"
[ ! -f "$fake/stop-late" ] ||
  fail "the step command had not ended at the CI step's deadline, with a runner pod that answers no exec: it waits for an exit status nothing can record, and its heartbeat renews the lock while no load runs: $(cat "$unreach_step")"
((unreach_step_rc != 0)) ||
  fail "the step command exited 0 although its runner job was never stopped and gave no exit status: $(cat "$unreach_step")"
timer_readings=$tmp/timer-step
lags=$(ends_at_bound "wait step-unreach unsent" 3) ||
  fail "the step's wait did not give up on its TERM at its first reading 3 s or more past when it fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_step")"
grep -q '^stop unreach term ' "$timer_readings" ||
  fail "the step's EXIT trap read no clock of pg_disk_watch_stop, so it stopped no disk watcher: $(cat "$unreach_step")"
lags=$(timer_lags "stop unreach poll" | tr '\n' ' ')
! timer_lags "stop unreach poll" | awk '$1 >= 0 { found = 1 } END { exit !found }' ||
  fail "the stop of the step's disk watcher reached its deadline (seconds past it at each reading of its own clock: $lags), so the watcher did not leave on its TERM: $(cat "$unreach_step")"
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -0 "$unreach_hb" 2>/dev/null ||
  fail "the heartbeat the step started (pid $unreach_hb) is not running, though the gate holds it in its first period: $(cat "$LOADTEST_CLUSTER_ROOT/$unreach_run/logs/heartbeat.log")"
unreach_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
: >"$fake/root-unreach-step.gate"
wait_for "the heartbeat the step started (pid $unreach_hb) and every process of its session to end, the step command having ended" \
  session_gone "$unreach_hb"
unreach_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
[ "$unreach_patches_after" = "$unreach_patches" ] ||
  fail "the lock was patched $((unreach_patches_after - unreach_patches)) more times after the step command ended: the copy's lock never ages, so no other worker may take it"
rm -f -- "$unreach_fail"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "a runner pod that stops answering exec bounds the wait past its deadline, after its TERM, after the SIGKILL it could not send and after the SIGKILL the pod took before it went, each end naming the runner pod and giving no exit status, so the step command ends and its heartbeat stops renewing the lock, while a TERM between the disk watcher's failed act and its next nap leaves it without a second act, and one inside its read of the volume leaves it without acting at all"

ln -s -- ../jq-stand-in "$bin/jq"
hash -r
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-slowstart
readonly start_naps=100 start_spare=20
FAKE_FAST_SLEEP=0.1 FAKE_DAEMON_START_NAPS=$start_naps FAKE_SLEEP_GATE=$fake/root-slowstart.gate \
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) ||
  fail "up gave up on a daemon whose start was held for $start_naps of start_daemon's naps, though it was still starting: $(cat "$tmp/out")"
slow_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
for daemon in heartbeat sampler; do
  grep -qxF -- "$daemon $slow_dir" "$fake/daemon-start-holds" 2>/dev/null ||
    fail "the fake jq held no start of the $daemon daemon of $slow_dir, so this case proved nothing of up's wait for it: $(cat "$fake/daemon-start-holds" 2>/dev/null)"
  released=$(awk -v d="$daemon" -v r="$slow_dir" '$1 == d && $2 == r { print $3 }' "$fake/daemon-start-releases" 2>/dev/null)
  [[ $released =~ ^[0-9]+$ ]] && ((released >= start_naps)) ||
    fail "the fake jq let the $daemon daemon's start go after '${released:-nothing}', not after $start_naps of start_daemon's naps: the hold did not hold"
  kill -0 "$(cat -- "$slow_dir/$daemon.pid" 2>/dev/null)" 2>/dev/null ||
    fail "the $daemon daemon up waited for is not running: $(cat "$slow_dir/logs/$daemon.log" 2>/dev/null)"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"

naps_by() { awk -v p="$1" '$1 == p { n++ } END { print n + 0 }' "$fake/naps.log" 2>/dev/null || echo 0; }
proc_live() {
  local stat
  read -r stat 2>/dev/null <"/proc/$1/stat" || return 1
  stat=${stat##*) }
  [ "${stat%% *}" != Z ]
}
live_child() {
  local kid
  for kid in $(cat /proc/"$1"/task/*/children 2>/dev/null); do
    proc_live "$kid" && tr '\0' ' ' 2>/dev/null <"/proc/$kid/cmdline" | grep -qF -- "$2" && return 0
  done
  return 1
}
pidfile_live() {
  local pid
  pid=$(cat -- "$1" 2>/dev/null) && [[ $pid =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null
}
judged_start() {
  local pid=$1 from="" rc=0
  shift
  while proc_live "$pid"; do
    if [ -z "$from" ] && "$@"; then from=$(naps_by "$pid"); fi
    if [ -n "$from" ] && (($(naps_by "$pid") - from > start_spare)); then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      return 124
    fi
    sleep 0.05
  done
  wait "$pid" || rc=$?
  return "$rc"
}
readonly dead_run=lt-20261122t000000-dead
mkdir -p "$LOADTEST_CLUSTER_ROOT/$dead_run/logs"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$dead_run"
  export FAKE_FAST_SLEEP=0.1
  start_daemon heartbeat
) 2>"$tmp/dead-start.err" &
dead_start=$!
dead_daemon_ended() {
  grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" 2>/dev/null &&
    ! live_child "$dead_start" "_heartbeat --namespace $ns --run $dead_run"
}
dead_rc=0
judged_start "$dead_start" dead_daemon_ended || dead_rc=$?
((dead_rc != 124)) ||
  fail "start_daemon napped $start_spare more times after its daemon had ended without writing its pidfile: its wait does not end on the daemon's end: $(cat "$tmp/dead-start.err")"
((dead_rc != 0)) || fail "start_daemon returned 0 for a daemon that ended without writing its pidfile"
grep -qF "the heartbeat daemon ended before this command saw its pidfile name it running" "$tmp/dead-start.err" ||
  fail "start_daemon's refusal of a daemon that ended does not name its end: $(cat "$tmp/dead-start.err")"
! grep -q 'No such file' "$tmp/dead-start.err" ||
  fail "start_daemon's check of a daemon that had gone printed the shell's error for its /proc entry: $(cat "$tmp/dead-start.err")"
grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" ||
  fail "the daemon did not end where this case ends it, at use_run's refusal of a run with no state.json: $(cat "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log")"
readonly monitor_run=lt-20261122t000000-0b0e
monitor_dir=$LOADTEST_CLUSTER_ROOT/$monitor_run
mkdir -p "$monitor_dir/logs"
jq -n --arg ns "$ns" '{namespace: $ns}' >"$monitor_dir/state.json"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$monitor_run"
  export FAKE_FAST_SLEEP=0.1 FAKE_SLEEP_GATE=$fake/root-slowstart.gate
  set -m
  start_daemon heartbeat
) 2>"$tmp/monitor-start.err" &
monitor_start=$!
monitor_rc=0
judged_start "$monitor_start" pidfile_live "$monitor_dir/heartbeat.pid" || monitor_rc=$?
((monitor_rc != 124)) ||
  fail "start_daemon with job control on napped $start_spare more times after its daemon had written its pidfile and was running: $(cat "$tmp/monitor-start.err")"
((monitor_rc == 0)) ||
  fail "start_daemon with job control on refused a daemon it had started: $(cat "$tmp/monitor-start.err")"
monitor_hb=$(cat -- "$monitor_dir/heartbeat.pid" 2>/dev/null) && kill -0 "$monitor_hb" 2>/dev/null ||
  fail "the heartbeat start_daemon started with job control on is not running: $(cat "$monitor_dir/logs/heartbeat.log" 2>/dev/null)"
kill -TERM -- "-$monitor_hb" 2>/dev/null || true
pass "up waits for each daemon until it writes its pidfile, however many naps its start is held for, start_daemon ends non-zero, naming the daemon's end, once a daemon has ended without writing it, and a shell with job control on starts a daemon that lives"
rm -- "$bin/jq"
hash -r

}

part_replicas() {

local bad run_dir pod args phases
export LOADTEST_CLUSTER_ROOT=$tmp/root-replicas
dispatch_scales() { sed -n "s/^-n $ns scale deployment dispatch --replicas //p" "$fake/kubectl.log" | tr '\n' ' '; }

for bad in 0 2x; do
  reset_fake
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-replicas "$bad"
  [[ $RC == 1 ]] && grep -qF -- "up: --dispatch-replicas '$bad' is not a whole number from 1 to 9" "$tmp/out" ||
    fail "up did not refuse --dispatch-replicas '$bad'"
  checker_refused "--dispatch-replicas '$bad'"
done
pass "up refuses a replica count that is not a whole number from 1 to 9 before it creates anything"

reset_fake
write_pods 2
FAKE_LATE_POD=dispatch-7k2q run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-replicas 2
((RC == 0)) || fail "up --dispatch-replicas 2 exited $RC"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
jq -e '.dispatch_replicas == 2' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the replica count: $(jq -c .dispatch_replicas "$run_dir/state.json")"
[ "$(dispatch_scales)" = "2 " ] || fail "up scaled Dispatch to '$(dispatch_scales)', not once to 2"
for pod in dispatch-5d9c dispatch-7k2q; do
  grep -qxF -- "$pod" "$fake/healthz.log" || fail "up did not read the health of $pod: $(tr '\n' ' ' <"$fake/healthz.log")"
done
[ "$(grep -cxF -- dispatch-7k2q "$fake/healthz.log")" -ge 2 ] ||
  fail "up went on while dispatch-7k2q had no bus connection: $(tr '\n' ' ' <"$fake/healthz.log")"
pass "up --dispatch-replicas 2 keeps the count in state.json, starts Dispatch on 2 pods and waits until each pod's /healthz reports the bus"

sampled() { grep -qF -- "-n $ns exec $1 -c $2 -- sh -c while :; do" "$fake/kubectl.log"; }
for pod in dispatch-5d9c dispatch-7k2q; do
  wait_for "the sampler to read Dispatch's container of $pod" sampled "$pod" envoy-dispatch
  wait_for "the sampler to read the pprof container of $pod" sampled "$pod" pprof
done
sed -i 's/dispatch-7k2q/dispatch-9m4x/' "$fake/pods.json" "$fake/pods.role.dispatch.json"
wait_for "the sampler to read the pod that replaced dispatch-7k2q" sampled dispatch-9m4x envoy-dispatch
pass "the sampler reads each Dispatch pod, and a pod that replaces one"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  mkdir -p -- "$tmp/pod-logs"
  COPY_PODS=$(<"$fake/pods.json")
  save_pod_logs "$tmp/pod-logs" 2026-10-28T10:00:00Z
  for pod in dispatch-5d9c dispatch-9m4x; do
    [ "$(<"$tmp/pod-logs/$pod.log")" = 'fake log line' ] || fail "a step keeps no log of $pod: $(ls "$tmp/pod-logs")"
  done
  [ "$(wc -l <"$tmp/pod-logs/dispatch.log")" = 2 ] || fail "dispatch.log does not hold the lines of both pods"
)
pass "a step keeps each Dispatch pod's log, and all of their lines in dispatch.log"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed of a copy with 2 replicas exited $RC"
for args in "step refused 1 --duration 1m" "series --duration 1m" "soak --duration 1m" "replay refused"; do
  : >"$fake/kubectl.log"
  rm -f -- "$fake/runner-starts"
  # shellcheck disable=SC2086 # each is a subcommand and its arguments
  run_cluster $args --namespace "$ns"
  [[ $RC == 1 ]] && grep -qF -- "${args%% *}: run ${run_dir##*/}'s Dispatch has 2 replicas" "$tmp/out" ||
    fail "${args%% *} was not refused on a copy with 2 replicas (exit $RC)"
  ! grep -qE "^-n $ns (apply|create|delete|scale|cp) " "$fake/kubectl.log" || fail "${args%% *} changed the copy before it refused 2 replicas"
  [ ! -e "$fake/runner-starts" ] || fail "${args%% *} started a job before it refused 2 replicas: $(<"$fake/runner-starts")"
done
pass "step, series, soak and replay refuse a copy with 2 replicas before they change it or start a load"

: >"$fake/kubectl.log"
run_cluster redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "redeploy of a copy with 2 replicas exited $RC"
phases=$(awk '
  $3 == "scale" && $4 == "deployment" { print $5 "=" $7 }
  $3 == "apply" { print "apply" }
  /drop database if exists dispatch with \(force\)/ { print "drop database dispatch" }
  /create database dispatch template dispatch_seed/ { print "create database dispatch" }
' "$fake/kubectl.log")
[ "$phases" = $'dispatch=0\napply\ndispatch=0\nlistener=0\ndrop database dispatch\ncreate database dispatch\nlistener=1\ndispatch=2' ] ||
  fail "redeploy did not stop Dispatch for its image, reset the stopped copy, then start the listener and 2 Dispatch replicas: $phases"
pass "redeploy stops Dispatch for its image, resets the stopped copy, then starts the listener and the replica count of state.json"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the run with 2 replicas exited $RC"
}

readonly commit_new=cccccccccccccccccccccccccccccccccccccccc

roll_copy_up() {
  export LOADTEST_CLUSTER_ROOT=$tmp/root-$1 FAKE_FAST_SLEEP="1 10"
  reset_fake
  fake_tree "$commit_new" "$(printf '%s\n' "$so_opener" "$so_census" "$so_entry" '}')" "${so_files[@]}"
  write_pods 2
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-replicas 2
  ((RC == 0)) || fail "up --dispatch-replicas 2 exited $RC"
  run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
  run_cluster seed --namespace "$ns"
  ((RC == 0)) || fail "seed exited $RC"
  cp -- "$run_dir/state.json" "$tmp/roll-before.json"
}

part_migrate_step() {

local run_dir mark image argv
step_then() {
  awk -v mark="$1" -v start="$2" 'NR <= mark { next } / get job migrate -o json$/ { step = 1 }
    index($0, start) { exit !step } END { exit !step }' "$fake/kubectl.log" &&
    awk -v mark="$1" -v start="$2" 'NR > mark && index($0, start) { found = 1 } END { exit !found }' "$fake/kubectl.log"
}
starts_after() { awk -v mark="$1" 'NR > mark && (/ scale deployment dispatch --replicas [1-9]/ || / patch deployment dispatch /)' "$fake/kubectl.log"; }

roll_copy_up migrate-step
step_then 0 'scale deployment dispatch --replicas 2' || fail "up started Dispatch before the Job migrate had completed: $(starts_after 0)"
image=$(jq -r .images.dispatch "$run_dir/state.json")
jq -e --arg run "${run_dir##*/}" --arg image "$image" '
  (.metadata.labels | .["dispatch-loadtest/run"] == $run and .["dispatch-loadtest/role"] == "migrate")
  and .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 1800
  and (.spec.template | (.metadata.labels == {"dispatch-loadtest/run": $run, "dispatch-loadtest/role": "migrate", "accounting.example/session": "session-1"})
    and (.spec | .restartPolicy == "Never" and .enableServiceLinks == false and .automountServiceAccountToken == false
      and .volumes == [{name: "home", emptyDir: {}}] and (.containers | length) == 1
      and (.containers[0] | .name == "envoy-dispatch" and .image == $image and .env == [{name: "DISPATCH_MIGRATE_STEP", value: "on"}]
        and ([has("readinessProbe", "livenessProbe", "startupProbe", "lifecycle")] | any | not)
        and .resources.requests == .resources.limits and .resources.limits["ephemeral-storage"] == "2Gi"
        and (.resources.limits | .cpu | endswith("m")))))' "$fake/migrate-job.json" >/dev/null ||
  fail "the Job migrate is not the Deployment's pod with the step alone: $(<"$fake/migrate-job.json")"
grep -qxF '      enableServiceLinks: false' "$here/manifests/dispatch.yaml" && grep -A1 -xF '            - name: DISPATCH_MIGRATE_STEP' "$here/manifests/dispatch.yaml" | grep -qxF '              value: "on"' ||
  fail "manifests/dispatch.yaml does not turn service links off and the step on"
pass "up completes the Job migrate, made of the Deployment's pod for the image it starts, before it starts Dispatch"

cat >"$tmp/envoy-dispatch" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$CALLS"
case $* in
  'migrate --help') exit "$HELP" ;;
  migrate) exit "$STEP" ;;
esac
EOF
chmod +x "$tmp/envoy-dispatch"
mapfile -d '' -t argv < <(jq -j '.spec.template.spec.containers[0].command[] + "\u0000"' "$fake/migrate-job.json")
[ "${argv[-1]}" = /usr/local/bin/envoy-dispatch ] || fail "the Job migrate does not run the Deployment's own command: ${argv[*]}"
argv[-1]=$tmp/envoy-dispatch
while read -r help step want calls; do
  rm -f -- "$tmp/calls"
  RC=0
  CALLS=$tmp/calls HELP=$help STEP=$step "${argv[@]}" || RC=$?
  [ "$RC $(paste -sd, "$tmp/calls")" = "$want $calls" ] || fail "the Job's command over help $help and step $step gives '$RC $(paste -sd, "$tmp/calls")', want '$want $calls'"
done <<'EOF'
0 0 0 migrate --help,migrate
0 3 3 migrate --help,migrate
2 0 0 migrate --help
127 0 127 migrate --help
EOF
pass "the Job's command runs the step and ends with its status, ends at once with 0 for a build that has no step, and fails for one that does not start"

mark=$(wc -l <"$fake/kubectl.log")
run_cluster redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "redeploy with an ended Job migrate in the copy exited $RC"
step_then "$mark" 'scale deployment dispatch --replicas 2' || fail "redeploy started Dispatch before a Job migrate of its own had completed"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_END=Failed run_cluster redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
((RC == 1)) && [ -z "$(starts_after "$mark")" ] || fail "redeploy exited $RC after a Job that failed, and started: $(starts_after "$mark")"
grep -qF "the release step of $image failed (BackoffLimitExceeded)" "$tmp/out" && grep -qxF 'fake log line' "$tmp/out" ||
  fail "redeploy does not give the failed step's reason and the end of its log: $(tail -n 3 "$tmp/out")"
pass "redeploy stops the copy beside an ended Job, runs the step again, and starts nothing after a step that fails"

mark=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_END=Failed run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC == 1)) && [ -z "$(starts_after "$mark")" ] || fail "roll exited $RC after a Job that failed, and patched: $(starts_after "$mark")"
jq -e --arg c "$commit_ok" '.dispatch_commit == $c' "$run_dir/state.json" >/dev/null || fail "a roll whose step failed recorded its commit"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC == 0)) || fail "roll exited $RC"
step_then "$mark" ' --watch ' && step_then "$mark" 'patch deployment dispatch' || fail "roll began before the Job migrate had completed"
[ "$(jq -r '.spec.template.spec.containers[0].image' "$fake/migrate-job.json")" = "$(jq -r .images.dispatch "$run_dir/state.json")" ] ||
  fail "roll ran the step of another image than the one it rolls to"
pass "roll runs the new image's step before it watches or patches a pod, and keeps the old pods after a step that fails"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "${run_dir##*/}"
  mark=$(wc -l <"$fake/kubectl.log")
  if (FAKE_MIGRATE_END=Failed replay_prepare_start_dispatch 3) 2>/dev/null; then fail "replay-prepare took a step that failed"; fi
  [ -z "$(starts_after "$mark")" ] || fail "replay-prepare started Dispatch after a step that failed"
  replay_prepare_start_dispatch 3 2>/dev/null
  step_then "$mark" 'scale deployment dispatch --replicas 2' || fail "replay-prepare started Dispatch before the Job migrate had completed"
)
pass "replay-prepare runs the step before it starts Dispatch, and starts nothing after a step that fails"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of a run with an ended Job migrate exited $RC"
}

part_roll() {

local run_dir watcher reader roll_pid reset_pid reset_rc held_rc

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  mkfifo "$tmp/roll-watch-input"
  bash -c 'printf "null\n"; exec "$1" 60' bash "$real_sleep" >"$tmp/roll-watch-input" &
  watcher=$!
  jq --unbuffered -r . <"$tmp/roll-watch-input" >"$tmp/roll-watch-output" &
  reader=$!
  wait_for "the roll reader to read its stream" test -s "$tmp/roll-watch-output"
  ROLL_WATCH=$watcher ROLL_READER=$reader
  roll_watch_stop
  if kill -0 "$watcher" 2>/dev/null || kill -0 "$reader" 2>/dev/null; then
    fail "roll_watch_stop left its watch or its reader running"
  fi
  [[ -z "$ROLL_WATCH" && -z "$ROLL_READER" ]] || fail "roll_watch_stop kept a stopped child's pid"
  roll_watch_stop
)
pass "stopping the roll watch waits for both its stream and its reader, and can be repeated"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  RUN_DIR=$tmp/crash-check
  mkdir -p -- "$RUN_DIR/rolls"
  row() { printf '%s\t%s\t%s\t%s\t%s\n' "$@"; }
  dispatch_row() { row dispatch "$1" envoy-dispatch "${2:-0}" "${3:--}"; }
  removal() { printf 'DELETED\t' && dispatch_row "$@"; }
  crash_case() {
    local what=$1 want=$2 dir
    dir=$(mktemp -d "$RUN_DIR/case.XXXXXX")
    rm -f -- "$RUN_DIR"/rolls/*
    printf '%s\n' "$3" >"$dir/before.tsv"
    touch -d '1 minute ago' -- "$dir/before.tsv"
    [ -z "$4" ] || printf '%s\n' "$4" >"$RUN_DIR/rolls/one.tsv"
    [ -z "${roll_at:-}" ] || touch -d "$roll_at" -- "$RUN_DIR/rolls/one.tsv"
    printf '%s\n' "$5" >"$dir/after.tsv"
    crash_check "$dir/before.tsv" "$dir/after.tsv" "$dir" "${6:-}" 2>/dev/null
    if [ -z "$want" ]; then
      [ ! -e "$dir/step-failed.json" ] || fail "the crash check fails $what: $(<"$dir/step-failed.json")"
      return 0
    fi
    jq -e --arg want "$want" '(.reasons | length) == 1 and (.reasons[0].detail | contains($want))' "$dir/step-failed.json" >/dev/null 2>&1 ||
      fail "the crash check of $what does not name '$want' alone: $(cat "$dir/step-failed.json" 2>/dev/null)"
  }
  old=$(dispatch_row dispatch-5d9c; dispatch_row dispatch-7k2q)
  new=$(dispatch_row dispatch-8r4b; dispatch_row dispatch-9m4x)
  gone=$(removal dispatch-5d9c; removal dispatch-7k2q)
  crash_case 'two pods that stayed' '' "$old" '' "$old"
  crash_case 'the second pod restarted' 'pod dispatch-7k2q restarted during the step: restartCount 0 -> 1' \
    "$old" '' "$(dispatch_row dispatch-5d9c; dispatch_row dispatch-7k2q 1 OOMKilled)"
  crash_case 'a pod replaced with no roll' 'pod dispatch-7k2q was replaced by dispatch-9m4x' \
    "$old" '' "$(dispatch_row dispatch-5d9c; dispatch_row dispatch-9m4x)"
  crash_case 'two pods that a roll replaced' '' "$old" "$gone" "$new"
  crash_case 'a pod whose removal the watch did not see' 'pod dispatch-7k2q was replaced by' \
    "$old" "$(removal dispatch-5d9c; printf 'ADDED\t'; dispatch_row dispatch-7k2q)" "$new"
  roll_at='2 minutes ago' crash_case 'a pod replaced after an earlier roll' 'pod dispatch-7k2q was replaced by dispatch-9m4x' \
    "$old" "$gone" "$(dispatch_row dispatch-5d9c; dispatch_row dispatch-9m4x)"
  crash_case 'a pod that crashed before the roll removed it' 'pod dispatch-7k2q crashed before the roll removed it: restarts 0 -> 1, OOMKilled' \
    "$old" "$(removal dispatch-5d9c; removal dispatch-7k2q 1 OOMKilled)" "$new"
  crash_case 'a pod that restarted after the roll made it' 'pod dispatch-9m4x restarted during the step: restartCount 0 -> 1' \
    "$old" "$gone" "$(dispatch_row dispatch-8r4b; dispatch_row dispatch-9m4x 1 Error)"
  up=$(row listener listener-6b8f envoy-listener 0 -)
  crash_case 'a listener restart with NATS up' 'pod listener-6b8f restarted during the step' \
    "$up" '' "$(row listener listener-6b8f envoy-listener 1 Error)"
  crash_case 'a listener restart without NATS' '' "$up" '' "$(row listener listener-6b8f envoy-listener 2 Error)" outage
  crash_case 'a listener killed for its memory without NATS' 'OOMKilled' \
    "$up" '' "$(row listener listener-6b8f envoy-listener 2 OOMKilled)" outage
)
pass "the crash check reads each Dispatch pod, passes the pods that a roll of the step replaced and the listener's restart in a NATS outage, and fails every other restart or replacement"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  while IFS='|' read -r what code reason second want; do
    got=$(jq -nc --argjson code "$code" --arg reason "$reason" --arg at "2026-10-28T10:00:${second}Z" '{type: "DELETED", object: {
        metadata: {name: "dispatch-7k2q", uid: "pod-a", labels: {"dispatch-loadtest/role": "dispatch"},
          deletionTimestamp: "2026-10-28T10:01:05Z", deletionGracePeriodSeconds: 35},
        status: {containerStatuses: [{name: "envoy-dispatch", restartCount: 0, lastState: {},
          state: {terminated: {exitCode: $code, reason: $reason, finishedAt: $at}}}]}}}' |
      jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" | tr '\t' ' ')
    [ "$got" = "DELETED dispatch dispatch-7k2q envoy-dispatch $want" ] || fail "a container that $what gives the row '$got', not one of '$want'"
  done <<'EOF'
ended its SIGTERM well|0|Completed|36|0 -
died by its SIGTERM|143|Error|36|0 -
crashed as it stopped|2|Error|36|1 exit 2
ran out of memory as it stopped|137|OOMKilled|36|1 OOMKilled
crashed just before its removal|2|Error|28|1 exit 2
ended on its own just before its removal|0|Completed|28|1 exit 0
EOF
  for state in '{"running":{}}' '{}'; do
    got=$(jq -nc --argjson state "$state" '{type: "DELETED", object: {
      metadata: {name: "dispatch-7k2q", uid: "pod-a", labels: {"dispatch-loadtest/role": "dispatch"},
        deletionTimestamp: "2026-10-28T10:01:05Z", deletionGracePeriodSeconds: 35},
      status: {containerStatuses: [{name: "envoy-dispatch", restartCount: 0, lastState: {}, state: $state}]}}}' |
      jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" | tr "\t" " ")
    [ "$got" = "DELETED dispatch dispatch-7k2q envoy-dispatch 1 unseen removal" ] ||
      fail "a removal with no observed termination passed: $got"
  done
)
pass "the last event of a removed pod counts a crash that restartCount does not"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  local events=$tmp/roll-grace.json rows=$tmp/roll-grace.tsv changed=$tmp/roll-grace-changed.json code reason want
  roll_sequence() {
    jq -nc --arg name "$1" --arg uid "$2" --arg deadline "$3" --arg shortened "$4" \
      --arg dispatch_end "$5" --arg pprof_end "$6" --argjson ended_events "${7:-1}" '
      def event($type; $deadline; $grace; $ended):
        {type: $type, object: {
          metadata: ({name: $name, uid: $uid, labels: {"dispatch-loadtest/role": "dispatch"}}
            + if $deadline == null then {} else {deletionTimestamp: $deadline, deletionGracePeriodSeconds: $grace} end),
          status: {containerStatuses: [
            {name: "envoy-dispatch", restartCount: 0, lastState: {},
              state: (if $ended then {terminated: {exitCode: 0, reason: "Completed", finishedAt: $dispatch_end}}
                else {running: {}} end)},
            {name: "pprof", restartCount: 0, lastState: {},
              state: (if $ended then {terminated: {exitCode: 143, reason: "Error", finishedAt: $pprof_end}}
                else {running: {}} end)}]}}};
      event("ADDED"; null; null; false),
      event("MODIFIED"; $deadline; 35; false),
      event("MODIFIED"; $deadline; 35; false),
      (range($ended_events) | event("MODIFIED"; $deadline; 35; true)),
      event("MODIFIED"; $shortened; 0; true),
      event("DELETED"; $shortened; 0; true)'
  }
  roll_sequence dispatch-first pod-first 2026-12-29T18:15:11Z 2026-12-29T18:14:51Z \
    2026-12-29T18:14:50Z 2026-12-29T18:14:36Z >"$events"
  roll_sequence dispatch-second pod-second 2026-12-29T18:16:45Z 2026-12-29T18:16:20Z \
    2026-12-29T18:16:18Z 2026-12-29T18:16:10Z 2 >>"$events"
  jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" "$events" >"$rows" || fail "the grace-shortening stream could not be read"
  awk -F'\t' 'NF != 6 || $5 != 0 || $6 != "-" { exit 1 } END { if (NR != 26) exit 1 }' "$rows" ||
    fail "kubelet grace shortening counted a clean exit as a crash: $(cat "$rows")"
  [ "$(awk -F'\t' '$1 == "DELETED" { n++ } END { print n }' "$rows")" = 4 ] ||
    fail "the grace-shortening stream lost a removed container"

  jq -c 'select(.object.metadata.deletionGracePeriodSeconds != 35)' "$events" >"$changed"
  jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" "$changed" >"$rows" || fail "the missing-start control could not be read"
  awk -F'\t' '$1 == "DELETED" { if ($5 != 1 || $6 !~ /^exit (0|143)$/) exit 1; n++ } END { if (n != 4) exit 1 }' "$rows" ||
    fail "an unobserved deletion start excused a container that ended before the only observed start: $(cat "$rows")"

  jq -c 'if .object.metadata.uid == "pod-second" then
      (.object.status.containerStatuses[] | select(.name == "envoy-dispatch" and .state.terminated != null)
        | .state.terminated.finishedAt) = "2026-12-29T18:15:00Z" else . end' "$events" >"$changed"
  jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" "$changed" >"$rows" || fail "the early-exit control could not be read"
  grep -qx $'DELETED\tdispatch\tdispatch-second\tenvoy-dispatch\t1\texit 0' "$rows" ||
    fail "the second pod inherited the first pod's deletion start: $(cat "$rows")"

  while IFS='|' read -r code reason want; do
    jq -c --argjson code "$code" --arg reason "$reason" '
      (.object.status.containerStatuses[] | select(.name == "envoy-dispatch" and .state.terminated != null)
        | .state.terminated) |= (.exitCode = $code | .reason = $reason)' "$events" >"$changed"
    jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" "$changed" >"$rows" || fail "the abnormal-exit control could not be read"
    grep -qx $'DELETED\tdispatch\tdispatch-first\tenvoy-dispatch\t1\t'"$want" "$rows" ||
      fail "grace shortening excused an abnormal exit: $(cat "$rows")"
  done <<'EOF'
2|Error|exit 2
137|OOMKilled|OOMKilled
EOF

  jq -c 'select(.object.metadata.uid == "pod-first")' "$events" >"$changed"
  jq -c 'select(.type == "DELETED" and .object.metadata.uid == "pod-first") | .object.metadata.uid = "pod-replacement"' \
    "$events" >>"$changed"
  jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" "$changed" >"$rows" || fail "the UID-reuse control could not be read"
  [ "$(awk -F'\t' '$1 == "DELETED" && $2 == "dispatch" { print $5, $6 }' "$rows")" = $'0 -\n1 exit 0' ] ||
    fail "a new pod UID inherited an earlier pod's deletion start: $(cat "$rows")"

  jq -c 'if .object.metadata.deletionGracePeriodSeconds == 35 then .object.status.containerStatuses = [] else . end' \
    "$events" >"$changed"
  jq -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" "$changed" >"$rows" || fail "metadata-only deletion events could not be read"
  awk -F'\t' '$5 != 0 || $6 != "-" { exit 1 } END { if (NR != 12) exit 1 }' "$rows" ||
    fail "a deletion start without container statuses was discarded: $(cat "$rows")"
)
pass "roll events retain each pod UID's earliest deletion start across kubelet grace shortening and still detect early exits, abnormal exits and OOMs"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  RUN_DIR=$tmp/handover-fixture
  mkdir -p -- "$RUN_DIR/rolls" "$RUN_DIR/steps/markers"
  dir=$RUN_DIR/steps/markers
  printf 'dispatch\tdispatch-new\tenvoy-dispatch\t0\t-\npostgres\tpostgres-0\tpostgres\t0\t-\ndispatch\tdispatch-peer\tenvoy-dispatch\t0\t-\n' >"$dir/containers-after.tsv"
  removed() {
    printf '{"type":"%s","object":{"metadata":{"name":"%s"},"status":{"containerStatuses":[
      {"name":"pprof","state":{"terminated":{"finishedAt":"2026-10-28T10:09:00Z"}}},
      {"name":"envoy-dispatch","state":%s}]}}}\n' "$1" "$2" "$3"
  }
  removed DELETED dispatch-before '{"terminated":{"finishedAt":"2026-10-28T09:00:00Z"}}' >"$RUN_DIR/rolls/earlier.tsv.json"
  touch -d '2026-10-28T09:30:00Z' "$RUN_DIR/rolls/earlier.tsv.json"
  touch -d '2026-10-28T10:00:00Z' "$dir/containers-before.tsv"
  { removed ADDED dispatch-new '{"running":{}}' && removed DELETED dispatch-old '{"terminated":{"finishedAt":"2026-10-28T10:02:00Z"}}' &&
    removed DELETED dispatch-unseen '{"running":{}}'; } >"$RUN_DIR/rolls/one.tsv.json"
  echo '{"doc":"doc-1","at":"2026-10-28T10:01:01.000001Z","owner":"owner-a","fence":4}' >"$dir/owners.jsonl"
  loadgen_local() { printf '%s\n' "$*" >>"$RUN_DIR/recounts"; }
  drive_handover "$dir" || fail "the evidence of a handover was not collected"
  jq -e '. == {ends: [{process: "dispatch-old", ended: "2026-10-28T10:02:00Z"}], running: ["dispatch-new", "dispatch-peer"],
    owners: [{doc: "doc-1", at: "2026-10-28T10:01:01.000001Z", owner: "owner-a", fence: 4}], owners_unread: 0}' "$dir/handover.json" >/dev/null ||
    fail "handover.json does not hold what the run saw: $(cat "$dir/handover.json")"
  rm -- "$RUN_DIR/rolls/one.tsv.json"
  printf 'a time\nanother\n' >"$dir/owners-failed"
  : >"$dir/owners.jsonl"
  drive_handover "$dir" || fail "a run without a roll or an owner has no evidence file"
  jq -e '.ends == [] and .owners == [] and .owners_unread == 2 and (.running | length) == 2' "$dir/handover.json" >/dev/null ||
    fail "handover.json does not say that nothing ended and two readings failed: $(cat "$dir/handover.json")"
  [ "$(sort -u "$RUN_DIR/recounts")" = "open-docs -recount $dir -handover $dir/handover.json" ] && [ "$(wc -l <"$RUN_DIR/recounts")" = 2 ] ||
    fail "the recount did not judge each handover: $(cat "$RUN_DIR/recounts")"
)
pass "the shell collects the ends, the running processes and the owners of a handover, and the recount judges each one, one without a roll too"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  dir=$tmp/window-fixture
  mkdir -p -- "$dir"
  echo '{"started":"2026-10-28T10:00:00.500000Z","warmup_s":60,"duration_s":120}' >"$dir/open-docs.json"
  measured_in_window "$dir" "the reading" 2026-10-28T10:01:00.500000Z 2026-10-28T10:03:00Z || fail "a reading of the whole measured window was refused"
  while read -r from to; do
    if measured_in_window "$dir" "the reading" "$from" "$to" 2>"$dir/error"; then fail "a reading from $from to $to passed as one of the measured window"; fi
    grep -qF "the reading ran from $from to $to" "$dir/error" || fail "the refusal does not say what ran when: $(cat "$dir/error")"
  done <<'EOF'
2026-10-28T10:01:00Z 2026-10-28T10:02:00Z
2026-10-28T10:02:00Z 2026-10-28T10:03:01Z
2026-10-28T10:02:00Z null
EOF
  rm -- "$dir/open-docs.json"
  if measured_in_window "$dir" "the reading" 2026-10-28T10:02:00Z 2026-10-28T10:02:30Z 2>/dev/null; then fail "a reading passed without the drive's report"; fi
)
pass "a reading that begins or ends outside the drive's measured window is refused"

roll_copy_up roll
FAKE_DISPATCH_PATCH_FAIL=1 run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC != 0)) || fail "roll accepted a rejected deployment patch"
cmp -s -- "$run_dir/state.json" "$tmp/roll-before.json" || fail "a rejected rollout patch changed local state"
pass "a rejected rollout patch leaves the recorded commit and image unchanged"

FAKE_DEPLOYMENT_RUN=$other_run run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC != 0)) || fail "roll accepted a deployment labelled for another run"
cmp -s -- "$run_dir/state.json" "$tmp/roll-before.json" || fail "a foreign deployment changed local state"
FAKE_DISPATCH_RESOURCE_CONFLICT=1 run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC != 0)) || fail "roll patched over a resourceVersion conflict"
cmp -s -- "$run_dir/state.json" "$tmp/roll-before.json" || fail "a resourceVersion conflict changed local state"
pass "roll refuses another run's deployment and a conflicting resource version before changing local state"

cp -- "$fake/lock.json" "$tmp/roll-lock.json"
FAKE_DISPATCH_PATCH_LOSE_LOCK=1 run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC != 0)) || fail "roll published state after losing Kubernetes ownership"
cmp -s -- "$run_dir/state.json" "$tmp/roll-before.json" || fail "roll changed local state after losing Kubernetes ownership"
mv -- "$tmp/roll-lock.json" "$fake/lock.json"
write_pods 2
: >"$fake/dispatch-patches"
pass "roll refuses to publish local state after its deployment patch loses Kubernetes ownership"

cp -- "$fake/lock.json" "$tmp/roll-lock.json"
rm -f -- "$fake/dispatch-reads"
FAKE_DISPATCH_GET_LOSE_LOCK=2 run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC != 0)) || fail "roll patched after losing ownership at its deployment read"
grep -qF 'kubectl could not patch deployment dispatch' "$tmp/out" || fail "roll did not reach its check before the patch: $(tail -n 3 "$tmp/out")"
[ ! -s "$fake/dispatch-patches" ] || fail "roll did not recheck ownership immediately before patching"
cmp -s -- "$run_dir/state.json" "$tmp/roll-before.json" || fail "a lost pre-patch guard changed local state"
mv -- "$tmp/roll-lock.json" "$fake/lock.json"
pass "roll checks the ConfigMap again immediately before its deployment mutation"

FAKE_DISPATCH_PATCH_GATE=$fake/dispatch-patch-release bash "$cluster" roll --namespace "$ns" --dispatch-commit "$commit_new" >"$tmp/held-roll.out" 2>&1 &
roll_pid=$!
wait_for "the first roll to reach its deployment patch" test -e "$fake/dispatch-patch-started"
run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC != 0)) || fail "a second local roll entered a held patch transaction"
grep -qF 'is in use by another run' "$tmp/out" || fail "the second roll did not identify the held load lock"
FAKE_DRIVE_HOLD=$fake/drive-release bash "$cluster" open-docs --namespace "$ns" od-locked-reset --multiple 1 >"$tmp/locked-reset.out" 2>&1 &
reset_pid=$!
reset_rc=0
wait "$reset_pid" || reset_rc=$?
((reset_rc != 0)) || fail "a reset entered a held rollout transaction"
grep -qF 'is in use by another run' "$tmp/locked-reset.out" || fail "reset did not identify the held load lock"
: >"$fake/dispatch-patch-release"
held_rc=0
wait "$roll_pid" || held_rc=$?
((held_rc == 0)) || fail "the held roll did not finish: $(cat "$tmp/held-roll.out")"
cp -- "$tmp/roll-before.json" "$run_dir/state.json"
write_pods 2
: >"$fake/dispatch-patches"
pass "the existing load lock excludes a second local roll and reset through patch and state publication"

cp -- "$fake/lock.json" "$tmp/roll-lock.json"
FAKE_ROLLOUT_LOSE_LOCK=1 run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC != 0)) || fail "roll succeeded after losing ownership before cleanup"
[ "$(wc -l <"$fake/dispatch-patches")" = 1 ] || fail "roll patched cleanup after losing ownership"
mv -- "$tmp/roll-lock.json" "$fake/lock.json"
cp -- "$tmp/roll-before.json" "$run_dir/state.json"
write_pods 2
: >"$fake/dispatch-patches"
pass "roll does not patch minReadySeconds after losing the ConfigMap guard"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the refused rolls' run exited $RC"
}

roll_drive_holding() {
  local harness=$1 deadline=$2 dir=$fake/drive/work/logs pid rc=0
  if ! kill -0 "$harness" 2>/dev/null; then
    wait "$harness" || rc=$?
    wait_impossible="open-docs ended with exit status $rc before the drive held its documents. Its output: $(cat "$tmp/open-docs.out")"
  elif [ -f "$dir/drive.rc" ]; then
    wait_impossible="the drive ended with exit status $(cat "$dir/drive.rc") before readiness. Its log: $(cat "$dir/drive.log" 2>/dev/null)"
  elif [ -s "$dir/drive.pid" ] && pid=$(cat "$dir/drive.pid") && ! kill -0 "$pid" 2>/dev/null; then
    wait_impossible="the drive process $pid ended before readiness. Its log: $(cat "$dir/drive.log" 2>/dev/null)"
  elif grep -qs '^open-docs: holding ' "$dir/drive.log"; then
    return 0
  elif ((SECONDS >= deadline)); then
    wait_impossible="the drive printed no holding line within 30 s. Harness output: $(cat "$tmp/open-docs.out"). Drive log: $(cat "$dir/drive.log" 2>/dev/null)"
  fi
  return 1
}

part_roll_runs() {

local run_dir odir od_pid roll_pid mark image patch rc

roll_copy_up roll-runs

: >"$fake/dispatch-patches"
rm -f -- "$fake/rollout-started"
FAKE_ROLLOUT_GATE=$fake/rollout-release bash "$cluster" roll --namespace "$ns" --dispatch-commit "$commit_new" >"$tmp/killed-roll.out" 2>&1 &
roll_pid=$!
wait_for "the roll to wait for its pods" test -e "$fake/rollout-started"
kill -TERM "$roll_pid"
: >"$fake/rollout-release"
rc=0
wait "$roll_pid" || rc=$?
((rc == 143)) || fail "a roll that got a TERM exited $rc: $(cat "$tmp/killed-roll.out")"
jq -se 'length == 2 and .[1].spec == {minReadySeconds: null}' "$fake/dispatch-patches" >/dev/null ||
  fail "a TERM in the roll left its wait between two pods on the deployment: $(cat "$fake/dispatch-patches")"
cp -- "$tmp/roll-before.json" "$run_dir/state.json"
write_pods 2
: >"$fake/dispatch-patches"
pass "a TERM in a roll clears minReadySeconds"

odir=$run_dir/steps/od-roll
FAKE_DRIVE_HOLD=$fake/drive-release bash "$cluster" open-docs --namespace "$ns" od-roll --multiple 1 --warmup 0 --duration 2m >"$tmp/open-docs.out" 2>&1 &
od_pid=$!
wait_for "the drive to hold its documents" roll_drive_holding "$od_pid" "$((SECONDS + 30))"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC == 0)) || fail "roll exited $RC"
awk -v m="$mark" 'NR > m && (/ scale deployment / || /drop database/ || / delete / && !/role=migrate /) { bad = 1 } END { exit bad }' "$fake/kubectl.log" ||
  fail "the roll stopped a deployment or changed the database: $(tail -n "+$mark" "$fake/kubectl.log")"
jq -e --arg c "$commit_new" '.dispatch_commit == $c' "$run_dir/state.json" >/dev/null || fail "the roll did not record its commit"
image=$(jq -r .images.dispatch "$run_dir/state.json")
patch=$(head -n1 "$fake/dispatch-patches")
jq -e --arg image "$image" '.spec.template.spec.containers == [{name: "envoy-dispatch", image: $image}]
  and (.spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"] | length) > 0 and .spec.minReadySeconds == 60
  and .metadata.resourceVersion == "17"' <<<"$patch" >/dev/null ||
  fail "the roll did not patch Dispatch to the image of its commit ($image): $patch"
jq -e '. == {metadata: {resourceVersion: "17"}, spec: {minReadySeconds: null}}' <<<"$(tail -n1 "$fake/dispatch-patches")" >/dev/null ||
  fail "the roll left its wait between two pods on the deployment: $(tail -n1 "$fake/dispatch-patches")"
: >"$fake/drive-release"
rc=0
wait "$od_pid" || rc=$?
((rc == 0)) || fail "open-docs over a roll exited $rc: $(<"$tmp/open-docs.out")"
[ ! -e "$odir/step-failed.json" ] || fail "open-docs failed for the pods that the roll replaced: $(<"$odir/step-failed.json")"
grep -q -- "^open-docs-series .* -snapshot-rolled $odir/containers-rolled.tsv " "$fake/loadgen.log" ||
  fail "open-docs-series was not given the pods that the roll replaced: $(grep '^open-docs-series ' "$fake/loadgen.log")"
[ "$(cut -f1,2 "$odir/containers-rolled.tsv" | sort -u | tr '\t\n' ' ;')" = \
  "dispatch dispatch-5d9c;dispatch dispatch-7k2q;pprof dispatch-5d9c;pprof dispatch-7k2q;" ] ||
  fail "containers-rolled.tsv does not hold the containers of the two old pods: $(<"$odir/containers-rolled.tsv")"
pass "roll moves a running copy to a commit's image with no surge and one pod at a time, keeps the database, and the open-docs run it happens in passes"

(($(line_of ' --watch ') < $(line_of 'patch deployment dispatch'))) || fail "the roll began before the watch of the pods it replaces"

odir=$run_dir/steps/od-crash
rm -f -- "$fake/drive-release" "$fake/drive/work/logs/drive."{log,pid,rc}
FAKE_DRIVE_HOLD=$fake/drive-release bash "$cluster" open-docs --namespace "$ns" od-crash --multiple 1 --warmup 0 --duration 2m >"$tmp/open-docs.out" 2>&1 &
od_pid=$!
wait_for "the drive to hold its documents" roll_drive_holding "$od_pid" "$((SECONDS + 30))"
FAKE_ROLL_CRASH=dispatch-9m4x run_cluster roll --namespace "$ns" --dispatch-commit "$commit_new"
((RC == 0)) || fail "roll over a crash exited $RC"
: >"$fake/drive-release"
rc=0
wait "$od_pid" || rc=$?
jq -e '(.reasons | length) == 1 and (.reasons[0] | .kind == "restart" and .role == "dispatch"
  and (.detail | contains("pod dispatch-9m4x crashed before the roll removed it: restarts 0 -> 1")))' "$odir/step-failed.json" >/dev/null ||
  fail "a crash after the roll began and before it reached the pod is no failure of the step: $(cat "$odir/step-failed.json" 2>/dev/null)"
((rc == 1)) || fail "open-docs over a roll with a crash exited $rc"
pass "a pod that crashes between the start of a roll and its own removal fails the open-docs run"

write_pods 2
cat >"$tmp/cluster-short-removal.sh" <<EOF
source "$cluster"
ROLL_REMOVAL_SECONDS=1
main "\$@"
EOF
rc=0
FAKE_WATCH_LOST=dispatch-7k2q bash "$tmp/cluster-short-removal.sh" roll --namespace "$ns" --dispatch-commit "$commit_new" >"$tmp/out" 2>&1 || rc=$?
{ ((rc == 1)) && grep -qF 'the watch did not see the removal of dispatch-7k2q' "$tmp/out"; } || fail "a roll whose watch missed a removal exited $rc"
pass "a roll whose watch missed the removal of a pod exits 1 and names the pod"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the rolled run exited $RC"
}

start_run() {
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "$@"
  ((RC == 0)) || fail "up exited $RC"
  run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
  run_cluster seed --namespace "$ns"
  ((RC == 0)) || fail "seed exited $RC"
}

nats_scales() { sed -n "s/^-n $ns patch statefulset nats .*\"replicas\":\([0-9]*\).*/\1/p" "$fake/kubectl.log" | tr '\n' ' '; }

part_outage() {

local run_dir od_pid bad want what merged window
export LOADTEST_CLUSTER_ROOT=$tmp/root-outage FAKE_FAST_SLEEP="1 10"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  RUN_DIR=$tmp/outage-report
  mkdir -p -- "$RUN_DIR/outage"
  printf 'listener\tlistener-6b8f\tenvoy-listener\t0\t-\n' >"$RUN_DIR/containers-before.tsv"
  printf 'listener\tlistener-6b8f\tenvoy-listener\t1\tError\n' >"$RUN_DIR/containers-after.tsv"
  printf '{"role":"postgres"}\n' >"$RUN_DIR/cgroup.jsonl"
  echo '{"started":"2026-10-28T09:59:00Z","warmup_s":0,"duration_s":3600,"awareness_sent":999}' >"$RUN_DIR/open-docs.json"
  for boundary in before after; do
    mkdir -p "$RUN_DIR/outage/$boundary"
    count=100
    [ "$boundary" != after ] || count=137
    jq -n --argjson count "$count" '[{pod:"dispatch-a", uid:"uid-a", container_id:"container-a", restarts:0, counter:$count},
      {pod:"dispatch-b", uid:"uid-b", container_id:"container-b", restarts:0, counter:50}]' >"$RUN_DIR/outage/$boundary/awareness.json"
  done
  echo '{"window_start":"2026-10-28T10:00:00Z","window_end":"2026-10-28T10:20:05Z","end":"2026-10-28T10:20:05Z","requested_s":1200,"run":"lt-20261028t100000-abcd","namespace":"loadtest-test","dispatch_commit":"abc","dispatch_image":"example/dispatch@sha256:00","dispatch_replicas":2}' >"$RUN_DIR/whole.json"
  loadgen_local() {
    jq -n '{failed: false, roles: {postgres: {limit_cores: 40, minutes: [range(1; 21) | {cores: .}]}}}' | jq "$merged" >"$RUN_DIR/outage/cgroup.json"
  }
  merged=.
  cp -- "$RUN_DIR/whole.json" "$RUN_DIR/outage/meta.json"
  outage_report "$RUN_DIR" 2>/dev/null || fail "an outage with each of its minutes sampled has no measure"
  jq -e '. == {window_start: "2026-10-28T10:00:00Z", window_end: "2026-10-28T10:20:05Z", requested_s: 1200,
    run: "lt-20261028t100000-abcd", namespace: "loadtest-test", dispatch_commit: "abc", dispatch_image: "example/dispatch@sha256:00", dispatch_replicas: 2,
    window_s: 1205, expected_minutes: 20, minutes: 20, unsampled_minutes: 0, postgres_limit_cores: 40, measurement_complete: true,
    postgres_cpu_p95_percent: 47.5, listener_restarts: 1, awareness_sent: 37}' "$RUN_DIR/outage.json" >/dev/null ||
    fail "outage.json does not hold the window and the nearest-rank p95 of its minutes: $(<"$RUN_DIR/outage.json")"
  while IFS='|' read -r what merged window; do
    jq "$window" "$RUN_DIR/whole.json" >"$RUN_DIR/outage/meta.json"
    ! outage_report "$RUN_DIR" 2>/dev/null || fail "an outage with $what passes as a measure"
    jq -e '.measurement_complete == false and .postgres_cpu_p95_percent == null' "$RUN_DIR/outage.json" >/dev/null ||
      fail "outage.json gives a p95 for an outage with $what: $(<"$RUN_DIR/outage.json")"
  done <<'EOF'
a minute that no sample covers|.roles.postgres.minutes[7] = null|.
a gap in its samples|.failed = true|.
no CPU limit|.roles.postgres.limit_cores = null|.
no positive CPU limit|.roles.postgres.limit_cores = 0|.
no completed merge|del(.failed)|.
no Postgres sample|del(.roles.postgres)|.
an end before its time|.|.requested_s = 1800
EOF
  merged=.
  cp -- "$RUN_DIR/whole.json" "$RUN_DIR/outage/meta.json"
  cp -- "$RUN_DIR/outage/after/awareness.json" "$RUN_DIR/after-good.json"
  while IFS='|' read -r what change; do
    jq "$change" "$RUN_DIR/after-good.json" >"$RUN_DIR/outage/after/awareness.json"
    if outage_report "$RUN_DIR" 2>"$RUN_DIR/awareness-error"; then
      fail "outage accepted $what while the browser drive sent 999 awareness frames"
    fi
  done <<'EOF'
zero server notifications|.[0].counter = 100
a missing counter|del(.[0].counter)
an invalid counter|.[0].counter = "137"
a counter reset|.[0].counter = 99
a missing process|.[1:]
a replaced container|.[0].container_id = "replacement"
a restarted process|.[0].restarts = 1
a replaced pod|.[0].uid = "replacement"
EOF
  cp -- "$RUN_DIR/after-good.json" "$RUN_DIR/outage/after/awareness.json"
  cp -- "$RUN_DIR/open-docs.json" "$RUN_DIR/drive-good.json"
  jq '.duration_s = 600' "$RUN_DIR/drive-good.json" >"$RUN_DIR/open-docs.json"
  if outage_report "$RUN_DIR" 2>"$RUN_DIR/window-error"; then fail "an outage past the end of the measured window passes as a measure"; fi
  grep -qF 'not inside the measured window' "$RUN_DIR/window-error" || fail "the outage's refusal does not name the window: $(cat "$RUN_DIR/window-error")"
  mv -- "$RUN_DIR/drive-good.json" "$RUN_DIR/open-docs.json"
  rm -- "$RUN_DIR/outage/after/awareness.json"
  if outage_report "$RUN_DIR" 2>"$RUN_DIR/awareness-error"; then fail "outage accepted a failed server counter reading"; fi
)
pass "an outage has a p95 of Postgres's CPU only when it ran for its time and each of its minutes was sampled"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  RUN=fixture
  fixture=$tmp/awareness-snapshot
  mkdir -p "$fixture"
  kube() {
    cat <<'EOF'
{"items":[{"metadata":{"name":"dispatch-a","uid":"uid-a"},"status":{"phase":"Running","containerStatuses":[
  {"name":"envoy-dispatch","containerID":"container-a","restartCount":0}]}},
  {"metadata":{"name":"dispatch-b","uid":"uid-b"},"status":{"phase":"Running","containerStatuses":[
  {"name":"envoy-dispatch","containerID":"container-b","restartCount":0}]}}]}
EOF
  }
  metric=37
  kube_read() {
    [ "$metric" != failed ] || return 1
    printf 'envoy_dispatch_room_sync_sends_total{channel="dispatch_doc_awareness"} %s\n' "$metric"
  }
  outage_awareness_snapshot "$fixture/good" || fail "valid per-process awareness counters were refused"
  jq -e 'length == 2 and all(.[]; .counter == 37 and .restarts == 0) and .[1].uid == "uid-b"' \
    "$fixture/good/awareness.json" >/dev/null || fail "the counter receipt lost a process identity"
  for metric in failed invalid -1 1.5 NaN Inf; do
    if outage_awareness_snapshot "$fixture/$metric" 2>"$fixture/error"; then
      fail "the snapshot accepted a $metric counter reading"
    fi
    [ ! -e "$fixture/$metric/awareness.json" ] || fail "a failed counter read left a successful receipt"
  done
)
pass "awareness counter snapshots retain both process identities and reject failed or invalid metric reads"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  DRIVE_DIR=$tmp/measured-fixture DRIVE_POD=drive-fixture
  mkdir -p -- "$DRIVE_DIR"
  clock=1800000310
  now() { printf '%s\n' "$clock"; }
  kube_read() {
    printf 'open-docs: measured from=%s to=%s\n' \
      "$(date -u -d @1800000300 +%Y-%m-%dT%H:%M:%SZ)" "$(date -u -d @1800000900 +%Y-%m-%dT%H:%M:%SZ)"
  }
  sleep() { printf '%s\n' "$1" >>"$DRIVE_DIR/naps"; clock=$((clock + $1)); }
  drive_state() { echo holding; }
  drive_wait_measured already-warm 400 || fail "an active measured window was refused"
  [ ! -e "$DRIVE_DIR/naps" ] || fail "the elapsed warmup was waited again"
  clock=1800000298
  drive_wait_measured still-warming 400 || fail "the remaining warmup was refused"
  [ "$(wc -l <"$DRIVE_DIR/naps")" = 3 ] || fail "the wait did not stop at the measured boundary"
  clock=1800000900
  if drive_wait_measured ended 400 2>"$DRIVE_DIR/error"; then fail "an ended measured window was accepted"; fi
)
pass "the measured-window wait uses only remaining warmup and refuses a window that already ended"

reset_fake
: >"$fake/kubectl.log"
while IFS='|' read -r bad want; do
  # shellcheck disable=SC2086 # each line is several arguments
  run_cluster open-docs --namespace "$ns" od-refused --multiple 1 $bad
  [[ $RC == 1 ]] && grep -qF -- "$want" "$tmp/out" || fail "open-docs $bad was not refused with '$want'"
done <<'EOF'
--nats-down 15x|--nats-down '15x' is not a whole number of s, m or h
--nats-down 15m --duration 19m|--nats-down 15m needs a --duration of 5 minutes more
--nats-down 2s --duration 10m --count-notifications|--count-notifications and --nats-down
--qualify-handover|--qualify-handover requires --markers
EOF
[ ! -s "$fake/kubectl.log" ] || fail "open-docs read or changed the namespace before it refused its arguments"
pass "open-docs refuses a NATS outage of another shape, one its measured time does not hold, and one beside the notification count"

start_run

: >"$fake/kubectl.log"
FAKE_DRIVE_HOLD=$fake/drive-release bash "$cluster" open-docs --namespace "$ns" od-killed --multiple 1 --warmup 0 --duration 10m --nats-down 1m >"$tmp/open-docs.out" 2>&1 &
od_pid=$!
wait_for "the outage to stop NATS" grep -qF -- "patch statefulset nats " "$fake/kubectl.log"
kill -TERM "$od_pid"
wait "$od_pid" || true
[ "$(nats_scales)" = "0 3 " ] || fail "a TERM in the outage left NATS at '$(nats_scales)'"
[ ! -e "$fake/pods.role.drive.json" ] || fail "a TERM in the outage left the drive's Job"
pass "a TERM in the outage starts NATS again and ends the drive"

rm -f -- "$fake/nats-back"
: >"$fake/kubectl.log"
FAKE_STATEFULSET_RUN=$other_run FAKE_DRIVE_HOLD=$fake/drive-release-other run_cluster open-docs --namespace "$ns" od-foreign --multiple 1 --warmup 0 --duration 10m --nats-down 2s &
od_pid=$!
wait_for "the outage to refuse another run's NATS" grep -qF "statefulset nats does not name run" "$tmp/out"
: >"$fake/drive-release-other"
wait "$od_pid" || true
[ -z "$(nats_scales)" ] || fail "the outage scaled another run's NATS: $(nats_scales)"
jq -e '.reasons | any(.detail | contains("the NATS outage did not run to its end"))' "$run_dir/steps/od-foreign/step-failed.json" >/dev/null ||
  fail "an outage that could not stop NATS did not fail its step"
pass "an outage refuses a StatefulSet that another run labelled"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the outage run exited $RC"
}

part_outage_measures() {

local run_dir odir
export LOADTEST_CLUSTER_ROOT=$tmp/root-outage-measures FAKE_FAST_SLEEP="1 10"

reset_fake
start_run
printf '{"at":"2026-10-28T10:00:00Z","role":"%s","error":""}\n' postgres dispatch >>"$run_dir/cgroup.jsonl"

odir=$run_dir/steps/od-outage
: >"$fake/kubectl.log"
FAKE_DRIVE_HOLD=$fake/nats-back run_cluster open-docs --namespace "$ns" od-outage --multiple 1 --warmup 0 --duration 10m --nats-down 2s
((RC == 1)) || fail "a 2-second outage with no whole sampled minute exited $RC"
[ "$(nats_scales)" = "0 3 " ] || fail "open-docs --nats-down scaled NATS to '$(nats_scales)', not to 0 and back to 3"
[ "$(grep -c -- 'role=nats -o name' "$fake/kubectl.log")" -ge 2 ] || fail "the outage began while a NATS pod was still there"
jq -e '.reasons | map(select(.kind == "open_docs" and (.detail | contains("Postgres")))) | length == 1' "$odir/step-failed.json" >/dev/null ||
  fail "the outage without a CPU measurement did not fail its step: $(cat "$odir/step-failed.json" 2>/dev/null)"
jq -e '(.window_end | fromdate) - (.window_start | fromdate) >= 2' "$odir/outage/meta.json" >/dev/null ||
  fail "outage/meta.json does not hold the outage's window: $(cat "$odir/outage/meta.json" 2>/dev/null)"
[ "$(jq -r .role "$odir/outage/cgroup.jsonl" | sort -u)" = postgres ] ||
  fail "the outage's minutes are not of Postgres alone: $(cat "$odir/outage/cgroup.jsonl" 2>/dev/null)"
jq -e '.postgres_cpu_p95_percent == null and .measurement_complete == false and .expected_minutes == 0
  and .minutes == 0 and .unsampled_minutes == 0 and .listener_restarts == 1' "$odir/outage.json" >/dev/null ||
  fail "outage.json gave a CPU measurement without a whole sampled minute: $(cat "$odir/outage.json" 2>/dev/null)"
pass "open-docs --nats-down stops NATS for its time, restores it, accepts the listener's restart and fails without a whole sampled CPU minute"

rm -f -- "$fake/nats-back"
odir=$run_dir/steps/od-outage-markers
FAKE_DRIVE_STARTED=$(date -u -d "@$((clock_start - 2))" +%Y-%m-%dT%H:%M:%S.000000Z) \
  FAKE_FAST_SLEEP="1 10" FAKE_DRIVE_HOLD=$fake/nats-back \
  run_cluster_fake_clock open-docs --namespace "$ns" od-outage-markers --multiple 1 --markers \
    --warmup 0 --duration 10m --nats-down 1m
((RC == 0)) || fail "marker integrity during a NATS outage without a roll exited $RC: $(cat "$tmp/out")"
[ ! -e "$odir/step-failed.json" ] || fail "ordinary outage markers required owner movement: $(cat "$odir/step-failed.json")"
[ ! -e "$odir/handover.json" ] || fail "ordinary outage markers attached handover evidence"
[ ! -e "$odir/owners.jsonl" ] || fail "ordinary outage markers sampled document owners"
grep -qxF -- "open-docs -recount $odir" "$fake/loadgen.log" || fail "outage markers did not recount marker integrity"
jq -e '.measurement_complete and .awareness_sent == 37' "$odir/outage.json" >/dev/null ||
  fail "ordinary outage markers lost the CPU or awareness report"
rm -f -- "$fake/clock"
pass "ordinary marker integrity during a NATS outage succeeds without owner movement and recounts the markers"

rm -f -- "$fake/nats-back"
: >"$fake/kubectl.log"
FAKE_AWARENESS_READ_FAIL=1 FAKE_DRIVE_HOLD=$fake/nats-back \
  run_cluster open-docs --namespace "$ns" od-outage-read-failed --multiple 1 --warmup 0 --duration 10m --nats-down 2s
((RC == 1)) || fail "an outage whose metric read failed exited $RC"
[ "$(nats_scales)" = "0 3 " ] || fail "a failed metric read left NATS at '$(nats_scales)'"
pass "a failed server counter read fails the outage and restores NATS"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the outage run exited $RC"
}

part_counts() {

local run_dir odir
export LOADTEST_CLUSTER_ROOT=$tmp/root-counts FAKE_FAST_SLEEP="1 10"

reset_fake
write_pods 2
start_run --dispatch-replicas 2

odir=$run_dir/steps/od-count
FAKE_DEALLOC=5 FAKE_DRIVE_HOLD=$fake/count-ended run_cluster open-docs --namespace "$ns" od-count --multiple 1 --warmup 0 --duration 4s --count-notifications
((RC == 0)) || fail "open-docs --count-notifications exited $RC"
[ ! -e "$odir/step-failed.json" ] || fail "the count failed its step: $(<"$odir/step-failed.json")"
[ "$(grep -c '"dispatch_' "$fake/listens")" = 1 ] || fail "the session did not listen on the one channel: $(<"$fake/listens")"
jq -e '.channels == {dispatch_doc_awareness: 3}
  and .total == 3 and .seconds >= 1 and .seconds < 60 and .seconds != 2 and .pg_stat_statements_dealloc == 5 and .pg_stat_activity_calls == 11
  and .pg_stat_activity_statements == [
    {database: "dispatch", calls: 4, query: "select count(*) from pg_stat_activity"},
    {database: "dispatch", calls: 7, query: "select min(backend_xmin) from pg_stat_activity"}]
  and (.began | length) > 0 and (.ended | length) > 0' "$odir/notifications.json" >/dev/null ||
  fail "notifications.json does not count the channel: $(cat "$odir/notifications.json" 2>/dev/null)"
(($(line_of 'pg_stat_statements_reset()') < $(line_of 'sh -c seconds='))) || fail "the statements were not reset before the count"
jq -e 'length == 3' "$odir/pg-stat-statements.json" >/dev/null || fail "open-docs kept no pg_stat_statements"
pass "open-docs --count-notifications listens on the channel in the Postgres pod and writes its count, with the statements of that time"

rm -f -- "$fake/count-ended"
odir=$run_dir/steps/od-count-late
FAKE_COUNT_BEGAN=2026-10-28T10:00:00.000000Z FAKE_DRIVE_HOLD=$fake/count-ended \
  run_cluster open-docs --namespace "$ns" od-count-late --multiple 1 --warmup 0 --duration 4s --count-notifications
((RC == 1)) || fail "a count outside the measured window exited $RC"
jq -e '.reasons == [{kind: "open_docs", detail: "the notification count did not run inside the drive\u0027s measured window (above)"}]' "$odir/step-failed.json" >/dev/null ||
  fail "a count outside the measured window did not fail its step: $(cat "$odir/step-failed.json" 2>/dev/null)"
grep -qxF -- "- open_docs: the notification count did not run inside the drive's measured window (above)" "$odir/REPORT.md" ||
  fail "REPORT.md does not say why the run failed: $(cat "$odir/REPORT.md")"
pass "a count outside the drive's measured window fails the run, and REPORT.md says so"

rm -f -- "$fake/count-ended" "$fake/listens"
odir=$run_dir/steps/od-count-handover
FAKE_PSQL_QUIET=1 FAKE_DRIVE_HOLD=$fake/count-ended run_cluster open-docs --namespace "$ns" od-count-handover --multiple 1 --warmup 0 --duration 4s \
  --count-notifications --markers --qualify-handover
((RC == 0)) || fail "a count beside a handover exited $RC: $(cat "$tmp/out")"
[ -e "$fake/owners-read-in-count" ] || fail "nothing read the documents' owners while the notifications were counted"
jq -e '(.owners | length) > 0 and .owners_unread == 0' "$odir/handover.json" >/dev/null || fail "handover.json holds no owner of the count's time"
jq -e '.channels == {dispatch_doc_awareness: 0} and .total == 0' "$odir/notifications.json" >/dev/null ||
  fail "a channel that stayed quiet is not counted as 0: $(cat "$odir/notifications.json" 2>/dev/null)"
pass "the documents' owners are read while the notifications are counted, and a quiet channel counts 0"

rm -f -- "$fake/count-ended"
FAKE_PSQL_LOST=1 FAKE_DRIVE_HOLD=$fake/count-ended run_cluster open-docs --namespace "$ns" od-lost --multiple 1 --warmup 0 --duration 4s --count-notifications
jq -e '.reasons | map(select(.kind == "open_docs" and (.detail | contains("notification count")))) | length == 1' "$run_dir/steps/od-lost/step-failed.json" >/dev/null ||
  fail "a session that ended before its time is no failure of the step"
[ ! -e "$run_dir/steps/od-lost/notifications.json" ] || fail "a session that ended before its time left a count"
[[ $RC == 1 ]] || fail "open-docs exited $RC for a count that failed"
pass "a count whose session ended early is a failure of the step and no count"

rm -f -- "$fake/count-ended"
FAKE_PSQL_DEAF=1 FAKE_DRIVE_HOLD=$fake/count-ended run_cluster open-docs --namespace "$ns" od-deaf --multiple 1 --warmup 0 --duration 4s --count-notifications
((RC == 1)) || fail "open-docs exited $RC for a count that heard nothing it sent"
[ ! -e "$run_dir/steps/od-deaf/notifications.json" ] || fail "a session that heard none of its own notifications left a count"
grep -qF 'heard 0 of the 2 notifications it sent itself' "$tmp/out" || fail "the count does not say what it did not hear: $(cat "$tmp/out")"
pass "a count that does not hear its own notifications is a failure of the step and no count"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the count's run exited $RC"
}

part_markers() {

local run_dir odir start want
export LOADTEST_CLUSTER_ROOT=$tmp/root-markers FAKE_FAST_SLEEP="1 10"

reset_fake
write_pods 2
start_run --dispatch-replicas 2

odir=$run_dir/steps/od-markers
run_cluster open-docs --namespace "$ns" od-markers --multiple 1 --markers
((RC == 0)) || fail "open-docs --markers exited $RC"
grep -qF 'handover not judged' "$tmp/out" || fail "ordinary marker mode did not say handover was not judged"
start=$(grep -F ' /work/loadgen open-docs ' "$fake/kubectl.log" | tail -n1)
want=" open-docs -url http://dispatch-pods.$ns.svc:8766 -multiple 1 .* -updates-per-minute 1 -markers -pg-file [^ ]*/database-url -out /work/out$"
[[ $start =~ $want ]] || fail "the marker drive does not dial each Dispatch pod: $start"
[[ $(cat "$fake/drive-database") =~ ^600\ postgres://dispatch:[0-9a-f]+@postgres\.$ns\.svc:5432/dispatch\? ]] ||
  fail "the marker drive did not read the copy's database address from a file of mode 600"
for want in markers.json stored-text.jsonl; do
  cmp -s -- "$fake/drive/work/out/$want" "$odir/$want" || fail "open-docs --markers did not copy $want back"
done
pass "open-docs --markers spreads the drive over the Dispatch pods, gives it the copy's database and keeps the marker files"
grep -qxF -- "open-docs -recount $run_dir/steps/od-markers" "$fake/loadgen.log" ||
  fail "the marker run did not recount its integrity evidence"
[ ! -e "$run_dir/steps/od-markers/handover.json" ] || fail "ordinary markers attached handover evidence"

rm -f -- "$fake/owners-read"
FAKE_RECOUNT_FAIL=1 FAKE_DRIVE_HOLD=$fake/owners-read run_cluster open-docs --namespace "$ns" od-unproven \
  --multiple 1 --markers --qualify-handover --warmup 0
((RC == 1)) || fail "a handover that the recount refused exited $RC"
jq -e '.reasons | any(.kind == "open_docs" and (.detail | contains("of the handover failed")))' \
  "$run_dir/steps/od-unproven/step-failed.json" >/dev/null || fail "a handover that the recount refused did not fail the run"
grep -qxF -- "open-docs -recount $run_dir/steps/od-unproven -handover $run_dir/steps/od-unproven/handover.json" "$fake/loadgen.log" ||
  fail "a run without a roll gave the recount no evidence to judge"
pass "a handover that the recount refuses fails the run"

FAKE_RECOUNT_FAIL=1 run_cluster open-docs --namespace "$ns" od-recount-failed --multiple 1 --markers
((RC == 1)) || fail "a rejected marker recount exited $RC"
jq -e '.reasons | any(.kind == "open_docs" and (.detail | contains("markers failed")))' \
  "$run_dir/steps/od-recount-failed/step-failed.json" >/dev/null || fail "a failed recount did not fail the run"

for want in markers.json stored-text.jsonl; do
  odir=$run_dir/steps/od-missing-${want%%.*}
  FAKE_DRIVE_COPY_FAIL=$want run_cluster open-docs --namespace "$ns" "${odir##*/}" --multiple 1 --markers
  ((RC != 0)) || fail "a marker run accepted a failed copy of $want"
  jq -e --arg file "$want" '.reasons | any(.kind == "open_docs" and (.detail | contains($file)))' \
    "$odir/step-failed.json" >/dev/null || fail "the failed evidence copy did not name $want"
  [ ! -e "$fake/pods.role.drive.json" ] || fail "a failed evidence copy left the drive Job"
done
pass "a failed copy of either marker evidence file fails the run and still deletes its drive Job"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the markers' run exited $RC"
}

"part_${cluster_test_part//-/_}"
part_end_check "$cluster_test_part" "$CLUSTER_TEST_MARK" "$fake"
