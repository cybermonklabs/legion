#!/usr/bin/env bash
# check-dockerfile-contexts.test.sh - Drives scripts/check-dockerfile-contexts.sh over the fixtures
# in scripts/testdata/dockerfile-contexts. Each case pairs a Dockerfile with a contexts table and
# holds the gate to its exit status and to every line it prints: a refused case must print exactly
# the failures its fixture plants, so a failure printed twice, a failure that names the wrong line,
# or a heredoc body read as instructions fails the case too.
#
# The fixtures' bases are ghcr.io/example references, not the CI package's:
# .github/scripts/check-bun-version.sh holds every FROM on ghcr.io/cybermonklabs/legion/ci in the
# tree to a row of .github/ci-images.yaml, and no row holds a fixture's digest.
#
# Run from anywhere: bash scripts/check-dockerfile-contexts.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

readonly gate="$script_dir/check-dockerfile-contexts.sh"
readonly data="$script_dir/testdata/dockerfile-contexts"
scratch=$(mktemp -d)
readonly scratch
trap 'rm -rf -- "$scratch"' EXIT

# The fixtures' base references: the one good.Dockerfile and copy-from-base.Dockerfile build on, the
# one base-unused.json adds and no FROM names, and the one no table holds.
readonly debian=ghcr.io/example/debian@sha256:d324ad962926243ef89f9946976fde952549c48beae689c05977ad081f71cd1a
readonly unread=ghcr.io/example/debian@sha256:dfb2237bf691be95e97f92d5a30689f1b0fc7b21583cb47567246326c6bddc46
readonly nobase=ghcr.io/example/debian@sha256:ca72c7d7fdc5e67fc284f38b603e9153161c057f0a9152fbf70555e92d913cc1

status=0
output=''
errors=''

# run_gate <argument>...: runs the gate from the fixtures' directory, so it names each file as the
# case gives it.
run_gate() {
  status=0
  output=$(cd "$data" && sh "$gate" "$@" 2>"$scratch/stderr") || status=$?
  errors=$(cat "$scratch/stderr")
}

# has_line <text> <line>: true/false for check; whether one line of the text is exactly the line.
has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

# lines <text>: how many lines the text holds; none for an empty text.
lines() { if [ -z "$1" ]; then echo 0; else grep -c '' <<<"$1"; fi; }

# refused <Dockerfile> <table> <failure>...: the gate exits 1 and prints each failure on stderr, no
# other line there, and nothing on stdout.
refused() {
  local dockerfile=$1 table=$2 failure
  shift 2
  run_gate "$dockerfile" "$table"
  check 'exits 1' "$(is "$status" 1)"
  for failure in "$@"; do
    check "prints $failure" "$(has_line "$errors" "$failure")"
  done
  check "prints no other line on stderr" "$(is "$(lines "$errors")" "$#")"
  check 'prints nothing on stdout' "$(is "$output" '')"
}

# passed <Dockerfile> <table> <summary>: the gate exits 0, prints exactly the summary on stdout, and
# nothing on stderr.
passed() {
  run_gate "$1" "$2"
  check 'exits 0' "$(is "$status" 0)"
  check "prints $3" "$(is "$output" "$3")"
  check 'prints nothing on stderr' "$(is "$errors" '')"
}

echo 'case: the good pair passes and counts each name and each RUN'
passed good.Dockerfile good.json 'contexts: 5 names (2 bases, 3 contexts), 3 RUNs, all --network=none'

echo 'case: a RUN without --network=none fails, naming its line'
refused networked.Dockerfile none.json 'networked.Dockerfile:2: RUN without --network=none'

echo 'case: --network=none in the command text is no option of the RUN'
refused network-in-command.Dockerfile none.json 'network-in-command.Dockerfile:2: RUN without --network=none'

echo 'case: a mount from a name that is neither a stage nor a context fails'
refused unknown-from.Dockerfile none.json 'unknown-from.Dockerfile:2: fetch-x is neither a stage nor a context'

