#!/usr/bin/env bash
# The live proof that a running Dispatch reads a stored document version whose text ends its lines
# with CR LF, or with lone carriage returns, as it reads the same version with line feeds alone:
# the version read with its blocks, the issue and project block reads at a past time (`as_of`) and
# the text read at a past time, with and without its blocks. It builds `envoy-dispatch` from the
# commit `--commit` names, starts it with a private database the way the browser suite's harness
# starts it (packages/dispatch/e2e/harness-up.ts), seeds each document's one version by a direct
# write to that database, as a write from before line endings were normalized could have stored
# it, and reads each over HTTP as a person signed in through dev sign-in. The probe is the Python
# program at the end of this file, which the run feeds to python3 on its standard input.
#
#   bash scripts/e2e/version-line-feeds-reads.sh --commit <rev> [--out <dir>]
#
# --commit is required and names the commit whose Dispatch the run builds, a commit this checkout
# holds. Its tree is taken with `git archive` into the run's own work directory, so the checkout is
# never touched. To check a change before its merge, make the merge of its head with the default
# branch in this checkout and name that merge; to check a deployment, check out the commit it
# serves and name it. --out names the directory the run writes its evidence to, which must not
# exist or must be an empty directory the run can list, so every file in it is this run's; by
# default that is `out` inside the run's work directory, a new directory under TMPDIR. The run
# prints both directories when it starts and when it ends, and keeps both.
#
# It needs a full checkout of this repository that holds the commit it builds, which it takes with
# `git archive` from --commit (a CI checkout is shallow and carries none but its own head, and which
# commit to build is the caller's choice), and a Linux host with git, tar, go, bun, python3, psql,
# createdb, pg_isready and flock, the PostgreSQL server packages and extensions the checkout's
# packages/daemon/docker/legion-testpg starts its cluster with (pgvector and pg_textsearch; a Legion
# worker image of the checkout's release holds them), and network access for `bun install` and Go's
# module downloads.
#
# Before it reads anything, the run compares the blob of this file, and the blob of
# packages/daemon/docker/legion-testpg, the one other file of the checkout it runs, with each
# file's blob at the checkout's HEAD (`git rev-parse HEAD:<path>`). It prints the HEAD commit and
# the blob ids, and fails when either pair differs: a copy of this script whose bytes are not the
# committed file's, or one run from outside a checkout, reads nothing.
#
# Its PostgreSQL is a private cluster of the checkout's packages/daemon/docker/legion-testpg in the
# run's work directory, on a loopback port the kernel picked, for the user legion_vlf with no
# password; the run makes its own database there, and stops that cluster when it ends. Nothing
# reaches a deployed Dispatch, and no value of a deployment is an input.
#
# The probe prints one line per assertion:
#   CHECK PASS|FAIL <name> :: <detail>  a CR LF version against its copy with line feeds alone, on
#                                       the issue: each of the seven reads of each answers 200 (the
#                                       version read twice, the blocks read at a past time, and the
#                                       text read at that time in both forms, with and without
#                                       blocks); each read with blocks answers the same blocks,
#                                       types, attributes, ranges and named ids, and the same
#                                       rendering once each minted id is set aside; each range of
#                                       each document slices the rendering it indexes at its block;
#                                       the text read without blocks of each answers its stored
#                                       bytes; each document's two version reads answer the same
#                                       bytes; the minted ids are named from the stored bytes; and
#                                       no read writes a version of either
#   PROBE PASS|FAIL <name> :: <detail>  lone carriage returns, mixed line endings, versions that
#                                       hold an ask block, the project block read, concurrent and
#                                       conditional reads, a malformed typed block that stays
#                                       refused 409 DOC_SCHEMA, and that no read writes a version of
#                                       any other seeded document
# and a RESULT line for each kind. Once every read is made, answers.json in the evidence directory
# holds the status and body of every GET the probe made of a seeded document, so the answers of two
# builds can be compared; a probe that stops before then writes none.
#
# Exit 0: every assertion passed. Exit 1 otherwise: a guard or an argument refused the run, a step
# stopped it, or an assertion failed. exit-status in the evidence directory keeps the status the
# run stopped with, and `statuses` names the status of the steps install, build and route: route=1
# is a CHECK assertion that failed or a probe that stopped before its results (route.log says
# which), and route=2 a PROBE assertion alone.
set -euo pipefail

fail() {
  echo "FAIL $*" >&2
  exit 1
}

# The absolute path of the file bash runs, resolved from the caller's working directory, as bash
# resolved it: a relative path given to git -C would be resolved against the checkout instead.
self_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P) ||
  fail "guard: cannot resolve the directory of ${BASH_SOURCE[0]}"
