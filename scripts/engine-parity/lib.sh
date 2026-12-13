# lib.sh - the steps of run.sh: a worktree of a revision, the Go dump's build at a revision, and
# the sharded dumps. Sourced, never run; the caller sets tool (this directory), repo (the
# repository), out (the run's directory), shards, engine (auto, host or headless) and worktrees
# (an array its exit trap removes).

# A worktree of a revision with its packages installed, for an engine dump in it.
checkout() { # <name> <rev>
  local tree=$out/$1-worktree
  git -C "$repo" worktree add --quiet --detach "$tree" "$2" > /dev/null
  worktrees+=("$tree")
  (cd "$tree" && bun install --frozen-lockfile > "$out/$1-install.log" 2>&1) ||
    { echo "engine-parity: bun install in the $1 failed ($out/$1-install.log)" >&2; exit 1; }
}

archive_tree() { # <name> <rev or directory>
  local source=$2 root=$out/$1-tree
  rm -rf "$root" && mkdir -p "$root"
  if [ -d "$source" ]; then
    tar -C "$source" -cf - packages/envoy | tar -x -C "$root"
  else
    git -C "$repo" archive "$source" packages/envoy | tar -x -C "$root"
  fi
}

# One Go test binary per revision, built from an archive of its packages/envoy with the dump
# and callers/pmdoc's helpers copied in. An api file or a sentinel that does not compile at the
# revision is left out and named, and the build tried again without it. With cgo, where CC (or
# clang) names a compiler, the binary builds with CGO_ENABLED=1, CC and CXX, as a head whose pmdoc
# runs the engine through cgo needs (the caller's CGO_* flags apply); ENGINE_PARITY_HEAD_PREBUILD,
# where set, is a command run in the archive's tree before the build. Otherwise the build takes the
# caller's environment.
build_dump() { # <name> <rev or directory> [cgo]
  local name=$1 source=$2 root=$out/$1-tree
  archive_tree "$name" "$source"
  local pmdoc=$root/packages/envoy/internal/dispatch/pmdoc
  cp "$tool/dump_test.go" "$pmdoc/zz_engine_parity_dump_test.go"
  for file in "$tool"/callers/pmdoc/*.go; do
    cp "$file" "$pmdoc/zz_engine_parity_$(basename "$file")"
  done
  for file in "$tool"/api/*_test.go; do
    cp "$file" "$pmdoc/zz_engine_parity_api_$(basename "$file")"
  done
  # Each exported sentinel error the revision's own (non-test) files declare, for errors.Is.
  local sentinel sources=()
  for file in "$pmdoc"/*.go; do
    case $file in *_test.go) ;; *) sources+=("$file") ;; esac
  done
  for sentinel in $(sed -nE 's/^[[:space:]]*(var[[:space:]]+)?(Err[A-Z][A-Za-z0-9_]*)[[:space:]]*=.*/\2/p' \
    "${sources[@]}" | sort -u); do
    printf '//go:build engineparity\n\npackage pmdoc\n\nfunc init() { parityErrs["%s"] = %s }\n' \
      "$sentinel" "$sentinel" > "$pmdoc/zz_engine_parity_err_${sentinel}_test.go"
  done
  local cgo=()
  if [ "${3:-}" = cgo ]; then
    if command -v "${CC:-clang}" > /dev/null; then
      cgo=(CGO_ENABLED=1 "CC=${CC:-clang}" "CXX=${CXX:-clang++}")
    fi
    if [ -n "${ENGINE_PARITY_HEAD_PREBUILD:-}" ]; then
      (cd "$root" && bash -c "$ENGINE_PARITY_HEAD_PREBUILD") > "$out/$name.prebuild.log" 2>&1 ||
        { echo "engine-parity: the $name prebuild failed ($out/$name.prebuild.log)" >&2; exit 1; }
    fi
  fi
  local attempt failing
  for attempt in $(seq 1 60); do
    if (cd "$pmdoc" && env "${cgo[@]}" GOWORK=off go test -c -tags engineparity -gcflags=-e -o "$out/$name.test" .) \
      > "$out/$name.build.log" 2>&1; then
      return 0
    fi
    failing=$(grep -oE 'zz_engine_parity_(api|err)_[A-Za-z0-9_]+_test\.go' "$out/$name.build.log" | sort -u || true)
    if [ -z "$failing" ]; then
      echo "engine-parity: the $name dump does not build ($out/$name.build.log)" >&2
      tail -n 20 "$out/$name.build.log" >&2
      exit 1
    fi
    for file in $failing; do
      echo "engine-parity: $name: leaves out ${file#zz_engine_parity_}, which does not compile at this revision" >&2
      rm -f "$pmdoc/$file"
    done
  done
  echo "engine-parity: the $name dump still does not build after 60 tries" >&2
  exit 1
}

