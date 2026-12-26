#!/usr/bin/env bash
set -euo pipefail

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$gen/../../../../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$root/bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mode=${1:-all}
case $mode in all|archives|cached-base|cached-head|no-base|bad-sums|proxy) ;; *) exit 2 ;; esac

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=commit.gpgsign GIT_CONFIG_VALUE_0=false
export GIT_CONFIG_KEY_1=tag.gpgSign GIT_CONFIG_VALUE_1=false
export GOTOOLCHAIN=local GOWORK=off GOENV=off CGO_ENABLED=0
export GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE=
export GOPROXY=file://$work/proxy GOMODCACHE=$work/modcache GOPATH=$work/gopath
export GOFLAGS=-modcacherw
mkdir -p "$work/proxy" "$work/bin"

python3 - "$work/proxy" <<'PY'
import json
import pathlib
import sys
import zipfile

proxy = pathlib.Path(sys.argv[1]) / "example.com/pmdoc-dependency/@v"
proxy.mkdir(parents=True)
for version, value in [("v1.0.0", "old-dependency"), ("v1.1.0", "root-dependency")]:
    mod = "module example.com/pmdoc-dependency\n\ngo 1.22\n"
    (proxy / (version + ".mod")).write_text(mod)
    (proxy / (version + ".info")).write_text(json.dumps({"Version": version}))
    with zipfile.ZipFile(proxy / (version + ".zip"), "w") as archive:
        prefix = "example.com/pmdoc-dependency@" + version + "/"
        archive.writestr(prefix + "go.mod", mod)
        archive.writestr(prefix + "value.go", 'package dependency\nconst Value = "' + value + '"\n')
(proxy / "list").write_text("v1.0.0\nv1.1.0\n")
PY

repo=$work/repo
pmdoc=$repo/packages/envoy/internal/dispatch/pmdoc
mkdir -p "$pmdoc/gen" "$pmdoc/testdata/corpus" "$pmdoc/testdata/corpus-display"
cp "$gen/differential.sh" "$pmdoc/gen/differential.sh"
printf 'fixture\n' > "$pmdoc/testdata/corpus/fixture.md"
printf 'fixture\n' > "$pmdoc/testdata/corpus-display/fixture.md"
cat > "$work/reading.go" <<'GO'
package pmdoc

import (
	"fmt"
	"os"
	"testing"
)

func TestSelectedMetadata(t *testing.T) {
	if got, want := Selected(), os.Getenv("PMDOC_LAYOUT_WANT"); got != want {
		t.Fatalf("selected source and module dependency = %q, want %q", got, want)
	}
	fmt.Println("SELECTED " + Selected())
}
GO
cp "$work/reading.go" "$pmdoc/differential_test.go"
cat > "$pmdoc/selected.go" <<'GO'
package pmdoc

import dependency "example.com/pmdoc-dependency"

func Selected() string { return "old:" + dependency.Value }
GO
printf 'module example.com/old-envoy\n\ngo 1.22\n\nrequire example.com/pmdoc-dependency v1.0.0\n' > "$repo/packages/envoy/go.mod"
printf 'go 1.22\n\nuse ./packages/envoy\n' > "$repo/go.work"
go -C "$repo/packages/envoy" mod tidy
go -C "$repo/packages/envoy" mod download

git -C "$repo" init -q -b main
git -C "$repo" add .
git -C "$repo" commit -qm 'chore: old module fixture'
old=$(git -C "$repo" rev-parse HEAD)

rm "$repo/go.work" "$repo/packages/envoy/go.mod" "$repo/packages/envoy/go.sum"
printf 'module example.com/root-repository\n\ngo 1.22\n\nrequire example.com/pmdoc-dependency v1.1.0\n' > "$repo/go.mod"
cat > "$pmdoc/selected.go" <<'GO'
package pmdoc

import dependency "example.com/pmdoc-dependency"