echo 'case: a FROM whose reference no table key names fails'
refused no-base.Dockerfile none.json "no-base.Dockerfile:1: FROM $nobase has no base"

echo 'case: a base no FROM names fails, naming the table'
refused good.Dockerfile base-unused.json "base-unused.json:1: base $unread is read by no FROM"

echo 'case: a FROM that names a context fails'
refused from-context.Dockerfile from-context.json 'from-context.Dockerfile:1: fetch-mise is a context, not an image'

echo 'case: a COPY --from and a mount from= that name a base fail'
refused copy-from-base.Dockerfile copy-from-base.json \
  "copy-from-base.Dockerfile:3: $debian is a base, read only by FROM" \
  "copy-from-base.Dockerfile:4: $debian is a base, read only by FROM"

echo 'case: a context no instruction reads fails, naming the table'
refused good.Dockerfile unused.json 'unused.json:1: context fetch-y is read by no instruction'

echo 'case: a COPY --from a context without --chmod fails'
refused copy-no-chmod.Dockerfile copy-no-chmod.json 'copy-no-chmod.Dockerfile:2: COPY --from=fetch-pgdg-key without --chmod'

echo "case: a label of either table that is not a context repository's fails"
refused good.Dockerfile bad-label.json \
  "bad-label.json:1: label @worker_base_alpine//:files is not a context repository's" \
  "bad-label.json:1: label @worker_tool_mise//:context is not a context repository's"

echo 'case: a heredoc body is no instruction'
passed heredoc.Dockerfile none.json 'contexts: 0 names (0 bases, 0 contexts), 1 RUNs, all --network=none'

echo "case: a networked RUN that opens a heredoc fails on the RUN's own line, and its body on none"
refused heredoc-networked.Dockerfile none.json 'heredoc-networked.Dockerfile:2: RUN without --network=none'

echo 'case: two heredocs of a continued RUN, <<- and a COPY heredoc each end at their own word'
passed heredoc-forms.Dockerfile none.json 'contexts: 0 names (0 bases, 0 contexts), 3 RUNs, all --network=none'

echo 'case: a heredoc no line closes fails, naming its instruction'
refused heredoc-open.Dockerfile none.json 'heredoc-open.Dockerfile:2: heredoc PY is never closed'

echo 'case: instructions, AS and stage names are read in any case'
passed lowercase.Dockerfile none.json 'contexts: 0 names (0 bases, 0 contexts), 1 RUNs, all --network=none'

echo 'case: every failure is printed, in line order, not only the first'
refused several.Dockerfile none.json \
  'several.Dockerfile:2: RUN without --network=none' \
  'several.Dockerfile:3: fetch-x is neither a stage nor a context' \
  'several.Dockerfile:4: fetch-y is neither a stage nor a context' \
  "several.Dockerfile:5: FROM $nobase has no base"
check 'prints them in line order' "$(is "$(cut -d: -f2 <<<"$errors" | tr '\n' ' ')" '2 3 4 5 ')"

echo 'case: an empty Dockerfile fails: an empty enumeration is not a pass'
refused empty.Dockerfile none.json 'empty.Dockerfile:0: read no RUN'

echo 'case: a table without both objects fails, naming the table'
refused good.Dockerfile not-a-table.json \
  'not-a-table.json:1: not a contexts table: {"bases": {"<FROM reference>": "<label>"}, "contexts": {"<name>": "<label>"}}'

echo 'case: a call without two files is a usage error'
run_gate good.Dockerfile
check 'exits 2' "$(is "$status" 2)"
check 'prints its usage' "$(contains "$errors" '^usage: ')"

echo 'case: a file that is not there is a usage error'
run_gate missing.Dockerfile none.json
check 'exits 2' "$(is "$status" 2)"
check 'names the file' "$(contains "$errors" 'missing.Dockerfile')"

summary 'check-dockerfile-contexts.sh RUN networks, named contexts and bases, heredocs and the table'
