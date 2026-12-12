#!/usr/bin/env bash
# packages/envoy/scripts/embed-harness.sh
#
# The embedding harness of dispatch://INFRA-5538 (RC3, RC7): a named script that a copy run of
# dispatch://INFRA-5535 runs against the copy (scripts/search-measure/README.md, "The copy run"),
# beside the modes that read its output on the pod that started the run. The Go side is
# packages/envoy/internal/dispatch/embedharness, whose tests each mode runs by name.
#
#   embed-harness.sh compare --set SET.jsonl.gz --out DIR --candidate SPEC... [options]
#       TestEmbeddingHarness: embeds a sample of the copy and the tuning half's queries through
#       each candidate, and writes each setup's ranked meaning list as a saved run of
#       scripts/search-measure/score_set.py. With --keywords it also writes, for each setup, its
#       list fused with main's keyword-only answers at each floor from 0.00 to 0.90 and at 1.01.
#   embed-harness.sh fusion-control --set SET.jsonl.gz --keywords RUN --full RUN --candidate SPEC
#       TestHarnessFusionMatchesMainsFullSearch: at the floor 0.25, main's keyword-only answers
#       fused with main's meaning list of the copy's own vectors is main's full-search top 10.
#   embed-harness.sh sample-control --set SET.jsonl.gz --out DIR --candidate SPEC... --floor F
#       [--run RUN] [options of compare]
#       TestHarnessSampleControl, in the gate run's Job: the mean share of the head's meaning top
#       10 that the harness's top 10 holds. One candidate is measured, the chosen one, at the one
#       --spec-runes that was chosen; where the candidate marked current is another, it has
#       steps=none. Without --run it runs compare first, for that setup.
#   embed-harness.sh fit-floor --table FILE
#       TestFloorFit: the floor of a table of floors, as RC7 chooses it. No database.
#   embed-harness.sh unpack (--log RAW_LOG | --output FILE) --out DIR
#       Writes the saved runs a compare or sample-control mode printed, from the copy run's raw
#       log (copy_frames.py) or from the script's output as text, with score_set.py's own writer:
#       every run, or none where one of them is not whole.
#   embed-harness.sh dump-set --set SET.jsonl.gz --out FILE
#       Writes the set as the Go tests read it, with score_set.py's set reader: one line that
#       names the set's version, then one line a query with its id, text, part, class, held-out
#       mark, filters and pool. compare, fusion-control and sample-control run it themselves.
#
# Options:
#   --set FILE              the frozen set, gzipped, as the copy Job decodes it (<work>/set.jsonl.gz).
#   --set-issue KEY         the issue the set is frozen on (default INFRA-4896), which the set reader
#                           holds a frozen reference set to its size by.
#   --out DIR               where the run's files go (the copy Job's {out}). Each run writes into a
#                           directory of its own under it, embed-harness.<random>.
#   --candidate SPEC        one candidate, as comma-separated key=value pairs: name; kind (azure, or
#                           dev for a seeded copy's own embedder); for azure endpoint, deployment,
#                           query_deployment and tokens_per_minute; size; current=true for the one
#                           whose client embeds queries for the copy's current vectors, which is
#                           production's model; and steps: all (default), new for the new text
#                           alone, or none for a candidate that is not measured. Give it once for
#                           each candidate.
#   --spec-runes LIST       the candidate lengths L of RC2, comma-separated (default: the length
#                           the head's own version-2 text is cut at).
#   --sample N              the random sample's size S, in items (default 50000).
#   --seed TEXT             the random sample's seed (default 1).
#   --limit N               how many results a saved run keeps for a query (default 50).
#   --keywords RUN          main's keyword-only saved run (<work>/build-<n>/keywords_only.jsonl.gz).
#   --full RUN              main's full-search saved run (<work>/build-<n>/full.jsonl.gz).
#   --run RUN               the harness's saved run of the chosen setup, for sample-control.
#   --floor F               the chosen setup's floor, for sample-control.
#   --set-id N              the head's vector set, for sample-control, where the copy holds more
#                           than one live set of the new store.
#   --server-url URL        the served build's own URL (default COPY_RUN_URL), whose origins the
#                           block-index tick reads links by.
#   --commit SHA            the commit recorded in each saved run's header.
#   --concurrency N         how many embedding calls run at once for one candidate (default 4).
#   --timeout DURATION      go test's -timeout (default 0: the Job's own deadline bounds the run).
#   --azure-tenant-id ID, --azure-client-id ID, --azure-token-file FILE
#                           the keyless Azure sign-in of an azure candidate (the copy Job's
#                           ${profile.azure.tenant_id}, ${profile.azure.client_id}, {azure_token_file}).
#
# The database is DISPATCH_BENCH_DATABASE_URL, which the copy Job sets for a named script. The set
# dump holds query text: it is written into the run's directory with mode 600 and never printed,
# and nothing this script prints holds query or item text. A saved run holds identifiers, ranks
# and scores alone, so compare and sample-control print each one between a begin and an end line,
# which is how it leaves the Job: the copy run frames a named script's output. A compare that
# fails still prints the saved runs it wrote before it failed.
set -euo pipefail
set +x
umask 077