func Selected() string { return "root:" + dependency.Value }
GO
go -C "$repo" mod tidy
go -C "$repo" mod download
git -C "$repo" add -A
git -C "$repo" commit -qm 'chore: root module fixture'
folded=$(git -C "$repo" rev-parse HEAD)

printf 'base\n' > "$work/state"
git -C "$repo" archive --format=tar --output="$work/old.tar" "$old" packages/envoy
git -C "$repo" archive --format=tar --output="$work/root.tar" "$folded" go.mod go.sum packages/envoy

cat > "$work/bin/bun" <<'SH'
#!/usr/bin/env bash
exit 91
SH
chmod +x "$work/bin/bun"
printf 'module example.com/wrong-checkout\n\ngo 1.99\n' > "$repo/go.mod"
printf 'package pmdoc\nfunc Selected() string { return "wrong-checkout" }\n' > "$pmdoc/selected.go"

selected_binary() {
  local name=$1 binary=$2 want=$3 status=0 output
  if [ ! -x "$binary" ]; then
    check "$name produces a test binary" false
    return
  fi
  output=$(PMDOC_LAYOUT_WANT="$want" "$binary" -test.run '^TestSelectedMetadata$' -test.count=1 2>&1) || status=$?
  check "$name runs with its selected source and dependency ($output)" "$(is "$status" 0)"
}

archive_case() {
  local name=$1 base=$2 head=$3 base_want=$4 head_want=$5 out=$work/$1
  env -u CI_COMPARISON_KIND PATH="$work/bin:$PATH" PMDOC_DIFF_SHARDS=1 \
    bash "$pmdoc/gen/differential.sh" --base "$base" --head "$head" --out "$out" \
    > "$work/$name.stdout" 2> "$work/$name.stderr" || true
  if [ ! -x "$out/base.test" ] || [ ! -x "$out/head.test" ]; then
    cat "$work/$name.stderr" >&2
  fi
  selected_binary "$name base" "$out/base.test" "$base_want"
  selected_binary "$name head" "$out/head.test" "$head_want"
}

if [ "$mode" = all ] || [ "$mode" = archives ]; then
  archive_case old-base-old-head "$old" "$old" old:old-dependency old:old-dependency
  archive_case old-base-root-head "$old" "$folded" old:old-dependency root:root-dependency
  archive_case root-base-old-head "$folded" "$old" root:root-dependency old:old-dependency
fi

if [ "$mode" = all ] || [ "$mode" = no-base ]; then
  out=$work/no-base
  env CI_COMPARISON_KIND=none PATH="$work/bin:$PATH" PMDOC_DIFF_SHARDS=1 \
    bash "$pmdoc/gen/differential.sh" --head "$folded" --out "$out" \
    > "$work/no-base.stdout" 2> "$work/no-base.stderr" || true
  if [ ! -x "$out/head.test" ]; then cat "$work/no-base.stderr" >&2; fi
  selected_binary 'no-base root head' "$out/head.test" root:root-dependency
  check 'no-base builds no base binary' "$(if [ ! -e "$out/base.test" ]; then echo true; else echo false; fi)"
fi

