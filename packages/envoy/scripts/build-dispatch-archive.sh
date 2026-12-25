#!/usr/bin/env bash
set -euo pipefail
unset TAR_OPTIONS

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
  [[ -n "$web_only" ]] || parts=(envoy-dispatch dispatch.js)
  entry_chunk
  parts+=(web/index.html "$entry")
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

require_commands() {
  local command
  for command in "$@"; do
    command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
  done
}

require_archive_commands() {
  require_commands tar bun sha256sum
  if [[ -z "$web_only" ]]; then
    require_commands go
  fi
}

archive_commit() {
  sha=$commit
  [[ "$sha" =~ ^[0-9a-f]{40}$ ]] || fail "--archive needs --commit <sha>, a full 40-hex sha, which COMMIT records; got $commit."
}

prepare_output() {
  mkdir -p -- "$out"
  out=$(cd -- "$out" && pwd -P)
  readonly out
  if [[ -f "$out/COMMIT" && "$(<"$out/COMMIT")" == "$sha" &&
    -f "$out/web/index.html" && -d "$out/web/assets" ]] &&
    { [[ -n "$web_only" ]] ||
      [[ -x "$out/envoy-dispatch" && -f "$out/dispatch.js" &&
        -d "$out/pmdoc/testdata/corpus" && -f "$out/pmdoc/schema/blocks.json" &&
        -d "$out/text/testdata" ]]; }; then
    receipt "$out already holds the build of $sha. It stays as it is."
    exit 0
  fi
  [[ -z "$(ls -A -- "$out")" ]] ||
    fail "$out is not empty and holds no complete build of $sha. Remove it, or give an empty directory."

  note "building $commit ($sha) in $out/src"
  mkdir -- "$out/src"
}

extract_archive() {
  tar -x -C "$out/src" -f "$archive" || fail "the source archive $archive did not extract into $out/src."
}

build_archive() {
  readonly src=$out/src
  if [[ -n "$node_modules" ]]; then
    tar -xf "$node_modules" -C "$src" || fail "the install $node_modules did not extract into the archive of $sha."
  else
    (cd -- "$src" && bun install --frozen-lockfile --ignore-scripts) || fail "bun install --frozen-lockfile --ignore-scripts failed in the archive of $sha."
  fi
  (cd -- "$src/packages/contracts" && bun run gen:go && bun run build) ||
    fail "the contracts build (gen:go, build) of $sha failed."
  (cd -- "$src/packages/dispatch" && DISPATCH_BUILD="$sha" bun --bun run build:web) || fail "the web build (bun --bun run build:web) of $sha failed."
  [[ -f "$src/packages/dispatch/web/dist/index.html" ]] || fail "the web build of $sha wrote no web/dist/index.html."
  cp -R -- "$src/packages/dispatch/web/dist" "$out/web"
  if [[ -z "$web_only" ]]; then
    cli_script=$src/packages/envoy-client/scripts/build-dispatch-cli.sh
    [[ -f "$cli_script" ]] ||
      fail "$sha has no packages/envoy-client/scripts/build-dispatch-cli.sh. This script builds the dispatch command only with that script."
    bash "$cli_script" "$out" || fail "the dispatch command bundle of $sha failed to build."

    (cd -- "$src/packages/envoy" &&
      GOTOOLCHAIN=${GOTOOLCHAIN:-auto} go build -tags testhooks -ldflags "-X main.buildCommit=$sha" -o "$out/envoy-dispatch" ./cmd/dispatch) ||
      fail "go build ./cmd/dispatch of $sha failed."

    readonly dispatch_dir=$src/packages/envoy/internal/dispatch
    mkdir -p -- "$out/pmdoc/testdata" "$out/pmdoc/schema" "$out/text"
    cp -R -- "$dispatch_dir/pmdoc/testdata/corpus" "$out/pmdoc/testdata/corpus"
    cp -- "$dispatch_dir/pmdoc/schema/blocks.json" "$out/pmdoc/schema/blocks.json"
    cp -R -- "$dispatch_dir/text/testdata" "$out/text/testdata"
  fi

  rm -rf -- "$src" || fail "could not remove $src, the archive the parts of $sha were built in."

  printf '%s\n' "$sha" >"$out/COMMIT"
  receipt "built $commit ($sha) in $out"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  usage() {
    printf 'usage: %s --commit <sha> --archive <tar> [--node-modules <tar>] [--web-only] --out <dir> [--receipt <file>]\n' "$0" >&2
    exit 2
  }

  commit=
  archive=
  node_modules=
  web_only=
  out=
  receipt=
  while (($# > 0)); do
    case "$1" in
    --commit | --archive | --node-modules | --out | --receipt)
      (($# >= 2)) && [[ -n "$2" ]] || usage
      case "$1" in
      --commit) commit=$2 ;;
      --archive) archive=$2 ;;
      --node-modules) node_modules=$2 ;;
      --out) out=$2 ;;
      --receipt) receipt=$2 ;;
      esac
      shift 2
      ;;
    --web-only)
      web_only=1
      shift
      ;;
    *) usage ;;
    esac
  done
  [[ -n "$commit" && -n "$archive" && -n "$out" ]] || usage
  require_archive_commands
  archive_commit
  prepare_output
  extract_archive
  build_archive
fi