fail() { printf 'embed-harness: %s\n' "$*" >&2; exit 1; }
usage_error() { printf 'embed-harness: %s\nSee the usage in embed-harness.sh.\n' "$*" >&2; exit 2; }

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(cd -- "$here/.." && pwd)
measure=$(cd -- "$here/../../.." && pwd)/scripts/search-measure
readonly here envoy measure
readonly package=./internal/dispatch/embedharness/

(($#)) || usage_error 'name a mode: compare, fusion-control, sample-control, fit-floor, unpack or dump-set'
mode=$1
shift
case $mode in
  compare|fusion-control|sample-control|fit-floor|unpack|dump-set) ;;
  *) usage_error "unknown mode: $mode" ;;
esac

set_file='' set_issue=INFRA-4896 out='' spec_runes='' sample='' seed='' limit='' keywords='' full='' run='' floor=''
set_id='' server_url=${COPY_RUN_URL:-} commit='' concurrency='' timeout=0 tenant='' client='' token_file=''
table='' log='' output=''
candidates=()
while (($#)); do
  case $1 in
    --set|--set-issue|--out|--candidate|--spec-runes|--sample|--seed|--limit|--keywords|--full|--run|--floor|--set-id|\
    --server-url|--commit|--concurrency|--timeout|--azure-tenant-id|--azure-client-id|--azure-token-file|--table|--log|--output)
      [[ -n ${2:-} && $2 != --* ]] || usage_error "missing value for $1" ;;
    *) usage_error "unknown argument: $1" ;;
  esac
  case $1 in
    --set) set_file=$2 ;;
    --set-issue) set_issue=$2 ;;
    --out) out=$2 ;;
    --candidate) candidates+=("$2") ;;
    --spec-runes) spec_runes=$2 ;;
    --sample) sample=$2 ;;
    --seed) seed=$2 ;;
    --limit) limit=$2 ;;
    --keywords) keywords=$2 ;;
    --full) full=$2 ;;
    --run) run=$2 ;;
    --floor) floor=$2 ;;
    --set-id) set_id=$2 ;;
    --server-url) server_url=$2 ;;
    --commit) commit=$2 ;;
    --concurrency) concurrency=$2 ;;
    --timeout) timeout=$2 ;;
    --azure-tenant-id) tenant=$2 ;;
    --azure-client-id) client=$2 ;;
    --azure-token-file) token_file=$2 ;;
    --table) table=$2 ;;
    --log) log=$2 ;;
    --output) output=$2 ;;
  esac
  shift 2
done