if [ "$mode" = all ] || [ "$mode" = cached-base ] || [ "$mode" = bad-sums ]; then
  goroot=$(go env GOROOT)
  go_arg=$(realpath --relative-to="$work" "$goroot/bin/go")
  for layout in old root; do
    if [ "$mode" = bad-sums ]; then break; fi
    status=0
    (cd "$work" && bash "$gen/differential-build.sh" base "$go_arg" proxy "$layout.tar" \
      "cached-$layout" state reading.go) > "$work/cached-$layout.log" 2>&1 || status=$?
    if [ "$status" != 0 ]; then cat "$work/cached-$layout.log" >&2; fi
    check "$layout cached base builds offline" "$(is "$status" 0)"
    selected_binary "$layout cached base" "$work/cached-$layout/pmdoc.test" \
      "$(if [ "$layout" = old ]; then printf old:old-dependency; else printf root:root-dependency; fi)"
  done
  if [ "$mode" = all ] || [ "$mode" = cached-base ]; then
    printf 'none\n' > "$work/none-state"
    status=0
    (cd "$work" && bash "$gen/differential-build.sh" base "$go_arg" - - cached-none none-state reading.go) \
      > "$work/cached-none.log" 2>&1 || status=$?
    check 'cached no-base needs no metadata or proxy' "$(is "$status|$(cat "$work/cached-none/state")" '0|none')"
    check 'cached no-base creates no test binary' \
      "$(if [ ! -e "$work/cached-none/pmdoc.test" ]; then echo true; else echo false; fi)"
  fi
  if [ "$mode" = all ] || [ "$mode" = bad-sums ]; then
    mkdir "$work/bad-sums"
    tar -xf "$work/root.tar" -C "$work/bad-sums"
    printf 'example.com/pmdoc-dependency v1.1.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n' \
      > "$work/bad-sums/go.sum"
    tar -cf "$work/bad-sums.tar" -C "$work/bad-sums" .
    status=0
    (cd "$work" && bash "$gen/differential-build.sh" base "$go_arg" proxy bad-sums.tar \
      cached-bad-sums state reading.go) > "$work/bad-sums.log" 2>&1 || status=$?
    check 'cached root base refuses a selected commit with a wrong dependency checksum' \
      "$(if [ "$status" != 0 ] && [ ! -e "$work/cached-bad-sums/pmdoc.test" ]; then echo true; else echo false; fi)"
    check 'the wrong-checksum control reaches dependency verification' \
      "$(contains "$(cat "$work/bad-sums.log")" 'checksum mismatch')"
  fi
fi

if [ "$mode" = all ] || [ "$mode" = cached-head ]; then
  goroot=$(go env GOROOT)
  go_arg=$(realpath --relative-to="$work" "$goroot/bin/go")
  printf 'packages/envoy/\n' > "$work/paths"
  for layout in old root; do
    mkdir "$work/head-$layout"
    tar -xf "$work/$layout.tar" -C "$work/head-$layout"
    (cd "$work/head-$layout" && find . -type f -print | LC_ALL=C sort) > "$work/head-$layout.files"
    : > "$work/head-$layout.manifest"
    while IFS= read -r path; do
      printf '%s\t%s\n' "$work/head-$layout/${path#./}" "${path#./}" >> "$work/head-$layout.manifest"
    done < "$work/head-$layout.files"
    status=0
    (cd "$work" && bash "$gen/differential-build.sh" head "$go_arg" proxy "$work/head-$layout.manifest" \
      "cached-head-$layout.test" paths) > "$work/head-$layout.log" 2>&1 || status=$?
    if [ "$status" != 0 ]; then cat "$work/head-$layout.log" >&2; fi
    check "$layout cached head builds from repository-relative source paths" "$(is "$status" 0)"
    selected_binary "$layout cached head" "$work/cached-head-$layout.test" \
      "$(if [ "$layout" = old ]; then printf old:old-dependency; else printf root:root-dependency; fi)"
  done
fi

