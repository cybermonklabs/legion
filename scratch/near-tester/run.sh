#!/usr/bin/env bash
set -uo pipefail
# run.sh <production commit> <merge base> <head> <what...>
older=$1 base=$2 head=$3; shift 3
here=$(cd "$(dirname "$0")" && pwd); repo=$(git rev-parse --show-toplevel)
work=$(mktemp -d); export TMPDIR=$work PYTHONPATH=$here PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
echo "cpus: $(nproc); kernel: $(uname -r)"; psql "$LEGION_TEST_PG_DSN" -XqAtc "select version(), 'connections ' || current_setting('max_connections')"
build() {
  git cat-file -e "$2^{commit}" 2>/dev/null || git fetch --quiet --depth 1 origin "$2" || return 1
  git worktree add --quiet --detach "$work/src-$1" "$2" || return 1
  (cd "$work/src-$1/packages/envoy" && go build -ldflags "-X main.buildCommit=$2" -o "$work/$1" ./cmd/dispatch) || return 1
  echo "built $1 from $2"
}
failed=0
part() { echo "=== $*"; "$@" 2>&1 || { echo "!!! failed: $*"; failed=1; }; }
for what in "$@"; do
  case $what in
  keys) for b in "older $older" "base $base" "head $head"; do read -r n c <<<"$b"; [ -x "$work/$n" ] || build "$n" "$c" || exit 3; done ;;
  shared | scale) for b in "older $older" "head $head"; do read -r n c <<<"$b"; [ -x "$work/$n" ] || build "$n" "$c" || exit 3; done ;;
  diff | diffbreak | sharedbase | keysearly | more | meet | meetold | extra | last | lock) for b in "base $base" "head $head"; do read -r n c <<<"$b"; [ -x "$work/$n" ] || build "$n" "$c" || exit 3; done ;;
  esac
  cd "$work"
  case $what in
  binaries) for b in "older $older" "base $base" "head $head"; do read -r n c <<<"$b"; build "$n" "$c" || exit 3; strip "$work/$n" || true; done; mkdir -p /work/out/near && mv "$work/older" "$work/base" "$work/head" /work/out/near/ && ls -la /work/out/near ;;
  shared) part python3 "$here/shared.py" "$work/older" "$work/head" two labels ;;
  lock) part python3 "$here/lock.py" "$work/base" "$work/head" lock ;;
  last) part python3 "$here/last.py" "$work/base" "$work/head" last ;;
  extra) part python3 "$here/extra.py" "$work/base" "$work/head" extra ;;
  meet) part python3 "$here/more.py" "$work/base" "$work/head" meet meet ;;
  meetold) cp "$work/base" "$work/base-again"; part python3 "$here/more.py" "$work/base" "$work/base-again" meetold meet ;;
  more) part python3 "$here/more.py" "$work/base" "$work/head" more ;;
  sharedbase) part python3 "$here/shared.py" "$work/base" "$work/head" twobase ;;
  diff)
    for pair in "1 2" "3 4"; do
      pids=(); for s in $pair; do python3 "$here/diff.py" "$work/base" "$work/head" "d$s" "$s" 240 >"$work/diff$s.out" 2>&1 & pids+=($!); done
      for p in "${pids[@]}"; do wait "$p" || failed=1; done
    done
    for s in 1 2 3 4; do echo "=== diff seed $s"; head -c 24000 "$work/diff$s.out"; echo; tail -n 8 "$work/diff$s.out"; done ;;
  diffbreak) part python3 "$here/diff.py" "$work/base" "$work/head" dbreak 9 80 break ;;
  keysearly) part python3 "$here/keys.py" "$work/head" "$work/base" "$work/head" keysearly 0 1 ;;
  keys) part python3 "$here/keys.py" "$work/older" "$work/base" "$work/head" keys ;;
  scale) part python3 "$here/scale.py" "$work/older" "$work/head" scale ;;
  wide*) [ -d "$work/src-head" ] || git -C "$repo" worktree add --quiet --detach "$work/src-head" "$head" || exit 3; part bash "$here/wide.sh" "$work/src-head" "$here" $(sed 's/wide//; s/./& /g' <<<"$what") ;;
  mutants[012x]) [ -d "$work/src-head" ] || git -C "$repo" worktree add --quiet --detach "$work/src-head" "$head" || exit 3; part bash "$here/mutants.sh" "$work/src-head" "$here" "${what#mutants}"; df -h "$work" | tail -n 1 ;;
  esac
  cd "$repo"
done
exit "$failed"