self=$self_dir/$(basename "${BASH_SOURCE[0]}")
root=$(cd "$(dirname "$self")/../.." && pwd -P) || fail "guard: cannot resolve the checkout of $self"
commit_arg=''
OUT=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --commit) commit_arg=${2:-}; shift 2 || fail "arguments: --commit takes a commit" ;;
    --out) OUT=${2:-}; shift 2 || fail "arguments: --out takes a directory" ;;
    *) fail "arguments: unknown argument $1 (usage: --commit <rev> [--out <dir>])" ;;
  esac
done
# A relative --out is made ./<path>, so a value that begins with `-` reaches find, mkdir and cd as
# a path and never as an option.
case $OUT in
  '' | /*) ;;
  *) OUT=./$OUT ;;
esac

# The guard comes before any read: what this run checks is only what the committed file says.
top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null) ||
  fail "guard: $self is not in a git checkout, so no committed file says what it runs"
[ "$(cd "$top" && pwd -P)" = "$root" ] ||
  fail "guard: $self is not at scripts/e2e/ of the checkout $top"
head=$(git -C "$root" rev-parse --verify HEAD) || fail "guard: the checkout $root has no HEAD commit"
driver_blob=$(git -C "$root" hash-object --no-filters -- "$self") || fail "guard: cannot hash $self"
driver_want=$(git -C "$root" rev-parse --verify --quiet "HEAD:scripts/e2e/version-line-feeds-reads.sh") ||
  fail "guard: HEAD $head holds no scripts/e2e/version-line-feeds-reads.sh"
testpg=$root/packages/daemon/docker/legion-testpg
testpg_blob=$(git -C "$root" hash-object --no-filters -- "$testpg") || fail "guard: cannot hash $testpg"
testpg_want=$(git -C "$root" rev-parse --verify --quiet "HEAD:packages/daemon/docker/legion-testpg") ||
  fail "guard: HEAD $head holds no packages/daemon/docker/legion-testpg"
echo "OBSERVED checkout HEAD $head"
echo "OBSERVED driver blob $driver_blob, at HEAD $driver_want"
echo "OBSERVED legion-testpg blob $testpg_blob, at HEAD $testpg_want"
[ "$driver_blob" = "$driver_want" ] ||
  fail "guard: the file run ($self, blob $driver_blob) is not scripts/e2e/version-line-feeds-reads.sh at HEAD $head (blob $driver_want)"
[ "$testpg_blob" = "$testpg_want" ] ||
  fail "guard: packages/daemon/docker/legion-testpg (blob $testpg_blob) is not the file at HEAD $head (blob $testpg_want)"

[ -n "$commit_arg" ] || fail "arguments: --commit is required: it names the commit whose Dispatch the run builds"
commit=$(git -C "$root" rev-parse --verify --quiet "$commit_arg^{commit}") ||
  fail "arguments: --commit $commit_arg names no commit this checkout holds"
for tool in git tar go bun python3 psql createdb pg_isready flock; do
  command -v "$tool" >/dev/null || fail "prerequisites: $tool is not on PATH"
done
# Every file in the evidence directory is this run's: an --out that already holds anything, such
# as an earlier run's statuses or answers.json, is refused before the run writes there. find prints
# the path only for an empty directory it could read, so a file, a directory it cannot list and one
# that holds anything are each refused.
if [ -n "$OUT" ] && [ -e "$OUT" ]; then
  empty=$(find -H "$OUT" -maxdepth 0 -type d -empty 2>/dev/null) || empty=''
  [ -n "$empty" ] || fail "arguments: --out $OUT exists and is not an empty directory this run can list; name a new one"
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/version-line-feeds-reads.XXXXXX") || fail "setup: mktemp could not make a work directory"
[ -n "$OUT" ] || OUT=$work/out
mkdir -p "$OUT" "$work/src" || fail "setup: cannot make $OUT"
OUT=$(cd "$OUT" && pwd -P) || fail "setup: cannot resolve $OUT"
echo "OBSERVED evidence directory $OUT; work directory $work"

harness=''
testpg_dir=$work/testpg
# finish runs at every exit from here on. Any status but 0 becomes 1, so the run's exit says only
# whether every assertion passed. exit-status in the evidence directory keeps the status the run
# stopped with: a step that `set -e` stops shows it there, after that command's own output.
# shellcheck disable=SC2329 # the EXIT trap below runs it
finish() {
  local rc=$?
  trap - EXIT
  if [ -n "$harness" ]; then
    kill "$harness" 2>/dev/null || true
    wait "$harness" 2>/dev/null || true
  fi
  if [ -d "$testpg_dir/data" ]; then
    LEGION_TESTPG_DIR="$testpg_dir" "$testpg" stop >> "$OUT/pg.log" 2>&1 || true
  fi
  printf '%s\n' "$rc" > "$OUT/exit-status"
  date -u +%FT%TZ > "$OUT/ended-at"
  echo "OBSERVED evidence kept in $OUT; work directory $work"
  echo "JOB-END rc=$rc"
  [ "$rc" = 0 ] || exit 1
  exit 0
}
trap finish EXIT

printf '%s\n' "$head" > "$OUT/checkout-head.txt"
printf 'driver %s\nlegion-testpg %s\n' "$driver_blob" "$testpg_blob" > "$OUT/blobs.txt"
printf '%s\n' "$commit" > "$OUT/tree-head.txt"
git -C "$root" log -1 --format='%H %P %s' "$commit" > "$OUT/tree-log.txt"
date -u +%FT%TZ > "$OUT/started-at"

git -C "$root" archive --format=tar "$commit" | tar -x -C "$work/src"
unset DATABASE_URL DISPATCH_TEST_DATABASE_URL
export GOMAXPROCS=6 GOGC=60 GOFLAGS=-p=4
FAILED=0
vlf_step() {
  local name=$1; shift
  local rc=0
  "$@" > "$OUT/$name.log" 2>&1 || rc=$?
  printf '%s=%s\n' "$name" "$rc" | tee -a "$OUT/statuses"
  if [ "$rc" -ne 0 ]; then FAILED=1; fi
}
# legion-testpg serves exactly the port its DSN names, so the run picks a free loopback port, and
# its data directory is the run's, so the end of the run stops this cluster and no other.
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
pg_url="postgres://legion_vlf@127.0.0.1:$port"
# shellcheck disable=SC2094 # legion-testpg appends to this log in place; nothing here reads it
LEGION_TESTPG_DIR="$testpg_dir" LEGION_TESTPG_LOG="$OUT/pg.log" LEGION_TEST_PG_DSN="$pg_url/legion?sslmode=disable" \
  "$testpg" ensure >> "$OUT/pg.log" 2>&1 ||
  fail "postgres: legion-testpg could not serve the run's cluster from $testpg_dir; see $OUT/pg.log"
db="dispatch_tcr_$(date +%s)"
createdb -h 127.0.0.1 -p "$port" -U legion_vlf "$db"
export DATABASE_URL="$pg_url/$db?sslmode=disable"
vlf_step install bun install --cwd "$work/src" --frozen-lockfile
vlf_step build go -C "$work/src/packages/envoy" build -tags testhooks -o "$work/dispatch-e2e" ./cmd/dispatch
[ "$FAILED" = 0 ] || fail "setup: a step failed; see $OUT/statuses"
# The server runs the version pass every 200 ms, so a version the probe reads can be a delta. The
# harness's run-server.sh unsets every inherited DISPATCH_* setting, so the interval is set by a
# launch wrapper after that sweep.
printf '#!/bin/sh\nexport DISPATCH_TEST_VERSION_PASS_INTERVAL=200ms\nexec "%s" "$@"\n' "$work/dispatch-e2e" > "$work/dispatch-passing"
chmod +x "$work/dispatch-passing"
cd "$work/src/packages/dispatch"
export DISPATCH_E2E_SERVER_BIN="$work/dispatch-passing" DISPATCH_E2E_REAL_BROKER=0
bun e2e/harness-up.ts > "$OUT/exports.sh" 2> "$OUT/harness.log" &
harness=$!
for _ in $(seq 1 600); do
  grep -q 'DISPATCH_E2E_REUSE_SERVERS=1' "$OUT/exports.sh" 2>/dev/null && break
  kill -0 "$harness" 2>/dev/null || break
  sleep 1
done
grep -q 'DISPATCH_E2E_REUSE_SERVERS=1' "$OUT/exports.sh" ||
  fail "harness: harness-up.ts exited, or printed no exports within 600 s; see $OUT/harness.log"
grep -v 'DATABASE_URL' "$OUT/exports.sh" > "$OUT/ports.txt" || true
vlf_step route python3 - "$OUT/exports.sh" "$OUT/answers.json" <<'PYTHON_PROBE_END'
"""The probe of scripts/e2e/version-line-feeds-reads.sh, against a running Dispatch with a private
database. The driver feeds it to python3 on standard input, with two arguments: the harness's
exports file, whose shell-quoted DISPATCH_E2E_PORT and DATABASE_URL it reads as data, and the path
answers.json is written to.

Seeds, by a direct write to artifact_versions after an upload, pairs of documents on one issue
(and one pair on the project): each pair is one version stored with carriage returns and the same
version with line feeds alone. Reads each over HTTP. Prints one line per assertion:
  CHECK PASS|FAIL <name> :: <detail>   assertions about a CR LF version and its line-feed copy
  PROBE PASS|FAIL <name> :: <detail>   assertions beyond them (other line endings, wrong inputs)
and, once every read is made, writes the status and body of every GET it made of a seeded document
to answers.json, so two builds' answers can be compared offline.
Exits 1 when any CHECK fails, or when it stops before its results (a refused setup request, an
exception); 2 when only a PROBE fails.
"""
import hashlib
import json
import re
import shlex
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from concurrent.futures import ThreadPoolExecutor


def read_harness_exports(path):
    values = {}
    with open(path) as exports:
        for number, line in enumerate(exports, 1):
            words = shlex.split(line, comments=True)
            if not words:
                continue
            if len(words) != 2 or words[0] != "export" or "=" not in words[1]:
                raise SystemExit(f"harness exports line {number} is not one export assignment")
            name, value = words[1].split("=", 1)
            values[name] = value
    missing = [name for name in ("DISPATCH_E2E_PORT", "DATABASE_URL") if not values.get(name)]
    if missing:
        raise SystemExit(f"harness exports name no {', '.join(missing)}")
    return values


HARNESS = read_harness_exports(sys.argv[1])
BASE = f"http://127.0.0.1:{HARNESS['DISPATCH_E2E_PORT']}"
DATABASE_URL, OUT_JSON = HARNESS["DATABASE_URL"], sys.argv[2]
NS = uuid.UUID("3bd9c1cc-463e-4926-b80f-547a64560898")  # docs.versionBlockIDNamespace
UUIDRE = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
NAMED = {"k1", "go"}
RESULTS = {"CHECK": [[], []], "PROBE": [[], []]}  # [passed, failed]
COOKIE = None

T1 = ("# Pressure log\n\n"
      "The valve paragraph opens the log.\n\n"
      ':::callout{#k1 kind="note" title="Named"}\nThe named callout holds.\n:::\n\n'
      ':::callout{kind="warning" title="Unnamed"}\nThe unnamed callout drifts.\n:::\n')
# T2 opens a typed block on its first line, so with lone carriage returns its whole text is one
# "line" to a parser that ends lines at line feeds alone.
T2 = (':::callout{#k1 kind="note" title="Named"}\nThe first line opens this callout.\n:::\n\n'
      "A paragraph between the callouts.\n\n"
      ':::callout{kind="warning" title="Unnamed"}\nThe unnamed callout drifts.\n:::\n')
ASK = (':::ask{#go urgency="med" multiple="false"}\nShip it on Friday?\n\n'
       "- Yes: Friday.\n- No: Later.\n:::\n")
T3 = T1 + "\n" + ASK
T3S = T3.replace('multiple="false"}', 'multiple="false" state="open"}')
BAD = '# Broken\n\n:::callout kind="note"\nNo braces on this opener.\n:::\n'
PARAGRAPHS = {"The valve paragraph opens the log.", "The named callout holds.",
              "The unnamed callout drifts.", "The first line opens this callout.",
              "A paragraph between the callouts.", "Ship it on Friday?",
              "Yes: Friday.", "No: Later."}


def crlf(text):
    return text.replace("\n", "\r\n")


def lone_cr(text):
    return text.replace("\n", "\r")


def line_feeds(text):
    """pmdoc.LineFeeds: each CR LF, then each lone CR, as a line feed."""
    return re.sub(r"\r\n?", "\n", text)


def mixed(text):
    """text with its line endings cycling CR LF, LF, CR, never a CR right before an LF."""
    lines = text.split("\n")
    out, cycle = [], ["\r\n", "\n", "\r"]
    for index, line in enumerate(lines[:-1]):
        ending = cycle[index % 3]
        if ending == "\r" and lines[index + 1] == "" and index + 1 < len(lines) - 1 and cycle[(index + 1) % 3] == "\n":
            ending = "\r\n"
        out.append(line + ending)
    out.append(lines[-1])
    result = "".join(out)
    assert line_feeds(result) == text, "mixed() must read back as its line-feed text"
    assert "\r\n" in result and "\r" in result.replace("\r\n", "") and "\n" in result.replace("\r\n", "")
    return result


def record(kind, name, ok, detail=""):
    print(f"{kind} {'PASS' if ok else 'FAIL'} {name}" + (f" :: {detail}" if detail else ""), flush=True)
    RESULTS[kind][0 if ok else 1].append(name)
    return ok


def check(name, ok, detail=""):
    return record("CHECK", name, ok, detail)


def probe(name, ok, detail=""):
    return record("PROBE", name, ok, detail)


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def sign_in(login):
    opener = urllib.request.build_opener(_NoRedirect)
    try:
        opener.open(BASE + "/auth/_dev/signin?login=" + urllib.parse.quote(login), timeout=60)
    except urllib.error.HTTPError as error:
        if error.code != 302:
            raise
        for header in error.headers.get_all("Set-Cookie") or []:
            name, _, rest = header.partition("=")
            if name.strip() == "dsession":
                return "dsession=" + rest.split(";", 1)[0]
    raise SystemExit("dev sign-in set no dsession cookie")


def call(method, path, body=None, headers=None):
    """Answers (status, raw bytes, decoded JSON or None, response headers)."""
    sent = {"Cookie": COOKIE, "Origin": BASE}
    sent.update(headers or {})
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        sent["Content-Type"] = "application/json"
    request = urllib.request.Request(BASE + path, data=data, method=method, headers=sent)
    try:
        with urllib.request.urlopen(request, timeout=60) as response:
            status, raw, got = response.status, response.read(), dict(response.headers)
    except urllib.error.HTTPError as error:
        status, raw, got = error.code, error.read(), dict(error.headers)
    try:
        decoded = json.loads(raw) if raw else None
    except ValueError:
        decoded = None
    return status, raw, decoded, got


def sql(statement, *args):
    command = ["psql", DATABASE_URL, "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1"]
    for index, arg in enumerate(args, 1):
        command += ["-v", f"a{index}={arg}"]
    done = subprocess.run(command, input=statement, capture_output=True, text=True, check=True)
    return done.stdout.rstrip("\n")


def stored(artifact):
    """Each version of artifact as number|bytes|SHA-256 of its text, a delta row's read through
    artifact_version_text, which the server's version pass may write while the probe reads."""
    return sql("select v.number, octet_length(v.text), encode(sha256(convert_to(v.text, 'UTF8')), 'hex') "
               "from (select number, case when markdown is not null then markdown "
               "else artifact_version_text(artifact_id, number) end as text "
               "from artifact_versions where artifact_id = :'a1') v order by v.number", artifact)


def seed(upload_path, name, upload_text, text):
    """A document uploaded with upload_text, its one version then overwritten with text, as a
    write before line-feed normalization could have stored it."""
    status, raw, made, _ = call("POST", upload_path, {"name": name, "content": upload_text})
    if status != 201:
        raise SystemExit(f"upload {name}: {status} {raw[:300]!r}")
    artifact = made["artifact"]
    time.sleep(1.0)
    sql("update artifact_versions set markdown = :'a1', document_token = null, renderer_version = null, "
        "head_version = null, doc_update_row = null where artifact_id = :'a2' and number = 1",
        text, artifact["id"])
    want = f"1|{len(text.encode())}|{hashlib.sha256(text.encode()).hexdigest()}"
    got = stored(artifact["id"])
    if got != want:
        raise SystemExit(f"seed {name}: stored {got!r}, want {want!r}")
    artifact["stored"] = text
    artifact["slug"] = artifact.get("slug") or name.replace(".", "-")
    return artifact


def minted_names(text, count=64):
    digest = hashlib.sha256(text.encode()).hexdigest()
    return {str(uuid.uuid5(NS, f"{digest}\n{n}")) for n in range(count)}


def aside(rendering):
    return UUIDRE.sub("<minted>", rendering)


def comparable(blocks):
    """type, range, attributes, table and the id where the text names one."""
    return [{"type": b.get("type"), "from": b.get("from"), "to": b.get("to"),
             "attributes": b.get("attributes"), "table": b.get("table"),
             "id": b.get("id") if b.get("id") in NAMED else None} for b in blocks or []]


def cuts_ok(rendering, blocks):
    """Each block's range slices rendering at that block: a typed block from its opening line,
    which writes its type and its id, to its closing fence; a heading or a paragraph its text."""
    data, bad = rendering.encode(), []
    for block in blocks or []:
        cut = data[block["from"]:block["to"]].decode("utf-8", "replace").rstrip("\n")
        kind = block.get("type")
        if kind in ("callout", "ask"):
            ok = cut.startswith(f":::{kind}{{#{block.get('id')} ") and cut.endswith("\n:::")
        elif kind == "heading":
            ok = cut in ("# Pressure log", "# Broken")
        elif kind == "paragraph":
            ok = cut in PARAGRAPHS
        else:
            ok = bool(cut.strip())
        if not ok:
            bad.append((kind, block.get("id"), cut[:80]))
    return not bad and bool(blocks), bad


def read_all(doc, key, cut, project=None):
    """Every read of doc: the version read twice, the blocks read at the cut on its owner, and the
    text read at the cut with and without blocks in both forms."""
    q = urllib.parse.quote(cut)
    got = {}
    for index in (1, 2):
        got[f"version{index}"] = call("GET", f"/api/v1/artifacts/{doc['id']}/versions/1?blocks=true")
    owner = f"/api/v1/projects/{project}" if project else f"/api/v1/issues/{key}"
    got["blocks"] = call("GET", f"{owner}/artifacts/{doc['slug']}/blocks?as_of={q}")
    for form, headers in (("asks", {"Dispatch-Asks": "1"}), ("kept", {})):
        for with_blocks in (False, True):
            path = f"/api/v1/artifacts/{doc['id']}/text?as_of={q}" + ("&blocks=true" if with_blocks else "")
            got[f"text-{form}-{'blocks' if with_blocks else 'plain'}"] = call("GET", path, headers=headers)
    return got


def body(answer):
    return answer[2] if answer[0] == 200 else None


def compare_pair(kind, label, variant, lf, vdoc, ldoc, rendered_forms=()):
    """kind's assertions that variant's reads answer as lf's reads, that each document's two
    version reads answer the same bytes, and that each range slices the rendering it indexes.
    rendered_forms names the forms whose text read without blocks renders the version again,
    because its stored text holds an attribute that form takes off; every other form's text read
    without blocks answers each document's stored bytes. Both are fixed by the stored text, before
    any read."""
    assert_ = check if kind == "CHECK" else probe
    for read, answer in variant.items():
        assert_(f"{label}: {read} answers 200", answer[0] == 200, f"{answer[0]} {answer[1][:200]!r}")
    for read, answer in lf.items():
        assert_(f"{label} (line feeds alone): {read} answers 200", answer[0] == 200, f"{answer[0]} {answer[1][:200]!r}")
    for which, reads in (("", variant), (" (line feeds alone)", lf)):
        assert_(f"{label}{which}: the two version reads answer the same bytes",
                reads["version1"][0] == 200 and reads["version1"][1] == reads["version2"][1],
                f"{len(reads['version1'][1])} and {len(reads['version2'][1])} bytes")
    for read in ("version1", "text-asks-blocks", "text-kept-blocks"):
        a, b = body(variant[read]), body(lf[read])
        if a is None or b is None:
            assert_(f"{label}: {read} compares", False, "a read did not answer 200")
            continue
        assert_(f"{label}: {read} answers the same blocks, types, attributes, ranges and named ids",
                comparable(a.get("blocks")) == comparable(b.get("blocks")),
                f"{comparable(a.get('blocks'))} vs {comparable(b.get('blocks'))}")
        assert_(f"{label}: {read} answers the same rendering once each minted id is set aside",
                aside(a["markdown"]) == aside(b["markdown"]), repr(a["markdown"][:120]))
        for which, got in (("", a), (" (line feeds alone)", b)):
            ok, bad = cuts_ok(got["markdown"], got.get("blocks"))
            assert_(f"{label}{which}: {read} ranges slice its rendering at each block", ok, str(bad))
    a, b = body(variant["blocks"]), body(lf["blocks"])
    if a is None or b is None:
        assert_(f"{label}: blocks read at T compares", False, "a read did not answer 200")
    else:
        assert_(f"{label}: blocks read at T answers the same blocks, types, attributes, ranges and named ids",
                comparable(a) == comparable(b), f"{comparable(a)} vs {comparable(b)}")
        for which, blocks, version in (("", a, body(variant["version1"])), (" (line feeds alone)", b, body(lf["version1"]))):
            if version is None:
                assert_(f"{label}{which}: blocks read at T ranges compare", False, "the version read did not answer 200")
                continue
            ok, bad = cuts_ok(version["markdown"], blocks)
            assert_(f"{label}{which}: blocks read at T ranges slice the version's rendering at each block", ok, str(bad))
    for form in ("asks", "kept"):
        a, b = body(variant[f"text-{form}-plain"]), body(lf[f"text-{form}-plain"])
        if a is None or b is None:
            assert_(f"{label}: text-{form}-plain compares", False, "a read did not answer 200")
            continue
        if form in rendered_forms:
            assert_(f"{label}: text-{form}-plain is rendered again as its line-feed copy is",
                    a["markdown"] != vdoc["stored"] and b["markdown"] != ldoc["stored"]
                    and "\r" not in a["markdown"] and 'state="open"' not in a["markdown"] + b["markdown"]
                    and aside(a["markdown"]) == aside(b["markdown"]),
                    repr(a["markdown"][:120]))
        else:
            assert_(f"{label}: text-{form}-plain answers the stored bytes", a["markdown"] == vdoc["stored"],
                    repr(a["markdown"][:80]))
            assert_(f"{label} (line feeds alone): text-{form}-plain answers the stored bytes",
                    b["markdown"] == ldoc["stored"], repr(b["markdown"][:80]))
        assert_(f"{label}: text-{form}-plain answers the line-feed copy's asks",
                json.dumps(a.get("asks"), sort_keys=True) == json.dumps(b.get("asks"), sort_keys=True),
                f"{a.get('asks')} vs {b.get('asks')}")


def main():
    global COOKIE
    COOKIE = sign_in("alice")
    status, raw, _, _ = call("POST", "/api/v1/projects", {"key": "TCR", "name": "Carriage returns"})
    if status not in (200, 201):
        raise SystemExit(f"create project: {status} {raw[:300]!r}")
    status, raw, issue, _ = call("POST", "/api/v1/issues", {"project": "TCR", "title": "Carriage returns"})
    if status not in (200, 201):
        raise SystemExit(f"create issue: {status} {raw[:300]!r}")
    key = issue["key"]
    up = f"/api/v1/issues/{key}/artifacts"
    pairs = {
        # name: (variant stored, line-feed text, upload text)
        "crlf": (crlf(T1), T1, T1),
        "lonecr": (lone_cr(T2), T2, T2),
        "mixed": (mixed(T1), T1, T1),
        # An upload that holds an ask block opens its ask, which writes a version of its own; the
        # ask documents are uploaded without it, so the seeded version 1 stays the newest.
        "ask": (crlf(T3), T3, T1),
        "askstate": (crlf(T3S), T3S, T1),
        "bad": (crlf(BAD), BAD, T1),
    }
    docs = {}
    for name, (variant, lf, upload) in pairs.items():
        docs[name] = seed(up, f"{name}.md", upload, variant)
        docs[name + "-lf"] = seed(up, f"{name}-lf.md", upload, lf)
    docs["project-crlf"] = seed("/api/v1/projects/TCR/artifacts", "project-crlf.md", T1, crlf(T1))
    docs["project-crlf-lf"] = seed("/api/v1/projects/TCR/artifacts", "project-crlf-lf.md", T1, T1)
    before = {name: stored(doc["id"]) for name, doc in docs.items()}
    time.sleep(1.0)
    cut = sql("select to_char(now() at time zone 'utc', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")
    time.sleep(1.0)
    print(f"OBSERVED as_of T = {cut}", flush=True)

    answers = {}
    for name, doc in docs.items():
        answers[name] = read_all(doc, key, cut, project="TCR" if name.startswith("project-") else None)
        for read, answer in answers[name].items():
            print(f"OBSERVED {name} {read}: {answer[0]} {answer[1][:160]!r}", flush=True)

    # The CHECK assertions: the CR LF document against its line-feed copy, on the issue. The project
    # blocks read at T is a PROBE.
    compare_pair("CHECK", "crlf", answers["crlf"], answers["crlf-lf"], docs["crlf"], docs["crlf-lf"])
    a, b = answers["project-crlf"]["blocks"], answers["project-crlf-lf"]["blocks"]
    probe("project blocks read at T answers 200 for both documents", a[0] == 200 and b[0] == 200, f"{a[0]} {b[0]}")
    if a[0] == 200 and b[0] == 200:
        probe("project blocks read at T: the CR LF document answers its line-feed copy's blocks",
              comparable(a[2]) == comparable(b[2]), f"{comparable(a[2])} vs {comparable(b[2])}")

    # Probes beyond the CHECK pair: lone carriage returns, mixed endings, ask blocks. The askstate
    # pair's ask block holds `state`, which the asks form takes off, so that form's text read without
    # blocks renders the version again; the kept form keeps it, and answers the stored bytes.
    for name in ("lonecr", "mixed", "ask", "askstate"):
        compare_pair("PROBE", name, answers[name], answers[name + "-lf"], docs[name], docs[name + "-lf"],
                     rendered_forms=("asks",) if name == "askstate" else ())

    # The minted ids are named from the stored bytes, on the version read and on the blocks read.
    for name in ("crlf", "lonecr", "mixed"):
        assert_ = check if name == "crlf" else probe
        version, lf = body(answers[name]["version1"]), body(answers[name + "-lf"]["version1"])
        if version is None or lf is None:
            assert_(f"{name}: minted ids compare", False, "a version read did not answer 200")
            continue
        minted = {b["id"] for b in version.get("blocks") or [] if b.get("id") not in NAMED}
        lf_minted = {b["id"] for b in lf.get("blocks") or [] if b.get("id") not in NAMED}
        print(f"OBSERVED {name} minted ids {sorted(minted)}; line-feed copy {sorted(lf_minted)}", flush=True)
        assert_(f"{name}: each minted id is named from the stored bytes' SHA-256",
                bool(minted) and minted <= minted_names(docs[name]["stored"]), str(minted))
        assert_(f"{name}: no minted id is one named from the line-feed text",
                minted.isdisjoint(minted_names(docs[name + "-lf"]["stored"])), str(minted))
        assert_(f"{name}: the line-feed copy's minted ids are named from its own bytes",
                bool(lf_minted) and lf_minted <= minted_names(docs[name + "-lf"]["stored"]), str(lf_minted))
        blocks = body(answers[name]["blocks"])
        if blocks is not None:
            typed = {b["id"] for b in blocks if b.get("type") == "callout" and b.get("id") not in NAMED}
            probe(f"{name}: the blocks read at T names the unnamed callout as the version read does",
                  typed == minted, f"{typed} vs {minted}")

    # Wrong input: a typed block that is malformed with line feeds alone stays refused.
    for name in ("bad", "bad-lf"):
        for read in ("version1", "blocks", "text-asks-blocks", "text-kept-blocks"):
            status, raw, decoded, _ = answers[name][read]
            code = (decoded or {}).get("code") or ((decoded or {}).get("error") or {}).get("code")
            probe(f"{name}: {read} answers 409 DOC_SCHEMA", status == 409 and "DOC_SCHEMA" in raw.decode("utf-8", "replace"),
                  f"{status} {code} {raw[:160]!r}")
        status, raw, decoded, _ = answers[name]["text-asks-plain"]
        probe(f"{name}: text-asks-plain answers 200 with the stored bytes (no ask opener, no parse)",
              status == 200 and decoded["markdown"] == docs[name]["stored"], f"{status} {raw[:120]!r}")

    # The second and the concurrent read: eight reads at once answer one body.
    with ThreadPoolExecutor(8) as pool:
        bodies = list(pool.map(lambda _: call("GET", f"/api/v1/artifacts/{docs['crlf']['id']}/versions/1?blocks=true"), range(8)))
    for index, answer in enumerate(bodies, 1):
        answers["crlf"][f"concurrent{index}"] = answer
    probe("crlf: eight concurrent version reads answer 200 and one body",
          all(b[0] == 200 for b in bodies) and len({b[1] for b in bodies}) == 1 and bodies[0][1] == answers["crlf"]["version1"][1],
          f"{[b[0] for b in bodies]} {len({b[1] for b in bodies})} bodies")

    # The display tree beside the version read.
    answers["crlf"]["trees"] = call("GET", f"/api/v1/artifacts/{docs['crlf']['id']}/versions/1?blocks=true",
                                    headers={"Dispatch-Trees": "1"})
    status, raw, decoded, _ = answers["crlf"]["trees"]
    probe("crlf: version read with Dispatch-Trees answers 200 with a tree", status == 200 and bool((decoded or {}).get("markdown_tree")),
          f"{status} {raw[:160]!r}")

    # /api/v2's version read: the same bytes on each read, so the conditional-read layer answers 304.
    for name in ("crlf", "crlf-lf"):
        path = f"/api/v2/artifacts/{docs[name]['id']}/versions/1?include=blocks"
        first = answers[name]["v2"] = call("GET", path)
        second = answers[name]["v2-again"] = call("GET", path)
        tag = first[3].get("ETag") or first[3].get("Etag")
        print(f"OBSERVED v2 {name}: {first[0]} ETag {tag} {first[1][:160]!r}", flush=True)
        probe(f"{name}: v2 version read with blocks answers 200 with an ETag, the same on a second read",
              first[0] == 200 and bool(tag) and first[1] == second[1] and (second[3].get("ETag") or second[3].get("Etag")) == tag,
              f"{first[0]} {second[0]} {tag}")
        if tag:
            third = answers[name]["v2-if-none-match"] = call("GET", path, headers={"If-None-Match": tag})
            probe(f"{name}: v2 version read naming its ETag answers 304", third[0] == 304, str(third[0]))

    # No read writes a version of any seeded document.
    after = {name: stored(doc["id"]) for name, doc in docs.items()}
    for name in docs:
        assert_ = check if name in ("crlf", "crlf-lf") else probe
        assert_(f"{name}: the reads left its stored version as seeded and wrote no other version",
                after[name] == before[name], f"{before[name]!r} -> {after[name]!r}")

    with open(OUT_JSON, "w") as out:
        json.dump({"cut": cut, "key": key,
                   "docs": {name: {"id": d["id"], "slug": d["slug"], "stored": d["stored"]} for name, d in docs.items()},
                   "answers": {name: {read: {"status": a[0], "body": a[1].decode("utf-8", "replace")}
                                      for read, a in reads.items()} for name, reads in answers.items()}},
                  out, indent=1)
    for kind in ("CHECK", "PROBE"):
        passed, failed = RESULTS[kind]
        print(f"RESULT {kind} {'PASS' if not failed else 'FAIL'}: {len(passed)} passed, {len(failed)} failed", flush=True)
        for name in failed:
            print(f"RESULT {kind} failed: {name}", flush=True)
    if RESULTS["CHECK"][1]:
        return 1
    return 2 if RESULTS["PROBE"][1] else 0


if __name__ == "__main__":
    sys.exit(main())
PYTHON_PROBE_END
grep -E '^(CHECK|PROBE|RESULT)' "$OUT/route.log" > "$OUT/assertions.txt" || true
grep -E '^RESULT' "$OUT/assertions.txt" || true
cat "$OUT/statuses"
exit "$FAILED"
