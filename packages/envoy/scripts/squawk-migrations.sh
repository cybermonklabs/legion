#!/usr/bin/env bash
set -uo pipefail

if (($# != 1)) || [[ -z $1 ]]; then
  echo "::error::squawk-migrations: usage: squawk-migrations.sh <the change-base repository's state file>" >&2
  exit 2
fi
state_file=$1
if ! state=$(<"$state_file"); then
  echo "::error::squawk-migrations: cannot read the change-base repository's state file $state_file" >&2
  exit 2
fi
case $state in
  base) ;;
  none)
    echo "::error::squawk-migrations: this run has no base (CI_COMPARISON_KIND=none), and the lint checks the migrations a change adds to its base" >&2
    exit 2
    ;;
  unset)
    echo "::error::squawk-migrations: no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the change-base repository reads. Run bazel test --repo_env=LEGION_BASE_SHA=<commit> //packages/envoy:squawk_migrations" >&2
    exit 2
    ;;
  *)
    echo "::error::squawk-migrations: the change-base repository's state file $state_file holds \"$state\", not base, none or unset" >&2
    exit 2
    ;;
esac
repository=$(dirname "$state_file")
if ! grep -qxF -- '*.up.sql' "$repository/names" 2>/dev/null; then
  echo "::error::squawk-migrations: the change-base repository's names ($repository/names) do not hold *.up.sql, so its named listing need not hold every migration the base holds: name it in the names of MODULE.bazel's envoy_migrations_base" >&2
  exit 2
fi
named=$repository/named
if [[ ! -f $named ]]; then
  echo "::error::squawk-migrations: the change-base repository holds no named listing $named" >&2
  exit 2
fi
# The two places of a package of Dispatch. Its migrations have one name at both, so a package that moves adds none.
own=dispatch/internal/
envoys=packages/envoy/internal/dispatch/
declare -A held=()
while IFS= read -r -d '' path; do
  name=${path/#"$own"/"$envoys"}
  held[$name]=1
done <"$named"

if ! cd "$(dirname "${BASH_SOURCE[0]}")/../../.." || [[ ! -d packages/envoy ]]; then
  echo "::error::squawk-migrations: the script's repository holds no packages/envoy" >&2
  exit 2
fi
read -r -a squawk <<<"${SQUAWK:-squawk}"

work=$(mktemp -d) || exit 2
tree=$work/migrations
trap 'rm -f -- "$tree"; rmdir -- "$work"' EXIT
trees=(packages/envoy)
[[ ! -d dispatch ]] || trees+=(dispatch)
if ! find "${trees[@]}" -name '*.up.sql' ! -type d -print0 | LC_ALL=C sort -z >"$tree"; then
  echo "::error::squawk-migrations: could not list the tree's migrations under ${trees[*]}" >&2
  exit 2
fi
transactional=()
non_transactional=()
baselines=()
refused=()
while IFS= read -r -d '' file; do
  [[ /$file/ == */testdata/* ]] && continue
  directory=${file%/*}
  [[ ${directory##*/} == migrations ]] || continue
  name=${file/#"$own"/"$envoys"}
  [[ -n ${held[$name]+set} ]] && continue
  if [[ $file == *[[:cntrl:]]* ]]; then
    refused+=("$file")
    continue
  fi
  first_line=$(head -n 1 -- "$file")
  if [[ ${first_line%$'\r'} == '-- pgmigrate:non-transactional' ]]; then
    non_transactional+=("$file")
  elif [[ ${first_line%$'\r'} == '-- pgmigrate:baseline' ]]; then
    baselines+=("$file")
  else
    transactional+=("$file")
  fi
done <"$tree"

if ((${#refused[@]} > 0)); then
  printf "squawk-migrations: refusing an added migration whose name holds a control character, which no migration name needs and which Squawk's report would print raw: %q\n" "${refused[@]}"
  exit 1
fi

if ((${#baselines[@]} > 0)); then
  echo "squawk-migrations: skipping ${#baselines[@]} baseline(s), each a dump of the migrations it covers, not linted:$(printf ' %q' "${baselines[@]}")"
fi

if ((${#transactional[@]} + ${#non_transactional[@]} == 0)); then
  echo "squawk-migrations: the change adds no migration to lint under ${trees[*]}"
  exit 0
fi

status=0
if ((${#transactional[@]} > 0)); then
  echo "squawk-migrations: linting ${#transactional[@]} transactional migration(s):$(printf ' %q' "${transactional[@]}")"
  "${squawk[@]}" --config .squawk.toml --assume-in-transaction "${transactional[@]}" || status=1
fi
if ((${#non_transactional[@]} > 0)); then
  echo "squawk-migrations: linting ${#non_transactional[@]} non-transactional migration(s):$(printf ' %q' "${non_transactional[@]}")"
  "${squawk[@]}" --config .squawk.toml --no-assume-in-transaction "${non_transactional[@]}" || status=1
fi
exit "$status"
