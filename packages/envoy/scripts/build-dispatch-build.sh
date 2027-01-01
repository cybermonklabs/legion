#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s (--commit <sha|tag> | --previous-release) (--out <dir> [--receipt <file>] | --resolve)\n       %s --previous-release --resolve-tag\n       %s --commit <sha> --archive <tar> [--node-modules <tar>] [--web-only | --listener | --gotags <tags>] --out <dir> [--receipt <file>]\n       %s --commit <sha|tag> --listener --out <dir>\n       %s --commit <sha|tag> --repo <git-dir> --web-only --out <dir> [--receipt <file>]\n' "$0" "$0" "$0" "$0" "$0" >&2
  exit 2
}

fail() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
}

entry_chunk() {
  local -r page=$out/web/index.html
  local -r pattern='<script type="module" crossorigin src="(/assets/[^"]+\.js)"></script>'
  local html chunks=()
  html=$(<"$page")
  while [[ "$html" =~ $pattern ]]; do
    chunks+=("${BASH_REMATCH[1]}")
    html=${html#*"${BASH_REMATCH[0]}"}
  done
  ((${#chunks[@]} > 0)) ||
    fail "$page names no entry chunk, no <script type=\"module\" crossorigin src=\"/assets/<name>.js\"></script>."
  ((${#chunks[@]} == 1)) || fail "$page names ${#chunks[@]} entry chunks (${chunks[*]}), not one."
  entry=web${chunks[0]}
  [[ -f "$out/$entry" ]] || fail "$page names the entry chunk ${chunks[0]}, which is not a file of $out/web."
}

receipt() {
  local parts=() digests lines entry script
  if [[ -n "$listener" ]]; then
    parts=(listener)
  else
    [[ -n "$web_only" ]] || parts=(envoy-dispatch dispatch.js)
    entry_chunk
    parts+=(web/index.html "$entry")
  fi
  digests=$(cd -- "$out" && sha256sum -- "${parts[@]}") || fail "sha256sum could not read the parts of the build in $out."
  printf -v lines 'build-dispatch-build: %s\n%s\n' "$1" "$digests"
  if [[ -n "$receipt" ]]; then
    (
      shopt -s nullglob dotglob
      [[ "${entry#web/assets/}" != */* ]] ||
        fail "$out/web/index.html names $entry, which is not an immediate file of $out/web/assets."
      mkdir -- "$receipt.scripts" || fail "could not create the JavaScript snapshot $receipt.scripts."
      for script in "$out/web/assets/"*.js; do
        [[ -f "$script" && ! -L "$script" ]] || fail "$script is not a regular JavaScript file."
        cp -- "$script" "$receipt.scripts/${script##*/}" ||
          fail "could not copy $script into the JavaScript snapshot $receipt.scripts."
      done
    ) || fail "could not write the receipt to $receipt."
    printf '%s' "$lines" >"$receipt" || fail "could not write the receipt to $receipt."
  fi
  printf '%s' "$lines" >&2
}

commit=
previous_release=
resolve=
web_only=
listener=
repo=
archive=
node_modules=
gotags=
out=
receipt=
while (($# > 0)); do
  case "$1" in
  --commit)
    (($# >= 2)) || usage
    commit=$2
    shift 2
    ;;
  --previous-release)
    previous_release=1
    shift
    ;;
  --resolve)
    resolve=commit
    shift
    ;;
  --resolve-tag)
    resolve=tag
    shift
    ;;
  --web-only)
    web_only=1
    shift
    ;;
  --listener)
    listener=1
    shift
    ;;
  --repo)
    (($# >= 2)) || usage
    repo=$2
    shift 2
    ;;
  --archive)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    archive=$2
    shift 2
    ;;
  --node-modules)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    node_modules=$2
    shift 2
    ;;
  --gotags)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    gotags=$2
    shift 2
    ;;
  --out)
    (($# >= 2)) || usage
    out=$2
    shift 2
    ;;
  --receipt)
    (($# >= 2)) || usage
    [[ -n "$2" ]] || usage
    receipt=$2
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n "$out" && -z "$resolve" || -z "$out" && -n "$resolve" ]] || usage
[[ -n "$commit" && -z "$previous_release" || -z "$commit" && -n "$previous_release" ]] || usage
[[ "$resolve" != tag || -n "$previous_release" ]] || usage
[[ -z "$previous_release" || -z "$repo" ]] || usage
[[ -z "$repo" || -z "$archive" ]] || usage
[[ -z "$repo" || -n "$web_only" ]] || usage
[[ -z "$resolve" || -z "$web_only" ]] || usage
[[ -z "$resolve" || -z "$receipt" ]] || usage
[[ -z "$resolve" || -z "$repo" ]] || usage
[[ -z "$resolve" || -z "$node_modules" ]] || usage
[[ -z "$gotags" || -n "$archive" && -z "$web_only" ]] || usage
[[ -z "$resolve" || -z "$archive" ]] || usage
[[ -z "$listener" || -z "$web_only$repo$receipt$gotags" ]] || usage

required=()
[[ -n "$archive" && ( -n "$node_modules" || -n "$listener" ) ]] || required+=(git)
[[ -z "$previous_release" ]] || required+=(gh)
if [[ -z "$resolve" ]]; then
  required+=(tar sha256sum)
  [[ -n "$listener" ]] || required+=(bun)
  [[ -n "$web_only" ]] || required+=(go)
fi
for command in "${required[@]}"; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
readonly release_floor=legion-envoy-v90.0.0
source_repo=${repo:-$root}
readonly source_repo

if [[ -n "$previous_release" ]]; then
  release_base=origin/main
  git -C "$root" rev-parse --verify --quiet "${release_base}^{commit}" >/dev/null ||
    fail "this repository has no release base $release_base. Fetch that base and the release tags, then run this script again."
  base=$(git -C "$root" merge-base HEAD "$release_base") || fail "HEAD and $release_base have no merge base."
  tags=$(git -C "$root" tag --list 'legion-envoy-v*' --sort=-v:refname --merged "$base") ||
    fail "git could not list the legion-envoy-v* tags in the history of $base."
  [[ -n "$tags" ]] ||
    fail "no legion-envoy-v* tag is an ancestor of the merge base $base of HEAD and $release_base. Fetch the tags, then run this script again."
  commit=$("$root/packages/envoy/scripts/newest-public-release.sh" <<<"$tags") ||
    fail "the previous release is unknown, because a release could not be read. Run this script again, or name the release with --commit."
  [[ -n "$commit" ]] ||
    fail "no legion-envoy-v* tag in the history of $base has a public release. Fetch the tags, then run this script again."
  note "the previous release is $commit (the newest public legion-envoy-v* release in the history of $base)"
fi

if [[ -n "$archive" ]]; then
  sha=$commit
  [[ "$sha" =~ ^[0-9a-f]{40}$ ]] || fail "--archive needs --commit <sha>, a full 40-hex sha, which COMMIT records; got $commit."
else
  sha=$(git -C "$source_repo" rev-parse --verify --quiet "$commit^{commit}") ||
    fail "$commit is not a commit of $source_repo."
  if [[ -z "$repo" ]]; then
    git -C "$root" merge-base --is-ancestor "$sha" HEAD ||
      fail "$commit ($sha) is not an ancestor of HEAD. Give a commit in the history of HEAD."
  fi
fi

if [[ -z "$web_only" && -z "$repo" && -z "$archive" ]]; then
  floor_sha=$(git -C "$root" rev-parse --verify --quiet "$release_floor^{commit}") ||
    fail "this repository has no tag $release_floor, the oldest release a build of this script may be. Fetch the tags, then run this script again."
  git -C "$root" merge-base --is-ancestor "$floor_sha" "$sha" ||
    fail "$commit ($sha) is older than the release $release_floor. It is the rollback floor, so a build of this script by tag or commit takes no earlier release. Bazel's release builds come from --archive and need only FLOOR_COMMIT of dispatch-build-pins.txt to be older (release-source.sh)."
fi
if [[ -n "$resolve" ]]; then
  if [[ "$resolve" == tag ]]; then sha=$commit; fi
  printf '%s\n' "$sha"
  exit 0
fi

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
readonly out
if [[ -f "$out/COMMIT" && "$(<"$out/COMMIT")" == "$sha" ]] &&
  { [[ -n "$listener" && -x "$out/listener" ]] ||
    { [[ -z "$listener" && -f "$out/web/index.html" && -d "$out/web/assets" ]] &&
      { [[ -n "$web_only" ]] ||
        [[ -x "$out/envoy-dispatch" && -f "$out/dispatch.js" &&
          -d "$out/pmdoc/testdata/corpus" && -f "$out/pmdoc/schema/blocks.json" &&
          -d "$out/text/testdata" ]]; }; }; }; then
  receipt "$out already holds the build of $sha. It stays as it is."
  exit 0
fi
[[ -z "$(ls -A -- "$out")" ]] ||
  fail "$out is not empty and holds no complete build of $sha. Remove it, or give an empty directory."

note "building $commit ($sha) in $out/src"
mkdir -- "$out/src"
if [[ -n "$archive" ]]; then
  tar -x -C "$out/src" -f "$archive" || fail "the source archive $archive did not extract into $out/src."
else
  git -C "$source_repo" archive "$sha" | tar -x -C "$out/src" || fail "the archive of $sha did not extract into $out/src."
fi
readonly src=$out/src

if [[ -n "$listener" ]]; then
  (cd -- "$src/packages/envoy" &&
    GOTOOLCHAIN=${GOTOOLCHAIN:-auto} go build -o "$out/listener" ./cmd/listener) ||
    fail "go build ./cmd/listener of $sha failed."
else
  if [[ -n "$node_modules" ]]; then
    tar -xf "$node_modules" -C "$src" || fail "the install $node_modules did not extract into the archive of $sha."
  else
    (cd -- "$src" && bun install --frozen-lockfile --ignore-scripts) || fail "bun install --frozen-lockfile --ignore-scripts failed in the archive of $sha."
  fi
  generation=$(cd -- "$src/packages/contracts" && bun -e '
    const { scripts } = await Bun.file("package.json").json();
    process.stdout.write("gen:go:envoy-web" in scripts ? "gen:go:envoy-web" : "gen:go");
  ') || fail "could not read the contracts' generation commands of $sha."
  readonly generation
  (cd -- "$src/packages/contracts" && bun run "$generation" && bun run build) ||
    fail "the contracts build ($generation, build) of $sha failed."
  (cd -- "$src/packages/dispatch" && DISPATCH_BUILD="$sha" bun --bun run build:web) || fail "the web build (bun --bun run build:web) of $sha failed."
  [[ -f "$src/packages/dispatch/web/dist/index.html" ]] || fail "the web build of $sha wrote no web/dist/index.html."
  cp -R -- "$src/packages/dispatch/web/dist" "$out/web"
  if [[ -z "$web_only" ]]; then
    cli_script=$src/packages/envoy-client/scripts/build-dispatch-cli.sh
    [[ -f "$cli_script" ]] ||
      fail "$sha has no packages/envoy-client/scripts/build-dispatch-cli.sh. This script builds the dispatch command only with that script."
    bash "$cli_script" "$out" || fail "the dispatch command bundle of $sha failed to build."

    (cd -- "$src/packages/envoy" &&
      GOTOOLCHAIN=${GOTOOLCHAIN:-auto} go build -tags "testhooks${gotags:+,$gotags}" -ldflags "-X main.buildCommit=$sha" -o "$out/envoy-dispatch" ./cmd/dispatch) ||
      fail "go build ./cmd/dispatch of $sha failed."

    readonly dispatch_dir=$src/packages/envoy/internal/dispatch
    mkdir -p -- "$out/pmdoc/testdata" "$out/pmdoc/schema" "$out/text"
    cp -R -- "$dispatch_dir/pmdoc/testdata/corpus" "$out/pmdoc/testdata/corpus"
    cp -- "$dispatch_dir/pmdoc/schema/blocks.json" "$out/pmdoc/schema/blocks.json"
    cp -R -- "$dispatch_dir/text/testdata" "$out/text/testdata"
  fi
fi

rm -rf -- "$src" || fail "could not remove $src, the archive the parts of $sha were built in."

printf '%s\n' "$sha" >"$out/COMMIT"
receipt "built $commit ($sha) in $out"