if [ "$mode" = proxy ]; then
  goroot=$(go env GOROOT)
  for layout in old root; do
    fixture=$work/proxy-$layout
    mkdir -p "$fixture/bazel/go" "$fixture/bazel/tools" "$fixture/host-sdk" "$fixture/tar" \
      "$fixture/sdk/bin" "$fixture/rules-go/go"
    cp "$root/bazel/go/module_proxy.bzl" "$root/bazel/go/module-proxy.sh" "$fixture/bazel/go/"
    cp "$root/bazel/tools/go-module-pinned.sh" "$fixture/bazel/tools/"
    cp "$root/bazel/change-base-archive.sh" "$fixture/bazel/"
    printf 'exports_files(["module_proxy.bzl", "module-proxy.sh"])\n' > "$fixture/bazel/go/BUILD.bazel"
    cp "$root/.bazelversion" "$fixture/.bazelversion"
    printf 'exports_files(["go-module-pinned.sh"])\n' > "$fixture/bazel/tools/BUILD.bazel"
    printf 'exports_files(["change-base-archive.sh"])\n' > "$fixture/bazel/BUILD.bazel"
    printf 'exports_files(["state"])\n' > "$fixture/BUILD.bazel"
    printf 'base\n' > "$fixture/state"
    printf 'module(name = "fixture_sdk")\n' > "$fixture/host-sdk/MODULE.bazel"
    printf 'exports_files(["defs.bzl"])\n' > "$fixture/host-sdk/BUILD.bazel"
    printf 'HOST_COMPATIBLE_SDK = Label("@@//sdk:ROOT")\n' > "$fixture/host-sdk/defs.bzl"
    printf 'module(name = "fixture_tar")\n' > "$fixture/tar/MODULE.bazel"
    printf 'exports_files(["tar"])\n' > "$fixture/tar/BUILD.bazel"
    ln -s "$(command -v tar)" "$fixture/tar/tar"
    printf 'module(name = "fixture_rules_go")\n' > "$fixture/rules-go/MODULE.bazel"
    printf 'toolchain_type(name = "toolchain", visibility = ["//visibility:public"])\n' > "$fixture/rules-go/go/BUILD.bazel"
    printf 'exports_files(["ROOT"])\n' > "$fixture/sdk/BUILD.bazel"
    : > "$fixture/sdk/ROOT"
    cat > "$fixture/sdk/bin/go" <<SH
#!/usr/bin/env bash
export GOROOT="$goroot" GOPROXY="file://$work/proxy" GOSUMDB=off
exec "$goroot/bin/go" "\$@"
SH
    chmod +x "$fixture/sdk/bin/go"
    mkdir "$fixture/files"
    tar -xf "$work/$layout.tar" -C "$fixture/files"
    cat > "$fixture/MODULE.bazel" <<'BZL'
module(name = "pmdoc_proxy_fixture")
local_repository = use_repo_rule("@bazel_tools//tools/build_defs/repo:local.bzl", "local_repository")
local_repository(name = "go_host_compatible_sdk_label", path = "host-sdk")
local_repository(name = "tar", path = "tar")
local_repository(name = "rules_go", path = "rules-go")
pinned_go_module_proxy = use_repo_rule("//bazel/go:module_proxy.bzl", "pinned_go_module_proxy")
pinned_go_module_proxy(
    name = "selected_proxy",
    base_module = "packages/envoy",
    base_state = "//:state",
)
BZL
    status=0
    (cd "$fixture" && bazel --ignore_all_rc_files --batch --host_jvm_args=-Xmx512m \
      --output_user_root="$work/bazel-$layout" query --lockfile_mode=off --noenable_workspace \
      --output=location @selected_proxy//:proxy) > "$work/proxy-$layout.stdout" 2> "$work/proxy-$layout.stderr" || status=$?
    if [ "$status" != 0 ]; then cat "$work/proxy-$layout.stderr" >&2; fi
    check "$layout selected-base proxy resolves through the actual repository rule" "$(is "$status" 0)"
    if [ "$status" = 0 ]; then
      location=$(cat "$work/proxy-$layout.stdout")
      build_file=${location%%:*}
      resolved=${build_file%/BUILD.bazel}
      mkdir "$work/resolved-$layout"
      tar -xf "$resolved/files.tar" -C "$work/resolved-$layout"
      version=v1.0.0 other=v1.1.0
      if [ "$layout" = root ]; then version=v1.1.0 other=v1.0.0; fi
      check "$layout proxy keeps its own selected dependency version" \
        "$(if [ -f "$work/resolved-$layout/example.com/pmdoc-dependency/@v/$version.zip" ] &&
          [ ! -e "$work/resolved-$layout/example.com/pmdoc-dependency/@v/$other.zip" ]; then echo true; else echo false; fi)"
    fi
  done
fi

summary 'differential readers preserve selected-commit module metadata'