# need_file OPTION FILE: FILE is a readable file. It prints the file's absolute path, since go
# test runs a package's tests in the package's own directory.
need_file() {
  [[ -f $2 && -r $2 ]] || usage_error "$1 is not a readable file: $2"
  printf '%s/%s\n' "$(cd -- "$(dirname -- "$2")" && pwd)" "$(basename -- "$2")"
}
need_database() {
  [[ -n ${DISPATCH_BENCH_DATABASE_URL:-} ]] || usage_error 'DISPATCH_BENCH_DATABASE_URL must name the copy'
}
need_candidates() {
  ((${#candidates[@]})) || usage_error '--candidate is required'
  local spec
  for spec in "${candidates[@]}"; do
    [[ $spec != *$'\n'* ]] || usage_error 'a --candidate holds a line break'
  done
}
# need_one_setup: the sample control reads one chosen setup, so one candidate is measured (any
# other has steps=none) at one candidate length. TestHarnessSampleControl holds the same rule;
# this refuses before a harness run is paid for.
need_one_setup() {
  local spec measured=0
  for spec in "${candidates[@]}"; do
    [[ ,${spec// /}, == *,steps=none,* ]] || measured=$((measured + 1))
  done
  ((measured == 1)) || usage_error "sample-control needs one measured --candidate, the chosen one, and steps=none on any other: $measured are measured"
  [[ $spec_runes != *,* ]] || usage_error 'sample-control needs the one --spec-runes that was chosen'
}

# dump_set SET OUT: the set as the Go tests read it, written by score_set.py's own set reader
# (quality_set.read_set), so neither side parses the set's format a second time.
dump_set() {
  [[ -f $1 && -r $1 ]] || usage_error "--set is not a readable file: $1"
  command -v python3 >/dev/null || fail 'python3 is required'
  python3 -B - "$measure" "$1" "$set_issue" "$2" <<'PY'
import json
import os
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, sys.argv[1])
from quality_set import SetRefused, read_set

set_path, issue, out = sys.argv[2:5]
try:
    query_set = read_set(Path(set_path).read_bytes(), issue)
except (OSError, SetRefused) as refused:
    print(f"embed-harness: the set reader refused {set_path}:\n{refused}", file=sys.stderr)
    raise SystemExit(1)
# The dump holds query text, so it is its owner's alone. It is staged beside the destination,
# where tempfile makes it 0600, and renamed over it: a mode given to os.open is the mode of a
# file it creates and no mode at all for one that already stands, which would leave the text of
# the queries in whatever file was there (copy_token._write_token writes a token the same way).
destination = Path(out)
stream = tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=destination.parent, delete=False)
try:
    with stream:
        stream.write(json.dumps({"set": {"version": query_set.version, "queries": len(query_set.queries)}}) + "\n")
        for query in query_set.queries:
            stream.write(json.dumps({
                "id": query.id, "text": query.text, "part": query.part, "class": query.query_class,
                "held_out": query.held_out, "filters": query.filters, "pool": query.pool,
            }) + "\n")
    os.rename(stream.name, destination)
except BaseException:
    Path(stream.name).unlink(missing_ok=True)
    raise
print(f"embed-harness: set version {query_set.version}, {len(query_set.queries)} queries", file=sys.stderr)
PY
}

# run_test NAME: one test of the harness's package by name, with go test's own output. The
# variables the test reads are exported by the mode that calls this.
run_test() {
  command -v go >/dev/null || fail 'go is required'
  (cd -- "$envoy" && go test -count=1 -timeout "$timeout" -run "^$1\$" -v "$package")
}

# prepare: what each mode that reads the copy needs before its test runs: the run's own directory
# under --out, in work, the set dumped into it, and the variables TestEmbeddingHarness and the two
# controls share. It refuses what it can before it makes the directory, so a refused run leaves
# nothing under --out.
work=''
prepare() {
  local joined
  need_database
  need_candidates
  [[ -n $set_file ]] || usage_error '--set is required'
  [[ -f $set_file && -r $set_file ]] || usage_error "--set is not a readable file: $set_file"
  [[ -n $out ]] || usage_error '--out is required'
  [[ -z $keywords ]] || keywords=$(need_file --keywords "$keywords")
  [[ -z $token_file ]] || token_file=$(need_file --azure-token-file "$token_file")
  joined=$(printf '%s\n' "${candidates[@]}")
  mkdir -p -- "$out"
  work=$(mktemp -d -- "$(cd -- "$out" && pwd)/embed-harness.XXXXXX")
  dump_set "$set_file" "$work/set-dump.jsonl"
  export DISPATCH_EMBED_HARNESS_SET="$work/set-dump.jsonl"
  export DISPATCH_EMBED_HARNESS_OUT="$work"
  export DISPATCH_EMBED_HARNESS_CANDIDATES="$joined"
  export DISPATCH_EMBED_HARNESS_SPEC_RUNES="$spec_runes"
  export DISPATCH_EMBED_HARNESS_SAMPLE="$sample"
  export DISPATCH_EMBED_HARNESS_SEED="$seed"
  export DISPATCH_EMBED_HARNESS_LIMIT="$limit"
  export DISPATCH_EMBED_HARNESS_KEYWORDS="$keywords"
  export DISPATCH_EMBED_HARNESS_SERVER_URL="$server_url"
  export DISPATCH_EMBED_HARNESS_COMMIT="$commit"
  export DISPATCH_EMBED_HARNESS_CONCURRENCY="$concurrency"
  export DISPATCH_AZURE_TENANT_ID="$tenant"
  export DISPATCH_AZURE_CLIENT_ID="$client"
  export DISPATCH_AZURE_FEDERATED_TOKEN_FILE="$token_file"
}

# print_runs: each saved run of the run's directory, as text, between a begin and an end line
# that names its line count and the sha256 of its lines, so unpack can refuse a run the log cut.
# Each run is decompressed once, into a file of the run's own directory that is removed again:
# the count, the digest and the text are all read from it.
print_runs() {
  local file name plain lines digest printed=0
  for file in "$work"/*.jsonl.gz; do
    [[ -e $file ]] || continue
    name=$(basename -- "$file" .jsonl.gz)
    plain=$(mktemp -- "$work/print.XXXXXX")
    gzip -dc -- "$file" > "$plain"
    lines=$(wc -l < "$plain")
    digest=$(sha256sum < "$plain" | cut -d' ' -f1)
    printf 'embed-harness: saved run %s begins\n' "$name"
    cat -- "$plain"
    printf 'embed-harness: saved run %s ends: %d lines, sha256 %s\n' "$name" "$lines" "$digest"
    rm -f -- "$plain"
    printed=$((printed + 1))
  done
  printf 'embed-harness: %d saved runs in %s\n' "$printed" "$work"
}

# compare: TestEmbeddingHarness, then the saved runs it wrote, whether or not it passed.
compare() {
  local status=0
  prepare
  DISPATCH_EMBED_HARNESS=1 run_test TestEmbeddingHarness || status=$?
  print_runs
  ((status == 0)) || fail "the harness failed (go test exited $status)"
}

case $mode in
  dump-set)
    [[ -n $set_file && -n $out ]] || usage_error 'dump-set needs --set and --out'
    dump_set "$set_file" "$out"
    ;;
  compare)
    compare
    ;;
  fusion-control)
    [[ -n $keywords && -n $full ]] || usage_error 'fusion-control needs --set, --keywords and --full'
    full=$(need_file --full "$full")
    if [[ -z $out ]]; then
      out=$(mktemp -d)
      trap 'rm -rf -- "$out"' EXIT
    fi
    prepare
    DISPATCH_EMBED_HARNESS_FUSION_CONTROL=1 DISPATCH_EMBED_HARNESS_FULL="$full" run_test TestHarnessFusionMatchesMainsFullSearch
    ;;
  sample-control)
    [[ -n $floor ]] || usage_error 'sample-control needs --set, --out, --candidate and --floor'
    need_candidates
    need_one_setup
    if [[ -n $run ]]; then
      run=$(need_file --run "$run")
      prepare
    else
      compare
    fi
    DISPATCH_EMBED_HARNESS_SAMPLE_CONTROL=1 DISPATCH_EMBED_HARNESS_RUN="$run" DISPATCH_EMBED_HARNESS_FLOOR="$floor" \
      DISPATCH_EMBED_HARNESS_SET_ID="$set_id" run_test TestHarnessSampleControl
    ;;
  fit-floor)
    [[ -n $table ]] || usage_error 'fit-floor needs --table'
    table=$(need_file --table "$table")
    DISPATCH_EMBED_FLOOR_TABLE="$table" run_test TestFloorFit
    ;;
  unpack)
    [[ -n $log || -n $output ]] && [[ -z $log || -z $output ]] || usage_error 'unpack needs --log or --output, and not both'
    [[ -n $out ]] || usage_error '--out is required'
    mkdir -p -- "$out"
    command -v python3 >/dev/null || fail 'python3 is required'
    python3 -B - "$measure" "${log:+log}${output:+output}" "$log$output" "$out" <<'PY'
import hashlib
import json
import os
import re
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import copy_frames
import quality_run

source, path, out = sys.argv[2:5]
BEGIN = re.compile(r"embed-harness: saved run ([A-Za-z0-9_.-]+) begins")
END = re.compile(r"embed-harness: saved run ([A-Za-z0-9_.-]+) ends: ([0-9]+) lines, sha256 ([0-9a-f]{64})")
# The line print_runs ends with, which says how many runs it printed: an output cut after a
# whole run holds every frame it holds, and this count is what says that it holds them all.
COUNT = re.compile(r"embed-harness: ([0-9]+) saved runs in .+")


def refuse(message):
    print(f"embed-harness: {message}", file=sys.stderr)
    raise SystemExit(1)


if source == "log":
    try:
        records = copy_frames.check_log(path)
    except (OSError, copy_frames.FrameError) as refused:
        refuse(f"the copy run's log is refused: {refused}")
    texts = [record.get("output") or "" for record in records
             if record["kind"] == "script" and str(record.get("path", "")).endswith("embed-harness.sh")]
    if not texts:
        refuse("the log frames no output of embed-harness.sh")
else:
    try:
        texts = [Path(path).read_text(encoding="utf-8")]
    except OSError as refused:
        refuse(f"cannot read the script's output: {refused}")

# Every run is read whole and written beside --out's files before one is moved into place, so a
# refused output leaves no run in --out.
runs = {}
for text in texts:
    name, lines, held, counted = None, [], 0, None
    for line in text.split("\n"):
        if name is None:
            begun = BEGIN.fullmatch(line)
            if begun:
                name, lines = begun[1], []
                continue
            tallied = COUNT.fullmatch(line)
            if tallied:
                counted = int(tallied[1])
            continue
        ended = END.fullmatch(line)
        if not ended:
            lines.append(line)
            continue
        if ended[1] != name:
            refuse(f"saved run {name} ends as {ended[1]}")
        body = "".join(row + "\n" for row in lines)
        if int(ended[2]) != len(lines) or hashlib.sha256(body.encode()).hexdigest() != ended[3]:
            refuse(f"saved run {name} is not whole: the output holds {len(lines)} of its {ended[2]} lines, or other bytes")
        if name in runs:
            refuse(f"saved run {name} is printed twice")
        try:
            rows = [json.loads(row) for row in lines]
            runs[name] = (rows[0]["saved_run"], rows[1:])
        except (ValueError, LookupError, TypeError):
            refuse(f"saved run {name} holds a line that is no saved run's")
        name, held = None, held + 1
    if name is not None:
        refuse(f"saved run {name} has no end: the output was cut")
    if held and counted is None:
        refuse(f"the output holds {held} saved runs and no count of them: it was cut")
    if counted is not None and counted != held:
        refuse(f"the output holds {held} saved runs, and it says it printed {counted}: it was cut")
if not runs:
    refuse("the output holds no saved run")
with tempfile.TemporaryDirectory(dir=out, prefix=".unpack.") as scratch:
    for name, (header, rows) in runs.items():
        quality_run.write_saved_run(Path(scratch) / f"{name}.jsonl.gz", header, rows)
        try:
            quality_run.read_saved_run(Path(scratch) / f"{name}.jsonl.gz")
        except quality_run.RunRefused as refused:
            refuse(f"score_set.py refuses saved run {name}: {refused}")
    for name in runs:
        target = Path(out) / f"{name}.jsonl.gz"
        os.replace(Path(scratch) / f"{name}.jsonl.gz", target)
        print(target)
PY
    ;;
esac
