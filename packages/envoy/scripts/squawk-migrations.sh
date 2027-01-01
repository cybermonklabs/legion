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
declare -A held=()
while IFS= read -r -d '' path; do
  held[$path]=1
done <"$named"

if ! cd "$(dirname "${BASH_SOURCE[0]}")/../../.." || [[ ! -d packages/envoy ]]; then
  echo "::error::squawk-migrations: the script's repository holds no packages/envoy" >&2
  exit 2
fi
read -r -a squawk <<<"${SQUAWK:-squawk}"

work=$(mktemp -d) || exit 2
tree=$work/migrations
trap 'rm -f -- "$tree" "$work/historical.sql"; rmdir -- "$work"' EXIT
if ! find packages/envoy -name '*.up.sql' ! -type d -print0 | LC_ALL=C sort -z >"$tree"; then
  echo "::error::squawk-migrations: could not list the tree's migrations under packages/envoy" >&2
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
  [[ -n ${held[$file]+set} ]] && continue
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
  echo "squawk-migrations: the change adds no migration to lint under packages/envoy"
  exit 0
fi

lint_historical_migration() {
  local file=$1 expected=$2 checksum line rule reason
  shift 2
  cp -- "$file" "$work/historical.sql" || return 1
  checksum=$(sha256sum <"$work/historical.sql") || return 1
  if [[ ${checksum%% *} != "$expected" ]]; then
    "${squawk[@]}" --config .squawk.toml --assume-in-transaction "$file"
    return
  fi

  local -a edits=()
  while (($# > 0)); do
    line=$1
    rule=$2
    reason=$3
    shift 3
    edits+=(-e "${line}s/\$/ -- squawk-ignore ${rule}/")
    printf 'squawk-migrations: %s:%s: accepting %s: %s\n' "$file" "$line" "$rule" "$reason"
  done
  sed "${edits[@]}" "$work/historical.sql" |
    "${squawk[@]}" --config .squawk.toml --assume-in-transaction --stdin-filepath "$file"
}

status=0
if ((${#transactional[@]} > 0)); then
  echo "squawk-migrations: linting ${#transactional[@]} transactional migration(s):$(printf ' %q' "${transactional[@]}")"
  dispatch_migrations=packages/envoy/internal/dispatch/store/migrations
  ordinary=()
  for file in "${transactional[@]}"; do
    case $file in
      "$dispatch_migrations"/20261225133430_workflow_task_carry_base.up.sql)
        lint_historical_migration "$file" ebd522c5a2e0271294895e6de439d32a086efadb7232bd5c60b01e87bf41ee2f \
          1 ban-drop-constraint 'The same release creates this table. The drop commits with the replacement key that includes base_sha.' \
          2 adding-serial-primary-key-field 'The index build takes ACCESS EXCLUSIVE on a table created in this release, before a build that uses the table starts.' || status=1
        ;;
      "$dispatch_migrations"/20261225215433_search_omit_plan_bindings.up.sql)
        lint_historical_migration "$file" 9f883bad60915d86bc281102fd6ba5761eb5a482e88de0c8c3d4419665472d80 \
          123 ban-drop-view 'The migration drops its own session-local pg_temp view after the rebuild.' || status=1
        ;;
      "$dispatch_migrations"/20261227025657_delivery_rank_delivery_inputs.up.sql)
        lint_historical_migration "$file" c31e81bebb840d88736db1e22e69b07f82cede187866e9bcd4f1146cae78e04c \
          9 renaming-object 'The original function becomes a helper and the migration recreates its original name and signature in the same transaction.' || status=1
        ;;
      "$dispatch_migrations"/20261228022900_workflow_run_report_refusals.up.sql)
        lint_historical_migration "$file" d5406b426377eaa375b6ce2f662a3cb2d86dbee3dbc20090bbe15a43ae13cba3 \
          12 prefer-bigint-over-int 'The column stores HTTP refusal statuses constrained to 400 through 499.' || status=1
        ;;
      *) ordinary+=("$file") ;;
    esac
  done
  if ((${#ordinary[@]} > 0)); then
    "${squawk[@]}" --config .squawk.toml --assume-in-transaction "${ordinary[@]}" || status=1
  fi
fi
if ((${#non_transactional[@]} > 0)); then
  echo "squawk-migrations: linting ${#non_transactional[@]} non-transactional migration(s):$(printf ' %q' "${non_transactional[@]}")"
  "${squawk[@]}" --config .squawk.toml --no-assume-in-transaction "${non_transactional[@]}" || status=1
fi
exit "$status"