# The document-edit operation dump of a revision (ops/docs_dump_test.go), built in the archive
# build_dump made for <name>, in its internal/dispatch/docs, with the same Go environment.
build_ops_dump() { # <name> [cgo]
  local name=$1 docs=$out/$1-tree/packages/envoy/internal/dispatch/docs cgo=()
  if [ "${2:-}" = cgo ] && command -v "${CC:-clang}" > /dev/null; then
    cgo=(CGO_ENABLED=1 "CC=${CC:-clang}" "CXX=${CXX:-clang++}")
  fi
  cp "$tool/ops/docs_dump_test.go" "$docs/zz_engine_parity_docs_test.go"
  cp "$tool/ops/controlled_docs_test.go" "$docs/zz_engine_parity_controlled_test.go"
  local package prefix file sentinel sources=()
  for package in "$docs" "$out/$name-tree/packages/envoy/internal/dispatch/pmdoc"; do
    prefix=""
    sources=()
    if [ "$package" != "$docs" ]; then prefix="pmdoc."; fi
    for file in "$package"/*.go; do
      case $file in *_test.go) ;; *) sources+=("$file") ;; esac
    done
    for sentinel in $(sed -nE 's/^[[:space:]]*(var[[:space:]]+)?(Err[A-Z][A-Za-z0-9_]*)[[:space:]]*=.*/\2/p' "${sources[@]}" | sort -u); do
      {
        printf '//go:build engineparity\n\npackage docs\n\n'
        if [ -n "$prefix" ]; then printf 'import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n\n'; fi
        printf 'func init() { parityControlledErrors["%s"] = %s%s }\n' "$sentinel" "$prefix" "$sentinel"
      } > "$docs/zz_engine_parity_controlled_${prefix}${sentinel}_test.go"
    done
  done
  if ! (cd "$docs" && env "${cgo[@]}" GOWORK=off go test -c -tags engineparity -o "$out/$name-ops.test" .) \
    > "$out/$name-ops.build.log" 2>&1; then
    echo "engine-parity: the $name operation dump does not build ($out/$name-ops.build.log)" >&2
    tail -n 20 "$out/$name-ops.build.log" >&2
    exit 1
  fi
}

ops_dump() { # <binary> <in> <out>
  ENGINE_PARITY_OPS_INPUT=$2 ENGINE_PARITY_OPS_OUT=$3 "$1" -test.run '^TestEngineParityOps$' \
    -test.count=1 -test.timeout=0 > "$3.log" 2>&1 ||
    { echo "engine-parity: the operation dump $(basename "$1") failed ($3.log)" >&2; return 1; }
}

controlled_dump() { # <binary> <in> <out>
  [ -n "${ENGINE_PARITY_CALLER_DATABASE_URL:-}" ] ||
    { echo "engine-parity: controlled callers require ENGINE_PARITY_CALLER_DATABASE_URL (an isolated test server)" >&2; return 2; }
  env -u DISPATCH_TEST_DATABASE_URL_FROM -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    DISPATCH_TEST_DATABASE_URL="$ENGINE_PARITY_CALLER_DATABASE_URL" \
    ENGINE_PARITY_INPUT=$2 ENGINE_PARITY_OUT=$3 "$1" -test.run '^TestEngineParityControlledDocs$' \
    -test.count=1 -test.timeout=0 > "$3.log" 2>&1 ||
    { echo "engine-parity: the controlled caller dump failed" >&2; return 1; }
}

