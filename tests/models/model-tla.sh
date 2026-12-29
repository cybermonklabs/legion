#!/usr/bin/env bash
set -euo pipefail

usage='usage: model-tla.sh <quint> <quint row> <apalache row> <quint home marker> <java release> <java row> <tar> <git> <bound s> <archive>.tar <main> <module> <patch or -> <model file>...'
fail_usage() {
  echo "model-tla.sh: $1; $usage" >&2
  exit 2
}
[[ $# -ge 14 ]] || fail_usage "too few arguments"
root=$PWD
quint=$root/$1 quint_row=$2 apalache_row=$3 home_marker=$4 java_release=$5 java_row=$6 tar=$root/$7 git=$root/$8
bound=$9 archive=${10} main=${11} module=${12} patch=${13}
shift 13
sources=("$@")
[[ $bound =~ ^[1-9][0-9]*$ ]] || fail_usage "bound $bound is not a whole number of seconds"
[[ $archive == *.tar ]] || fail_usage "$archive names no archive"
[[ $module =~ ^[A-Za-z][A-Za-z0-9_]*$ ]] || fail_usage "$module is no module name"
home=$root/${home_marker%/*}
java_home=$root/${java_release%/*}
unset CDPATH LD_LIBRARY_PATH LD_PRELOAD TAR_OPTIONS
export LC_ALL=C

clock() {
  local uptime rest
  read -r uptime rest </proc/uptime
  if [[ ! $uptime =~ ^([0-9]+)\.([0-9]{2})$ ]]; then
    echo "model-tla.sh: /proc/uptime holds no uptime to measure the deadline with: $uptime" >&2
    exit 2
  fi
  now=$((10#${BASH_REMATCH[1]} * 100 + 10#${BASH_REMATCH[2]}))
}
clock
deadline=$((now + bound * 100))

pin() {
  local row=$1 name=$2 fields
  read -r -d '' -a fields <"$root/$row" || true
  if [[ ${#fields[@]} -ne 3 || (${fields[0]} != "$name" && ${fields[0]} != "$name-aarch64") ]]; then
    echo "model-tla.sh: $row does not name a $name pin row" >&2
    exit 1
  fi
  printf '%s' "${fields[1]}"
}

bounded() {
  local what=$1 output=$2 left status=0 group seconds
  shift 2
  clock
  left=$((deadline - now))
  if ((left <= 0)); then
    printf 'model-tla.sh: %s did not start within the %d s bound of %s\n' "$what" "$bound" "$archive" >&2
    exit 1
  fi
  printf -v seconds '%d.%02d' $((left / 100)) $((left % 100))
  if [[ $output == "$scratch/log" ]]; then
    timeout -s KILL "$seconds" "$@" >"$scratch/log" 2>&1 &
  else
    timeout -s KILL "$seconds" "$@" 2>"$scratch/log" >"$output" &
  fi
  group=$!
  wait "$group" 2>/dev/null || status=$?
  kill -KILL -- "-$group" 2>/dev/null || true
  out=$(<"$scratch/log") || {
    printf 'model-tla.sh: %s: could not read its output\n' "$what" >&2
    exit 1
  }
  clock
  if [[ $status -eq 137 ]] && ((now >= deadline)); then
    printf 'model-tla.sh: %s did not finish within the %d s bound of %s; its process group was killed:\n%s\n' "$what" "$bound" "$archive" "$out" >&2
    exit 1
  fi
  return "$status"
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
[[ $scratch == /* ]] || scratch=$root/$scratch

version=$(pin "$quint_row" quint)
apalache=$(pin "$apalache_row" apalache)
java_version=$(pin "$java_row" temurin-jre)
if ! bounded "$quint --version" "$scratch/log" "$quint" --version; then
  printf 'model-tla.sh: %s --version failed: %s\n' "$quint" "$out" >&2
  exit 1
fi
read -r -d '' got <<<"$out" || true
if [[ $got != "$version" ]]; then
  echo "model-tla.sh: $quint --version gave $got, want pinned Quint $version" >&2
  exit 1
fi
jar=$home/apalache-dist-$apalache/apalache/lib/apalache.jar
launcher=$home/apalache-dist-$apalache/apalache/bin/apalache-mc
if [[ ! -f $jar || ! -x $launcher ]]; then
  echo "model-tla.sh: $home lacks the pinned Apalache $apalache ($jar and an executable $launcher)" >&2
  exit 1
fi
if [[ ! -x $java_home/bin/java ]] || ! grep -qxF "JAVA_VERSION=\"$java_version\"" "$java_home/release"; then
  echo "model-tla.sh: $java_home is not the pinned Temurin JRE $java_version" >&2
  exit 1
fi
found=
for source in "${sources[@]}"; do
  if [[ $source == /* || $source == bazel-out/* || $source == external/* || $source == ../* || $source == */../* || ! -f $source ]]; then
    echo "model-tla.sh: model file $source is not a source file of this repository" >&2
    exit 1
  fi
  [[ $source != "$main" ]] || found=1
done
[[ -n $found ]] || fail_usage "the model files do not include $main"

tree=$scratch/tree
mkdir -- "$tree" "$scratch/out"
for source in "${sources[@]}"; do
  mkdir -p -- "$tree/${source%/*}"
  cp --dereference -- "$source" "$tree/$source"
  chmod 0644 -- "$tree/$source"
done
if [[ $patch != - ]]; then
  status=0
  (cd -- "$tree" && HOME=$scratch GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
    bounded "git apply -p1 $patch" "$scratch/log" "$git" apply -p1 "$root/$patch") || status=$?
  if [[ $status -ne 0 ]]; then
    printf 'model-tla.sh: %s: git apply -p1 %s failed:\n%s\n' "$archive" "$patch" "$(<"$scratch/log")" >&2
    exit 1
  fi
  mapfile -t present < <(cd -- "$tree" && find . -type f -printf '%P\n' | sort)
  mapfile -t declared < <(printf '%s\n' "${sources[@]}" | sort)
  if [[ ${present[*]} != "${declared[*]}" ]]; then
    printf 'model-tla.sh: %s: git apply -p1 %s changed the set of model files to %s, want %s\n' "$archive" "$patch" "${present[*]}" "${declared[*]}" >&2
    exit 1
  fi
fi

options="compile --target=tlaplus --main=$module --invariant=true $main"
status=0
cd -- "$tree/${main%/*}"
QUINT_HOME=$home JAVA_HOME=$java_home PATH=$java_home/bin:$PATH NO_COLOR=1 FORCE_COLOR=0 \
  JVM_ARGS="-Xmx2g -Xss16m -Dutil.ExecutionStatisticsCollector.domain=[" \
  bounded "quint $options" "$scratch/out/$module.tla" "$quint" compile --target=tlaplus \
  --main "$module" --invariant true --apalache-version "$apalache" --verbosity=0 "${main##*/}" || status=$?
cd -- "$root"
log=$out
if [[ $log == *"Fetching Rust evaluator"* || $log == *"Downloading Apalache"* ]]; then
  printf 'model-tla.sh: %s: Quint tried to download a tool:\n%s\n' "$archive" "$log" >&2
  exit 1
fi
if [[ $status -ne 0 ]]; then
  printf 'model-tla.sh: %s: quint %s failed with exit %d:\n%s\n' "$archive" "$options" "$status" "$log" >&2
  exit 1
fi
read -r -d '' first <"$scratch/out/$module.tla" || true
if [[ $first != ----* ]]; then
  printf 'model-tla.sh: %s: quint %s wrote no TLA+ module:\n%s\n%s\n' "$archive" "$options" "$first" "$log" >&2
  exit 1
fi
printf '%s\nquint %s\napalache %s\njava %s\n' "$options" "$version" "$apalache" "$java_version" >"$scratch/options.txt"
if ! bounded "tar of $archive" "$scratch/log" "$tar" --dereference --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 --no-recursion \
  -cf "$root/$archive" -C "$scratch" options.txt -C "$tree" "${sources[@]}" -C "$scratch/out" "$module.tla"; then
  printf 'model-tla.sh: %s: tar could not write it:\n%s\n' "$archive" "$out" >&2
  exit 1
fi
