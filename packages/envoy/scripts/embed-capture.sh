#!/usr/bin/env bash
# packages/envoy/scripts/embed-capture.sh
#
# The capture of each candidate's answers for dispatch://INFRA-5538 (task 1 of its plan, RC3), made
# before any measurement client of a candidate is written: one fixture for each shape the output
# takes, a success answer for one query and for a batch of passages at the asked size, the
# throttled answer (Azure's 429, Vertex AI's 429 RESOURCE_EXHAUSTED) and the answer to an input
# past the model's limit. It runs in a builds Job as the evaluation identity, a dispatch-eval-* Job
# as dispatch://INFRA-5539 fences it, which a copy run of dispatch://INFRA-5535 starts and runs it in
# as a named script (scripts/search-measure/README.md, "The copy run"); the unpack mode runs on the
# pod that started the run.
#
#   embed-capture.sh capture --out DIR --candidate SPEC... [options]
#       TestCaptureServiceAnswers (internal/dispatch/embedharness): asks each candidate's service
#       for each shape and writes each request and its answer into its fixture file, then prints
#       each fixture whole between a begin and an end line, which is how the fixtures leave the
#       Job: the copy run frames a named script's output.
#   embed-capture.sh unpack (--log RAW_LOG | --output FILE) --fixtures DIR
#       Writes the fixtures a capture printed, from the copy run's raw log (copy_frames.py) or
#       from the script's output as text, to DIR/<candidate>/<shape>.json: every fixture, or none
#       where one of them is not whole. DIR is internal/dispatch/embedharness/testdata.
#
# Options:
#   --out DIR               where the run's files go (the copy Job's {out}). Each run writes into a
#                           directory of its own under it, embed-capture.<random>.
#   --candidate SPEC        one candidate, as comma-separated key=value pairs: name, the directory
#                           of its fixtures; form, its service's request (cohere-azure, gemini-001,
#                           gemini-2, qwen3-tei or voyage); and the keys the form needs, each a value
#                           INFRA-5539 holds: endpoint (cohere-azure: the Azure AI Foundry resource's
#                           models URL; qwen3-tei: the endpoint's dedicated DNS as an https URL;
#                           voyage: the whole URL a call is posted to, the route of the endpoint
#                           that takes the hosted Voyage API's /embeddings body), deployment
#                           (cohere-azure), endpoint_id (qwen3-tei), location (gemini-001,
#                           gemini-2, qwen3-tei) and model (voyage: voyage-4 or voyage-4-large).
#                           Optional: size (default 1536, 1024 for voyage), limit_tokens (the
#                           model's input limit, which the long text passes), inputs=queries for a
#                           deployment that serves queries alone (Cohere Embed v5 Fast), and
#                           ask_size=false to leave the size out of the request. Give it once for
#                           each candidate.
#   --burst-calls N         the most calls the burst that draws a throttled answer sends (default
#                           1000); it stops at the first 429.
#   --burst-concurrency N   how many of them are in flight at once (default 32).
#   --timeout DURATION      go test's -timeout (default 0: the Job's own deadline bounds the run).
#   --azure-tenant-id ID, --azure-client-id ID, --azure-token-file FILE
#                           the keyless Azure sign-in of a cohere-azure candidate (the copy Job's
#                           ${profile.azure.tenant_id}, ${profile.azure.client_id},
#                           {azure_token_file}). A Vertex AI form signs in as the Job's Google
#                           identity, through the metadata server, with no option.
#   --log RAW_LOG, --output FILE, --fixtures DIR
#                           for unpack.
#
# A fixture holds the fixtures' own texts, the service's answers and no credential: every name of
# the deployment (the endpoint, the deployment, the endpoint id and the project) is a placeholder
# in its request and in its answer, since the repository holds none of them. A capture that fails
# still prints the fixtures it wrote before it failed.
set -euo pipefail
set +x
umask 077

fail() { printf 'embed-capture: %s\n' "$*" >&2; exit 1; }
usage_error() { printf 'embed-capture: %s\nSee the usage in embed-capture.sh.\n' "$*" >&2; exit 2; }

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(cd -- "$here/.." && pwd)
measure=$(cd -- "$here/../../.." && pwd)/scripts/search-measure
readonly here envoy measure
readonly package=./internal/dispatch/embedharness/

