#!/usr/bin/env bash
# Compare real Dispatch replies from the two builds against copies of one seeded database.
set -eu

control=0
if [[ ${1-} == --control ]]; then
  control=1
  shift
fi
if [[ $# != 4 ]]; then
  echo 'usage: compare-answers.sh [--control] <postgres-bin-dir> <base-commit> <head-commit> <work-dir>' >&2
  exit 2
fi
pg_bin=$(realpath "$1")
base=$2
head=$3
mkdir -p -- "$4"
run=$(mktemp -d "$(realpath "$4")/v1-answers.XXXXXXXX")
repo=$(git -C "$(dirname -- "$0")" rev-parse --show-toplevel)
api=packages/envoy/internal/dispatch/api
umask 077
printf 'comparison work directory: %s\n' "$run"

snapshot() {
  local commit=$1 destination=$2
  mkdir -- "$destination"
  (set -o pipefail; git -C "$repo" archive "$commit" packages/envoy | tar -xf - -C "$destination")
}
snapshot "$base" "$run/base"
snapshot "$head" "$run/head"
# Share the test and its updated drives, never the server code. The base holds the server rig,
# cut declarations, and the write and thread helpers that these files call. The v2 drive file is
# shared too: rows served at both versions take their one drive from it.
for fixture in v1_same_answers_test.go read_class_drive{,_seed,_rig,_v2}_test.go; do
  cp -- "$run/head/$api/$fixture" "$run/base/$api/$fixture"
done

pgdata=$run/postgres
socket=$run/socket
mkdir -- "$socket"
"$pg_bin/initdb" -D "$pgdata" --auth=trust --username=v1_compare --no-locale --encoding=UTF8 > "$run/initdb.log"
# The server has no TCP listener. Each run has its own socket directory, so the default
# PostgreSQL port never races another server. In the config, a quote is doubled.
config_socket=${socket//\'/\'\'}
printf "\nlisten_addresses = ''\nunix_socket_directories = '%s'\ntimezone = 'UTC'\n" "$config_socket" >> "$pgdata/postgresql.conf"
"$pg_bin/pg_ctl" -D "$pgdata" -l "$run/postgres.log" -w start
trap '"$pg_bin/pg_ctl" -D "$pgdata" -m fast -w stop' EXIT
export PGHOST="$socket" PGPORT=5432 PGUSER=v1_compare
unset PGSERVICE PGSERVICEFILE PGDATABASE PGHOSTADDR PGOPTIONS
socket_uri=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$socket")
state=$run/state.json

run_test() {
  local tree=$1 db=$2 seed=$3 change=$4 output=$5
  (
    cd -- "$run/$tree/packages/envoy"
    V1_ANSWERS_OUT="$output.jsonl" V1_ANSWERS_DATABASE_URL="postgresql://v1_compare@/$db?host=$socket_uri&port=5432&sslmode=disable" \
      V1_ANSWERS_STATE="$state" V1_ANSWERS_SEED="$seed" V1_ANSWERS_CHANGE_REPLY="$change" \
      GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 '-gcflags=all=-N -l -dwarf=false' \
      -ldflags='-w -s' -count=1 -timeout=30m -v -run '^TestDumpTheV1Answers$' ./internal/dispatch/api/
  ) > "$output.log" 2>&1 || {
    cat -- "$output.log" >&2
    return 1
  }
  printf '%s: %s\n' "$tree" "$output.log"
}

compare() {
  python3 - "$1" "$2" "$3" "$state" "${4-0}" <<'PY'
import base64
import collections
import itertools
import json
import sys

label, left, right, state_path, control = sys.argv[1:]


def member_difference(a, b, path="$body"):
    if type(a) is not type(b):
        return path, a, b
    if isinstance(a, dict):
        for key in dict.fromkeys((*a, *b)):
            if key not in a or key not in b:
                return f"{path}.{key}", a.get(key, "<absent>"), b.get(key, "<absent>")
            if diff := member_difference(a[key], b[key], f"{path}.{key}"):
                return diff
    elif isinstance(a, list):
        for i, (x, y) in enumerate(zip(a, b)):
            if diff := member_difference(x, y, f"{path}[{i}]"):
                return diff
        if len(a) != len(b):
            i = min(len(a), len(b))
            return f"{path}[{i}]", a[i] if i < len(a) else "<absent>", b[i] if i < len(b) else "<absent>"
    elif a != b:
        return path, a, b
    return None


def body_difference(a, b):
    a, b = (base64.b64decode(body or "") for body in (a, b))
    try:
        if diff := member_difference(json.loads(a), json.loads(b)):
            return diff
    except (ValueError, UnicodeError):
        pass
    pos = next((i for i, (x, y) in enumerate(zip(a, b)) if x != y), min(len(a), len(b)))
    return f"$body byte {pos}", a[pos:pos + 120], b[pos:pos + 120]


def describe(answer, line):
    return (f"line {line} {answer['row']} target={answer['target']} "
            f"credential={answer['credential']} trees={answer['trees']} cut={answer['cut']}")


def show(prefix, answer, number, diff):
    member, a, b = diff
    print(f"{prefix}: {describe(answer, number)}; {member}: {a!r:.300} != {b!r:.300}", file=sys.stderr)


control_target = None
if control == "1":
    with open(state_path, encoding="utf-8") as state_file:
        control_target = "/api/v1/asks/" + json.load(state_file)["Largest"]["ask"]
objects = collections.defaultdict(set)
masked = {}
identical = 0
count = 0
first = False
control_found = False
with open(left, "rb") as base, open(right, "rb") as other:
    for count, (a, b) in enumerate(itertools.zip_longest(base, other), 1):
        if a is None or b is None:
            print(f"{label}: line {count} missing from {'base' if a is None else 'comparison'}: "
                  f"{describe(json.loads(b if a is None else a), count)}", file=sys.stderr)
            first = True
            break
        x, y = json.loads(a), json.loads(b)
        seen = objects[x["row"]]
        if obj := x.get("object"):
            seen.add(obj)
        for answer in (x, y):
            for member, reason in answer.get("masked", {}).items():
                masked[answer["row"], member] = reason
        identical += x["body"] == y["body"]
        if a == b:
            continue
        if not first:
            meta_x = {k: v for k, v in x.items() if k != "body"}
            meta_y = {k: v for k, v in y.items() if k != "body"}
            diff = member_difference(meta_x, meta_y, "$line")
            if diff is None:
                diff = body_difference(x["body"], y["body"]) if x["body"] != y["body"] else ("$line bytes", a, b)
            show(f"{label}: first difference", x, count, diff)
            first = True
        if control_target and not control_found and x["target"] == y["target"] == control_target and x["body"] != y["body"]:
            before, after = (base64.b64decode(answer["body"] or "") for answer in (x, y))
            # An unrelated head regression on this target is not proof that the planted edit was seen.
            marker = b" Changed reply in the comparison control."
            if marker not in before and marker in after:
                show(f"{label}: changed control body", x, count, body_difference(x["body"], y["body"]))
                control_found = True

print(f"{label}: {len(objects)} GET rows; {identical}/{count} identical bodies")
for row, selected in sorted(objects.items()):
    print(f"  {row}: {len(selected)} selected objects")
for (row, member), reason in sorted(masked.items()):
    print(f"  masked {row} {member}: {reason}")
if control_target and not control_found:
    print(f"{label}: no changed control body for {control_target}", file=sys.stderr)
if count == 0:
    print(f"{label}: no answers to compare", file=sys.stderr)
if count == 0 or (control_target and not control_found):
    sys.exit(2)
sys.exit(1 if first or control_found else 0)
PY
}

"$pg_bin/createdb" v1_template
run_test base v1_template 1 0 "$run/seed"
"$pg_bin/createdb" -T v1_template v1_base
run_test base v1_base 0 0 "$run/base-answers"
"$pg_bin/createdb" -T v1_template v1_control
run_test base v1_control 0 0 "$run/base-control"
compare 'base versus base' "$run/base-answers.jsonl" "$run/base-control.jsonl"
"$pg_bin/createdb" -T v1_template v1_head
run_test head v1_head 0 "$control" "$run/head-answers"
compare 'base versus head' "$run/base-answers.jsonl" "$run/head-answers.jsonl" "$control"