build_caller_dump() { # <name> <rev or directory> <api|judge> [cgo]
  local name=$1 source=$2 kind=$3 root=$out/$1-tree cgo=() package
  [ -d "$root/packages/envoy" ] || archive_tree "$name" "$source"
  case $kind in
    api) package=$root/packages/envoy/internal/dispatch/api ;;
    judge) package=$root/packages/envoy/internal/cipher/judge ;;
    *) echo "engine-parity: no caller dump $kind" >&2; return 2 ;;
  esac
  if [ "${4:-}" = cgo ] && command -v "${CC:-clang}" > /dev/null; then
    cgo=(CGO_ENABLED=1 "CC=${CC:-clang}" "CXX=${CXX:-clang++}")
  fi
  if [ "$name" = head ] && [ -n "${ENGINE_PARITY_HEAD_PREBUILD:-}" ] && [ ! -e "$root/caller-prebuilt" ]; then
    (cd "$root" && bash -c "$ENGINE_PARITY_HEAD_PREBUILD") > "$out/$name-caller.prebuild.log" 2>&1 ||
      { echo "engine-parity: the caller prebuild failed ($out/$name-caller.prebuild.log)" >&2; return 1; }
    touch "$root/caller-prebuilt"
  fi
  local file
  for file in "$tool/callers/$kind/"*_test.go; do
    if [ "$kind" = judge ] && [ "$name" = base ] && [ "$(basename "$file")" = check_outline_test.go ]; then
      continue
    fi
    if [ "$kind" = api ] && [ "$name" = base ] && [ "$(basename "$file")" = outline_dump_test.go ]; then
      continue
    fi
    if [ "$kind" = api ] && [ "$name" != base ] && [ "$(basename "$file")" = item_corpora_test.go ]; then
      continue
    fi
    cp "$file" "$package/zz_engine_parity_$(basename "$file")"
  done
  if [ "$kind" = api ]; then
    for file in "$tool"/callers/pmdoc/*.go; do
      cp "$file" "$root/packages/envoy/internal/dispatch/pmdoc/zz_engine_parity_$(basename "$file")"
    done
  fi
  if ! (cd "$package" && env "${cgo[@]}" GOWORK=off go test -c -tags engineparity -o "$out/$name-$kind.test" .) \
    > "$out/$name-$kind.build.log" 2>&1; then
    echo "engine-parity: the $name $kind caller dump does not build ($out/$name-$kind.build.log)" >&2
    tail -n 20 "$out/$name-$kind.build.log" >&2
    return 1
  fi
}

caller_dump() { # <binary> <test> <in> <out>
  env -u DISPATCH_TEST_DATABASE_URL -u DISPATCH_TEST_DATABASE_URL_FROM \
    ENGINE_PARITY_INPUT=$3 ENGINE_PARITY_OUT=$4 "$1" -test.run "^$2$" \
    -test.count=1 -test.timeout=0 > "$4.log" 2>&1 ||
    { echo "engine-parity: the caller dump $(basename "$1") failed ($4.log)" >&2; return 1; }
}

waitAll() {
  local failed=0 pid
  for pid in "$@"; do wait "$pid" || failed=1; done
  return "$failed"
}

# The dumps of one input file, each split into shards that run side by side and joined in order.
# A shard's log stays in the run's directory.
go_dump() { # <binary> <in> <out>
  local binary=$1 in=$2 result=$3 part pids=()
  split -n "l/$shards" -d -a 3 "$in" "$result.in."
  for part in "$result".in.*; do
    ENGINE_PARITY_INPUT=$part ENGINE_PARITY_OUT=${part/.in./.out.} \
      "$binary" -test.run '^TestEngineParityDump$' -test.count=1 -test.timeout=0 > "$part.log" 2>&1 &
    pids+=($!)
  done
  waitAll "${pids[@]}" || { echo "engine-parity: a shard of $(basename "$binary") failed (logs: $result.in.*.log)" >&2; return 1; }
  cat "$result".out.* > "$result"
  rm -f "$result".in.??? "$result".out.*
}

engine_dump() { # <engine tree> <in> <out> [engine-dump.ts options]
  local root=$1 in=$2 result=$3 part pids=()
  shift 3
  split -n "l/$shards" -d -a 3 "$in" "$result.in."
  for part in "$result".in.*; do
    bun "$tool/engine-dump.ts" --root "$root" --engine "$engine" --in "$part" --out "${part/.in./.out.}" "$@" > "$part.log" 2>&1 &
    pids+=($!)
  done
  waitAll "${pids[@]}" || { echo "engine-parity: a shard of the engine dump failed (logs: $result.in.*.log)" >&2; return 1; }
  cat "$result".out.* > "$result"
  rm -f "$result".in.??? "$result".out.*
}