(($#)) || usage_error 'name a mode: capture or unpack'
mode=$1
shift
case $mode in
  capture|unpack) ;;
  *) usage_error "unknown mode: $mode" ;;
esac

out='' burst_calls='' burst_concurrency='' timeout=0 tenant='' client='' token_file='' log='' output='' fixtures=''
candidates=()
while (($#)); do
  case $1 in
    --out|--candidate|--burst-calls|--burst-concurrency|--timeout|--azure-tenant-id|--azure-client-id|--azure-token-file|--log|--output|--fixtures)
      [[ -n ${2:-} && $2 != --* ]] || usage_error "missing value for $1" ;;
    *) usage_error "unknown argument: $1" ;;
  esac
  case $1 in
    --out) out=$2 ;;
    --candidate) candidates+=("$2") ;;
    --burst-calls) burst_calls=$2 ;;
    --burst-concurrency) burst_concurrency=$2 ;;
    --timeout) timeout=$2 ;;
    --azure-tenant-id) tenant=$2 ;;
    --azure-client-id) client=$2 ;;
    --azure-token-file) token_file=$2 ;;
    --log) log=$2 ;;
    --output) output=$2 ;;
    --fixtures) fixtures=$2 ;;
  esac
  shift 2
done

# print_fixtures DIR: each fixture under DIR, as text, between a begin and an end line that names
# its line count and the sha256 of its lines, so unpack can refuse a fixture the log cut.
print_fixtures() {
  local file name lines digest printed=0
  while IFS= read -r -d '' file; do
    name=${file#"$1"/}
    lines=$(wc -l < "$file")
    digest=$(sha256sum < "$file" | cut -d' ' -f1)
    printf 'embed-capture: fixture %s begins\n' "$name"
    cat -- "$file"
    printf 'embed-capture: fixture %s ends: %d lines, sha256 %s\n' "$name" "$lines" "$digest"
    printed=$((printed + 1))
  done < <(find "$1" -mindepth 2 -maxdepth 2 -type f -name '*.json' -print0 | LC_ALL=C sort -z)
  printf 'embed-capture: %d fixtures in %s\n' "$printed" "$1"
}

case $mode in
  capture)
    [[ -n $out ]] || usage_error '--out is required'
    ((${#candidates[@]})) || usage_error '--candidate is required'
    for spec in "${candidates[@]}"; do
      [[ $spec != *$'\n'* ]] || usage_error 'a --candidate holds a line break'
    done
    for number in "$burst_calls" "$burst_concurrency"; do
      [[ -z $number || $number =~ ^[1-9][0-9]*$ ]] || usage_error "a burst's calls and concurrency are whole numbers above zero, not $number"
    done
    if [[ -n $token_file ]]; then
      [[ -f $token_file && -r $token_file ]] || usage_error "--azure-token-file is not a readable file: $token_file"
      # go test runs the package's tests in the package's own directory.
      token_file="$(cd -- "$(dirname -- "$token_file")" && pwd)/$(basename -- "$token_file")"
    fi
    command -v go >/dev/null || fail 'go is required'
    mkdir -p -- "$out"
    work=$(mktemp -d -- "$(cd -- "$out" && pwd)/embed-capture.XXXXXX")
    joined=$(printf '%s\n' "${candidates[@]}")
    export DISPATCH_EMBED_CAPTURE=1
    export DISPATCH_EMBED_CAPTURE_OUT="$work"
    export DISPATCH_EMBED_CAPTURE_CANDIDATES="$joined"
    export DISPATCH_EMBED_CAPTURE_BURST_CALLS="$burst_calls"
    export DISPATCH_EMBED_CAPTURE_BURST_CONCURRENCY="$burst_concurrency"
    export DISPATCH_AZURE_TENANT_ID="$tenant"
    export DISPATCH_AZURE_CLIENT_ID="$client"
    export DISPATCH_AZURE_FEDERATED_TOKEN_FILE="$token_file"
    status=0
    (cd -- "$envoy" && go test -count=1 -timeout "$timeout" -run '^TestCaptureServiceAnswers$' -v "$package") || status=$?
    print_fixtures "$work"
    ((status == 0)) || fail "the capture failed (go test exited $status)"
    ;;
  unpack)
    [[ -n $log || -n $output ]] && [[ -z $log || -z $output ]] || usage_error 'unpack needs --log or --output, and not both'
    [[ -n $fixtures ]] || usage_error '--fixtures is required'
    [[ -d $fixtures ]] || usage_error "--fixtures is not a directory: $fixtures"
    command -v python3 >/dev/null || fail 'python3 is required'
    python3 -B - "$measure" "${log:+log}${output:+output}" "$log$output" "$fixtures" <<'PY'
import hashlib
import json
import os
import re
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import copy_frames

source, path, fixtures = sys.argv[2:5]
NAME = r"([A-Za-z0-9_-]+)/([A-Za-z0-9_-]+)\.json"
BEGIN = re.compile(r"embed-capture: fixture " + NAME + " begins")
END = re.compile(r"embed-capture: fixture " + NAME + r" ends: ([0-9]+) lines, sha256 ([0-9a-f]{64})")
# The line print_fixtures ends with, which says how many fixtures it printed: an output cut
# after a whole fixture holds every frame it holds, and this count is what says it holds them all.
COUNT = re.compile(r"embed-capture: ([0-9]+) fixtures in .+")


def refuse(message):
    print(f"embed-capture: {message}", file=sys.stderr)
    raise SystemExit(1)


if source == "log":
    try:
        records = copy_frames.check_log(path)
    except (OSError, copy_frames.FrameError) as refused:
        refuse(f"the copy run's log is refused: {refused}")
    texts = [record.get("output") or "" for record in records
             if record["kind"] == "script" and str(record.get("path", "")).endswith("embed-capture.sh")]
    if not texts:
        refuse("the log frames no output of embed-capture.sh")
else:
    try:
        texts = [Path(path).read_text(encoding="utf-8")]
    except OSError as refused:
        refuse(f"cannot read the script's output: {refused}")

# Every fixture is read whole, and written beside --fixtures' files before one is moved into
# place, so a refused output leaves every fixture as it was.
found = {}
for text in texts:
    name, lines, held, counted = None, [], 0, None
    for line in text.split("\n"):
        if name is None:
            begun = BEGIN.fullmatch(line)
            if begun:
                name, lines = (begun[1], begun[2]), []
                continue
            tallied = COUNT.fullmatch(line)
            if tallied:
                counted = int(tallied[1])
            continue
        ended = END.fullmatch(line)
        if not ended:
            lines.append(line)
            continue
        shown = "/".join(name)
        if (ended[1], ended[2]) != name:
            refuse(f"fixture {shown} ends as {ended[1]}/{ended[2]}")
        body = "".join(row + "\n" for row in lines)
        if int(ended[3]) != len(lines) or hashlib.sha256(body.encode()).hexdigest() != ended[4]:
            refuse(f"fixture {shown} is not whole: the output holds {len(lines)} of its {ended[3]} lines, or other bytes")
        if name in found:
            refuse(f"fixture {shown} is printed twice")
        try:
            fixture = json.loads(body)
        except ValueError:
            refuse(f"fixture {shown} is no JSON")
        if not isinstance(fixture, dict) or (fixture.get("candidate"), fixture.get("shape")) != name:
            refuse(f"fixture {shown} names another candidate or shape")
        found[name] = body
        name, held = None, held + 1
    if name is not None:
        refuse(f"fixture {'/'.join(name)} has no end: the output was cut")
    if held and counted is None:
        refuse(f"the output holds {held} fixtures and no count of them: it was cut")
    if counted is not None and counted != held:
        refuse(f"the output holds {held} fixtures, and it says it printed {counted}: it was cut")
if not found:
    refuse("the output holds no fixture")
root = Path(fixtures)
with tempfile.TemporaryDirectory(dir=root, prefix=".unpack.") as scratch:
    for (candidate, shape), body in found.items():
        (Path(scratch) / f"{candidate}.{shape}.json").write_text(body, encoding="utf-8")
    for (candidate, shape) in sorted(found):
        target = root / candidate / f"{shape}.json"
        target.parent.mkdir(exist_ok=True)
        staged = Path(scratch) / f"{candidate}.{shape}.json"
        os.chmod(staged, 0o644)
        os.replace(staged, target)
        print(target)
PY
    ;;
esac
