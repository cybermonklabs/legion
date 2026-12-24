#!/usr/bin/env bash
# squawk-migrations lints each migration a change adds under a migrations directory of
# packages/envoy. The repository root's .squawk.toml holds its configuration.
# It skips migrations the base already holds. The edited-migrations check separately checks
# their identities and requires -- replaces: lines for edits (internal/pgmigrate's Reconcile).
#
# The base is a change-base repository (bazel/change_base.bzl), whose state file the argument names
# and whose named listing beside it holds the path of every `*.up.sql` file the base holds, read with
# --name '*.up.sql' (MODULE.bazel's envoy_migrations_base). The files it lints are the tree's
# `<version>_<name>.up.sql` files in a directory named migrations, at any depth under
# packages/envoy, whose path the listing lacks: the files git would list as added from the base
# to the tree, a migration moved to a new path among them. It lints no `.down.sql`, a rollback
# script an operator runs by hand and no runner applies (internal/pgmigrate/set.go), and nothing
# under a `testdata` directory, which holds fixtures the go tool ignores and no runner applies. It
# reads both listings NUL-delimited, so a name with a newline is one name. It prints each name it
# lints shell-quoted (printf %q) on the line that announces the call; Squawk's own report prints
# each name raw, and a log line that starts with `::` is a GitHub workflow command, so when an
# added migration's name holds a control character, which no migration name needs, it calls Squawk
# on no file of the change and prints that name shell-quoted on a line that refuses it.
#
# It lints the repository that contains packages/envoy/scripts, whatever directory it is
# called from: //packages/envoy:squawk_migrations runs it in the tree of its declared files
# (the source_tree tool), which holds .squawk.toml and every `*.up.sql` file of packages/envoy.
#
# The runner reads `-- pgmigrate:non-transactional` on the first line, with LF or CRLF endings.
# Such a file runs outside a transaction (pgmigrate.ExecNonTransactional) and is linted with
# --no-assume-in-transaction. Every other file runs inside one transaction the runner opens
# (pgmigrate.Exec) and is linted with --assume-in-transaction.
# A first line of `-- pgmigrate:baseline` marks a schema dump. Print each added baseline's path
# and leave it out of the lint, because the migrations it covers were linted when added.
#
# Usage: packages/envoy/scripts/squawk-migrations.sh <state>
#   <state>  the change-base repository's state file: base, or the no-base fact none, or unset.
#   SQUAWK   the Squawk command, split on spaces (default `squawk`). //packages/envoy:squawk_migrations
#            runs the default: the squawk tool on its PATH, the release .github/ci-tools.yaml's
#            squawk rows pin.
# Exit 0: no added migration, or no finding. Exit 1: the change is at fault: a finding, with
# Squawk's own report, which names each rule, or an added migration whose name holds a control
# character. Exit 2: the script could not run: no state file, a run with no base (none: the
# no-base fact CI_COMPARISON_KIND=none, so no change is known; unset: no LEGION_BASE_SHA), a base
# whose names lack *.up.sql or that holds no named listing, or a tree with no packages/envoy.
#
# squawk-migrations.test.sh is its test.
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
    echo "::error::squawk-migrations: no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the change-base repository reads. CI's test legs export it (.github/scripts/ci-leg.sh); outside CI, run LEGION_BASE_SHA=<commit> bazel test //packages/envoy:squawk_migrations" >&2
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

tree=$(mktemp) || exit 2
trap 'rm -f "$tree"' EXIT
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
