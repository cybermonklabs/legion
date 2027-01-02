#!/usr/bin/env bash
set -euo pipefail

if (( $# < 2 )); then
    printf 'Usage: %s <package> <test> [<subtest>...]\n' "$0" >&2
    exit 2
fi
package=$1
parent=$2
shift 2
if [[ $package == -* || $package == *...* ]]; then
    printf 'Name one Go package, not a flag or pattern: %s\n' "$package" >&2
    exit 2
fi
for name in "$parent" "$@"; do
    if [[ ! $name =~ ^[a-zA-Z0-9_]+$ ]]; then
        printf 'Use letters, digits and underscores in each exact test name: %s\n' "$name" >&2
        exit 2
    fi
done
filter="^$parent\$"
if (( $# > 0 )); then
    cases=$(IFS='|'; printf '%s' "$*")
    filter+="/^($cases)\$"
fi

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
events=$(mktemp)
trap 'rm -f -- "$events"' EXIT
go test $(scripts/nats-server-stamp.sh) -tags testhooks -json -count=1 -run "$filter" "$package" | tee "$events"

jq -nre --arg parent "$parent" --args '
    (reduce inputs as $event ({};
        if $event.Action == "pass" and $event.Test != null then .[$event.Test] = true else . end
    )) as $passed
    | ([$parent] + ($ARGS.positional | map($parent + "/" + .)))
    | map(select($passed[.] != true))
    | if length == 0 then "Go reported a pass for every requested test and subtest."
      else map(if . == $parent then "Missing Go test pass: " + . else "Missing Go subtest pass: " + . end)
           | (join("\n") + "\n") | halt_error(1)
      end
' "$@" <"$events"
