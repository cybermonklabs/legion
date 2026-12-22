#!/usr/bin/env bash
# The live proof that a running Dispatch reads a stored text that starts with a byte order mark,
# U+FEFF, as the browser's Markdown parser does: one leading U+FEFF is dropped before the first line
# and a second one is text, every position the server answers points into the text as stored, and
# no read changes the stored bytes. It builds ./cmd/dispatch from this checkout, starts it with the
# browser suite's harness (packages/dispatch/e2e/harness-up.ts, as packages/dispatch/e2e/README.md
# says), and drives it over HTTP as people signed in through dev sign-in. A stored version under
# test is seeded by a direct write to the run's database, as a write made before the drop could
# leave it.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/leading-mark-reads.sh
#
# It builds and drives the checkout it is in. A checkout of another commit, or one a throwaway
# change was applied to, is how the run tests that commit or that change with the same assertions:
# a commit that does not hold this script gets a copy of it in its own scripts/e2e, and the run
# prints the git blob id of the file it runs, so a record can name the bytes that ran.
#
# Inputs, each refused when missing, naming it:
#   LEGION_TEST_PG_DSN      a loopback PostgreSQL with pgvector, as child-adoption.sh takes it; each
#                           part creates a database of its own there, and every one is dropped on
#                           any exit
#   LEADING_MARK_READS_EVIDENCE_DIR   default a fresh directory under TMPDIR; kept and printed: each
#                           part's assertions, each harness's log and the build logs
#
# It needs go, bun, python3, psql, git, od and openssl on PATH (the harness's run-server.sh runs
# openssl), and runs `bun install --frozen-lockfile` in the checkout. It starts no database, and
# needs no docker, tmux or root.
#
# Its four parts each start a stack of their own on a database of their own, print PASS or FAIL for
# every assertion and end with a RESULT line; the run fails when any part fails. Each part's server
# runs the version pass every 200 ms (DISPATCH_TEST_VERSION_PASS_INTERVAL), so a version older than
# its document's newest can be stored as a delta while the part reads it:
#
#   reads           a document whose stored version starts with U+FEFF, with a heading as its first
#                   line, a typed block and a checked task, and CR LF line endings after the mark,
#                   each beside a twin version without the mark. Its document, version, text and
#                   display reads answer 200; the heading and the task read as a heading and a
#                   checked task; each range a read answers beside a rendering slices that rendering
#                   at the block it names; each search snippet is a cut of the stored bytes, at the
#                   twin's place past the mark; and the stored bytes and the version count are the
#                   same after the reads as before them. A comment's block index keeps the mark in
#                   its first block, and a later block or a message's block that starts with a
#                   U+FEFF of its body keeps it as text in its reference target. A comment, and an
#                   edit of one, holding an ask block behind one mark is refused as it is without
#                   the mark, and behind two marks it is taken. `&#65279;x` is stored as `&#xFEFF;x`
#                   and read back as a paragraph that starts with U+FEFF, and a piece inserted at a
#                   document's start keeps its U+FEFF as content.
#   snippets        a search whose snippet starts at a U+FEFF that is content of a later paragraph
#                   keeps that U+FEFF in its text and its tree, and reads `_under_` as literal text.
#   first-lines     the Inbox (GET /api/v1/me/replies) reads a root comment's and a reply's first
#                   line: `\ufeff\nShip it` gives `Ship it`, and `\ufeff\ufeff\nShip it` gives a
#                   string that keeps both marks and a subject tree whose text is one U+FEFF.
#   decision-cuts   `convert-decisions` cuts a stored decisions version that starts with U+FEFF at
#                   the same place as the same version without it (pmdoc.RenderingOutline's
#                   LineStart, Start and ContainerEnd, through docs.decisionCuts). This part's
#                   server runs with its decisions step held (DISPATCH_TEST_HOLD_DECISIONS_STEP),
#                   so the conversion runs once, by hand.
#
# The negative controls are throwaway changes to the checkout, each run with the same command:
# the version read storing its rendering when that rendering differs from the stored bytes fails
# `reads` at the unchanged-bytes assertion; dropping the mark without moving the offsets past it
# (pmdoc's markdownOffsets.inMarkdown and offsetsBack in display_places.go) fails `reads` at a
# range or snippet assertion; reading a snippet's cut without pmdoc's pieceSpelled fails
# `snippets`; and setting the outline's mark offset to 0 in pmdoc.RenderingOutline fails
# `decision-cuts`. A checkout of a commit that does not drop the mark fails `first-lines` at its
# one-mark case.
#
# The work directory, under TMPDIR, holds the binaries, each part's exports and the Python modules,
# and is removed on any exit. No DISPATCH_*, ENVOY_*, NATS_*, DATABASE_URL, PGHOSTADDR, PGSERVICE or
# PGSERVICEFILE variable of the caller's shell reaches any process of the run.
set -euo pipefail
# require_loopback_dsn in scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard
# clears PGHOSTADDR, PGSERVICE and PGSERVICEFILE.
for variable in $(compgen -e); do
  case $variable in
    DISPATCH_* | ENVOY_* | NATS_* | DATABASE_URL | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
evidence=${LEADING_MARK_READS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-leading-mark-reads-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs"
# The work directory, made once the EXIT trap below can remove it.
work=
check=setup
# The harness of the part that runs, empty between parts.
lmr_harness=
# Each database the run created, so the cleanup drops these and names no other.
lmr_created=()
lmr_failed=()

lmr_note() { echo "   $*"; }
lmr_fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# lmr_stop_harness stops the harness of the part that runs, which stops its stack on SIGTERM
# (packages/dispatch/e2e/harness-up.ts), and waits for it.
lmr_stop_harness() {
  [ -n "$lmr_harness" ] || return 0
  kill -TERM "$lmr_harness" 2>/dev/null || true
  wait "$lmr_harness" 2>/dev/null || true
  lmr_harness=
}

# lmr_cleanup stops the harness that runs, drops every database the run created, removes the work
# directory, and prints the run's last line through lib/run-verdict.sh: PASS only for a run that
# reached run_end, the script's last statement. It ignores SIGHUP first, so a hangup does not cut
# it short.
lmr_cleanup() {
  local status=$? database
  trap '' HUP
  set +e
  lmr_stop_harness
  for database in "${lmr_created[@]}"; do
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null ||
      echo "could not drop database $database; drop it by hand" >&2
  done
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$status" \
    "leading mark reads e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "leading mark reads e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap lmr_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-leading-mark-reads.$$.XXXXXXXX")
# The connection string of the part that runs, which run_database_url_env writes with xtrace off.
# No line passes its value: lmr_start_harness reads it here after it turns xtrace off.
lmr_database_url=

# lmr_start_harness NAME SERVER starts the browser suite's harness for part NAME, in the
# background, with SERVER as its server binary and lmr_database_url as its database. The exports it
# prints hold the stack's DATABASE_URL with any password it carries, so their file is the run's
# alone (umask 077), and xtrace is off while the start line expands the URL.
lmr_start_harness() {
  local -
  local mask
  set +x
  mask=$(umask)
  umask 077
  DATABASE_URL=$lmr_database_url DISPATCH_E2E_SERVER_BIN=$2 DISPATCH_E2E_REAL_BROKER=0 \
    bun e2e/harness-up.ts >"$work/$1.exports" 2>"$evidence/logs/$1-harness.log" &
  lmr_harness=$!
  umask "$mask"
}

# lmr_part NAME SERVER MODULE runs one part: a database of its own, a stack on it whose server is
# the binary SERVER, and the module MODULE of the work directory against that stack, through
# run_part.py, which reads the stack's exports. It prints the part's lines, and adds NAME to
# lmr_failed when the module exits non-zero.
lmr_part() {
  local name=$1 server=$2 module=$3 database status=0 ended=''
  check=$name
  echo "== $name"
  database=legion_e2e_leading_mark_${name//-/_}_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
  run_database_url_env lmr_database_url LEGION_TEST_PG_DSN "$database" "the run creates and drops a database there" ||
    lmr_fail "$lmr_database_url"
  psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
    lmr_fail "could not create database $database on the server the DSN names"
  lmr_created+=("$database")
  lmr_start_harness "$name" "$server"
  for _ in $(seq 1 600); do
    grep -q 'DISPATCH_E2E_REUSE_SERVERS=1' "$work/$name.exports" 2>/dev/null && break
    kill -0 "$lmr_harness" 2>/dev/null || {
      ended=1
      break
    }
    sleep 1
  done
  if ! grep -q 'DISPATCH_E2E_REUSE_SERVERS=1' "$work/$name.exports" 2>/dev/null; then
    [ -z "$ended" ] || lmr_fail "the harness exited before it started a stack; see $evidence/logs/$name-harness.log"
    lmr_fail "the harness started no stack within 600s; see $evidence/logs/$name-harness.log"
  fi
  python3 "$work/py/run_part.py" "$work/$name.exports" "$work/py/$module" >"$evidence/$name.log" 2>&1 || status=$?
  grep -E '^(PASS|FAIL|OBSERVED|MATCHED|RESULT)' "$evidence/$name.log" || true
  lmr_stop_harness
  if [ "$status" -eq 0 ]; then
    lmr_note "$name passed"
  else
    lmr_note "$name failed (exit $status); see $evidence/$name.log"
    lmr_failed+=("$name")
  fi
}

# ---- inputs -------------------------------------------------------------------------------------
echo "== setup"
[ $# -eq 0 ] || lmr_fail "the script takes no arguments; its inputs are the variables its header names"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  lmr_fail "LEGION_TEST_PG_DSN is required: a loopback PostgreSQL with pgvector (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable) each part creates its own database in. This script starts no database."
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "the run creates and drops a database there" || lmr_fail "$db_host"
for tool in go bun python3 psql git od openssl; do
  command -v "$tool" >/dev/null || lmr_fail "$tool is required and is not on PATH"
done
lmr_note "checkout $root at $(git -C "$root" rev-parse HEAD 2>/dev/null || echo 'an unknown commit')"
lmr_note "the git blob id of the script that runs: $(git hash-object "$0")"
lmr_note "the database server's host: $db_host (the DSN is not printed)"

# The parts' Python modules. reads.py also holds the helpers the other three import, and
# run_part.py starts one of them against a stack.
mkdir -p "$work/py"
cat >"$work/py/run_part.py" <<'PY'
"""Runs one part's module against the stack whose exports harness-up.ts printed.

harness-up.ts prints one `export NAME=<value>` line for each of the stack's variables, each value
shell-quoted. This reads those lines with shlex rather than a shell, adds them to the environment,
and runs MODULE with the stack's address, so the stack's DATABASE_URL reaches MODULE through its
environment alone. Usage: run_part.py EXPORTS MODULE
"""
import os
import shlex
import sys


def main():
    exports, module = sys.argv[1], sys.argv[2]
    env = dict(os.environ)
    with open(exports, encoding="utf-8") as lines:
        for line in lines:
            words = shlex.split(line)
            if len(words) == 2 and words[0] == "export" and "=" in words[1]:
                name, _, value = words[1].partition("=")
                env[name] = value
    for name in ("DISPATCH_E2E_PORT", "DATABASE_URL"):
        if not env.get(name):
            print(f"FAIL the stack's exports name no {name}", flush=True)
            return 1
    os.chdir(os.path.dirname(module))
    os.execve(sys.executable, [sys.executable, module, f"http://127.0.0.1:{env['DISPATCH_E2E_PORT']}"], env)


if __name__ == "__main__":
    sys.exit(main())
PY
cat >"$work/py/reads.py" <<'PY'
#!/usr/bin/env python3
"""The reads of a stored text that starts with U+FEFF, through a running Dispatch.

A running Dispatch with a private database. Each stored version under test is seeded by a direct
write to that database, as a write before one leading U+FEFF was dropped could leave it, beside a
twin version that holds the same bytes without the leading U+FEFF. It also reads pieces cut from
inside a text whose first character is a U+FEFF of that text, which keep that U+FEFF as text.
Every assertion prints PASS or FAIL; the script exits 1 when any fails. The other parts import
this module for its helpers. Usage: DATABASE_URL=<the stack's database> reads.py BASE_URL
"""
import hashlib
import html
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

BASE, DATABASE_URL = sys.argv[1].rstrip("/"), os.environ["DATABASE_URL"]
MARK = "\ufeff"
FAILED = []
COOKIE = ""


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def sign_in(login):
    opener = urllib.request.build_opener(NoRedirect)
    try:
        opener.open(f"{BASE}/auth/_dev/signin?login={urllib.parse.quote(login)}", timeout=60)
    except urllib.error.HTTPError as error:
        for header in error.headers.get_all("Set-Cookie") or []:
            name, _, rest = header.partition("=")
            if name.strip() == "dsession":
                return "dsession=" + rest.split(";", 1)[0]
        raise SystemExit(f"dev sign-in answered {error.code} with no session cookie")
    raise SystemExit("dev sign-in did not redirect")


def check(name, ok, detail=""):
    print(("PASS " if ok else "FAIL ") + name + (f" :: {detail}" if detail else ""), flush=True)
    if not ok:
        FAILED.append(name)
    return ok


def observe(name, detail):
    print(f"OBSERVED {name} :: {detail}", flush=True)


def call(method, path, body=None, trees=False):
    headers = {"Cookie": COOKIE, "Origin": BASE}
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if trees:
        headers["Dispatch-Trees"] = "1"
    request = urllib.request.Request(BASE + path, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(request, timeout=120) as response:
            raw = response.read()
            return response.status, (json.loads(raw) if raw else None)
    except urllib.error.HTTPError as error:
        raw = error.read()
        try:
            return error.code, json.loads(raw)
        except ValueError:
            return error.code, raw.decode("utf-8", "replace")


def sql(statement, *args):
    """Runs statement through psql on the part's database. A failure names the statement's first
    words and psql's stderr, never the command, whose arguments hold the connection string."""
    command = ["psql", DATABASE_URL, "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1"]
    for index, arg in enumerate(args, 1):
        command += ["-v", f"v{index}={arg}"]
    run = subprocess.run(command, input=statement, capture_output=True, text=True, check=False)
    if run.returncode != 0:
        raise SystemExit(f"psql exited {run.returncode} on '{' '.join(statement.split()[:4])} ...': {run.stderr.strip()[:500]}")
    return run.stdout.rstrip("\n")


def stored_state(artifact):
    """Each version of artifact as number:bytes:SHA-256 of its text, a delta row's read through
    artifact_version_text, which the server's version pass may write while the part runs."""
    return sql("select string_agg(v.number || ':' || octet_length(v.text) || ':' || "
               "encode(sha256(convert_to(v.text, 'UTF8')), 'hex'), ',' order by v.number) "
               "from (select number, case when markdown is not null then markdown "
               "else artifact_version_text(artifact_id, number) end as text "
               "from artifact_versions where artifact_id = :'v1') v", artifact)


def seed(artifact, markdown):
    sql("update artifact_versions set markdown = :'v1', document_token = null, renderer_version = null, "
        "head_version = null, doc_update_row = null where artifact_id = :'v2' and number = 1", markdown, artifact)
    state = stored_state(artifact)
    check(f"seed of {artifact[:8]} stored byte for byte",
          state == f"1:{len(markdown.encode())}:{hashlib.sha256(markdown.encode()).hexdigest()}", state)
    return state


def upload(key, name, content):
    status, made = call("POST", f"/api/v1/issues/{key}/artifacts", {"name": name, "content": content})
    if not check(f"upload {name}", status == 201, f"{status} {str(made)[:300]}"):
        raise SystemExit(1)
    return made["artifact"]


def walk(node):
    yield node
    for child in node.get("content") or []:
        yield from walk(child)


def text_of(node):
    return "".join(n.get("text", "") for n in walk(node) if n.get("type") == "text")


def has_heading(tree, words):
    return any(n.get("type") == "heading" and text_of(n) == words for n in walk(tree))


def has_checked_task(tree, words):
    return any(n.get("type") == "list_item" and (n.get("attrs") or {}).get("checked") is True
               and text_of(n) == words for n in walk(tree))


def without_ids(node):
    if isinstance(node, dict):
        return {k: without_ids(v) for k, v in node.items() if k not in ("id", "blockId", "block_id")}
    if isinstance(node, list):
        return [without_ids(v) for v in node]
    return node


def no_mark(tree):
    """tree is a drawn tree, and no text of it holds U+FEFF."""
    return bool((tree or {}).get("content")) and not any(MARK in (n.get("text") or "") for n in walk(tree))


def u16(text, start, stop):
    return text.encode("utf-16-le")[2 * start:2 * stop].decode("utf-16-le")


def snippet_of(results, artifact):
    hits = [r for r in results if r.get("kind") == "document" and r.get("id") == artifact]
    if len(hits) != 1:
        return None
    return html.unescape(re.sub(r"</?mark>", "", hits[0].get("snippet") or ""))


def comment_blocks(comment_id):
    answer, status = {}, 0
    for _ in range(120):
        status, answer = call("GET", f"/api/v1/comments/{comment_id}/blocks")
        if status != 200 or (isinstance(answer, dict) and answer.get("indexed")):
            break
        time.sleep(1)
    return status, answer


def at_path(value, path):
    for part in path.split("."):
        if isinstance(value, list):
            index = int(part)
            value = value[index] if index < len(value) else None
        elif isinstance(value, dict):
            value = value.get(part)
        else:
            return None
    return value


def one_paragraph(tree, text):
    content = (tree or {}).get("content") or []
    return len(content) == 1 and content[0].get("type") == "paragraph" and text_of(content[0]) == text


def runs(node):
    """The text runs of node with their marks, ids left out: what a reader draws of a paragraph."""
    return [(n.get("text"), json.dumps(without_ids(n.get("marks") or []), sort_keys=True))
            for n in walk(node or {}) if n.get("type") == "text"]


def same_paragraph(tree, block):
    """tree draws one paragraph whose runs are block's, a paragraph of the whole body's tree."""
    content = (tree or {}).get("content") or []
    return len(content) == 1 and content[0].get("type") == "paragraph" and runs(content[0]) == runs(block)


def tree_read(path, field, attempts=30):
    """A read whose tree a block index fills after the write: read it until the field is there."""
    status, answer = 0, None
    for _ in range(attempts):
        status, answer = call("GET", path, trees=True)
        if status == 200 and at_path(answer, field) is not None:
            break
        time.sleep(1)
    return status, answer, at_path(answer, field)


def main():
    global COOKIE
    COOKIE = sign_in("alice")
    status, made = call("POST", "/api/v1/projects", {"key": "TSTB", "name": "Leading marks"})
    if not check("create project", status in (200, 201), f"{status} {made}"):
        return 1
    status, issue = call("POST", "/api/v1/issues", {"project": "TSTB", "title": "Leading marks"})
    if not check("create issue", status in (200, 201), f"{status} {issue}"):
        return 1
    key = issue["key"]

    want_callout_lf = (':::callout{#c1 kind="note" title="T"}\n'
                       "Oscar papa quebec romeo sierra tango uniform victor whiskey xray yankee zephyrinz gauge holds.\n:::")
    live = ("# Opening heading\n\n"
            "Alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november.\n\n"
            ':::callout{#c1 kind="note" title="T"}\n'
            "Oscar papa quebec romeo sierra tango uniform victor whiskey xray yankee zephyrine gauge holds.\n"
            ":::\n\n"
            "- [x] Finished task\n")
    seeded = MARK + live.replace("\n", "\r\n")
    twin = live.replace("\n", "\r\n")
    doc = upload(key, "seeded.md", live)["id"]
    doc_twin = upload(key, "twin.md", live.replace("zephyrine", "zephyrinx"))["id"]
    fence_live = "```\n" + "".join(f"line {n} of the fenced listing words\n" for n in range(1, 31)) + \
        "the quillback stands here\n" + "".join(f"tail {n} words\n" for n in range(1, 11)) + "```\n\nAfter the fence.\n"
    fence_seeded = MARK + fence_live.replace("\n", "\r\n")
    fence_twin = fence_live.replace("\n", "\r\n")
    fdoc = upload(key, "fence-seeded.md", fence_live)["id"]
    fdoc_twin = upload(key, "fence-twin.md", fence_live.replace("quillback", "quillbacx"))["id"]
    seeded_lf = MARK + live.replace("zephyrine", "zephyrinz")
    ldoc = upload(key, "lf-seeded.md", live.replace("zephyrine", "zephyrinz"))["id"]
    time.sleep(1.5)
    seeds = {
        doc: seeded,
        doc_twin: twin.replace("zephyrine", "zephyrinx"),
        fdoc: fence_seeded,
        fdoc_twin: fence_twin.replace("quillback", "quillbacx"),
        ldoc: seeded_lf,
    }
    before = {artifact: seed(artifact, markdown) for artifact, markdown in seeds.items()}
    counts = {}
    for artifact in before:
        status, answer = call("GET", f"/api/v1/artifacts/{artifact}")
        check(f"document read of {artifact[:8]} answers 200", status == 200, str(status))
        counts[artifact] = len((answer or {}).get("versions") or [])
        status, answer = call("GET", f"/api/v1/artifacts/{artifact}/versions/1", trees=True)
        check(f"version read of {artifact[:8]} answers 200 with the stored bytes",
              status == 200 and (answer or {}).get("markdown") == seeds[artifact], f"{status} {str(answer)[:160]}")
        tree = (answer or {}).get("markdown_tree") or {}
        if seeds[artifact].startswith(MARK):
            check(f"version display read of {artifact[:8]} keeps no dropped mark", no_mark(tree), json.dumps(tree)[:200])

    status, lblocks = call("GET", f"/api/v1/artifacts/{ldoc}/versions/1?blocks=true", trees=True)
    check("version blocks read of the mark-and-line-feed version answers 200", status == 200, f"{status} {str(lblocks)[:300]}")
    if status == 200:
        lr = (lblocks or {}).get("markdown") or ""
        typed = [b for b in (lblocks or {}).get("blocks") or [] if b.get("id") == "c1"]
        check("version blocks read names the typed block c1", len(typed) == 1, str((lblocks or {}).get("blocks"))[:300])
        for block in typed:
            check("version blocks read: c1's range slices the rendering it answers at the callout",
                  lr[block["from"]:block["to"]].rstrip("\n") == want_callout_lf, repr(lr[block["from"]:block["to"]][:120]))
        check("version blocks read: the rendering it answers holds no mark", MARK not in lr, repr(lr[:12]))

    status, text = call("GET", f"/api/v1/artifacts/{doc}/text?blocks=true", trees=True)
    check("text read answers 200", status == 200, f"{status} {str(text)[:200]}")
    tree = (text or {}).get("markdown_tree") or {}
    rendering = (text or {}).get("markdown") or ""
    check("text read: the first line reads as a heading", has_heading(tree, "Opening heading"), json.dumps(tree)[:300])
    check("text read: the task reads as a checked task", has_checked_task(tree, "Finished task"))
    check("text read: the rendering holds no mark", MARK not in rendering, repr(rendering[:20]))
    want_cuts = {
        "heading": "# Opening heading",
        "callout": ':::callout{#c1 kind="note" title="T"}\nOscar papa quebec romeo sierra tango uniform victor whiskey xray yankee zephyrine gauge holds.\n:::',
        "bullet_list": "- [x] Finished task",
    }
    seen = set()
    for block in (text or {}).get("blocks") or []:
        cut = rendering[block["from"]:block["to"]].rstrip("\n")
        kind = block.get("type")
        if kind in want_cuts:
            seen.add(kind)
            check(f"text read: the {kind} range slices the rendering at its block", cut == want_cuts[kind], repr(cut[:90]))
    check("text read: blocks name the heading, the callout and the list", seen == set(want_cuts),
          str([b.get("type") for b in (text or {}).get("blocks") or []]))

    status, version = call("GET", f"/api/v1/artifacts/{doc}/versions/1", trees=True)
    vtree = (version or {}).get("markdown_tree") or {}
    check("version display read: the first line reads as a heading", has_heading(vtree, "Opening heading"), json.dumps(vtree)[:300])
    check("version display read: the task reads as a checked task", has_checked_task(vtree, "Finished task"))
    status_twin, vtwin = call("GET", f"/api/v1/artifacts/{doc_twin}/versions/1", trees=True)
    check("version display read equals the twin's, but for the twin's one changed word",
          json.dumps(without_ids(vtree)) == json.dumps(without_ids((vtwin or {}).get("markdown_tree") or {})).replace("zephyrinx", "zephyrine"),
          f"twin {status_twin}")

    status_b, vblocks = call("GET", f"/api/v1/artifacts/{doc}/versions/1?blocks=true", trees=True)
    status_bt, vblocks_twin = call("GET", f"/api/v1/artifacts/{doc_twin}/versions/1?blocks=true", trees=True)
    observe("version blocks read of the seeded CR LF version", f"{status_b} {str(vblocks)[:200]}")
    observe("version blocks read of the twin CR LF version (no mark)", f"{status_bt} {str(vblocks_twin)[:200]}")
    check("version blocks read answers the twin's status and code: the mark changes nothing",
          status_b == status_bt and (vblocks or {}).get("code") == (vblocks_twin or {}).get("code"),
          f"{status_b} {(vblocks or {}).get('code')} vs {status_bt} {(vblocks_twin or {}).get('code')}")
    if status_b == status_bt == 200:
        shape = lambda answer: [(b.get("type"), b.get("from"), b.get("to")) for b in (answer or {}).get("blocks") or []]
        check("version blocks read names the twin's blocks at the twin's ranges", shape(vblocks) == shape(vblocks_twin),
              f"{shape(vblocks)[:6]} vs {shape(vblocks_twin)[:6]}")

    status, found = call("GET", "/api/v1/search?q=zephyrine", trees=True)
    status_t, found_twin = call("GET", "/api/v1/search?q=zephyrinx", trees=True)
    check("search answers 200", status == 200 and status_t == 200, f"{status} {status_t}")
    snip = snippet_of((found or {}).get("results") or [], doc)
    snip_twin = snippet_of((found_twin or {}).get("results") or [], doc_twin)
    observe("snippet of the seeded document", repr(snip))
    observe("snippet of the twin", repr(snip_twin))
    if check("search finds the seeded document and its twin", snip is not None and snip_twin is not None):
        check("the seeded snippet is a cut of the stored bytes", snip in seeded, repr(snip))
        check("the seeded snippet is the twin's, cut at the same bytes past the mark",
              snip.replace("zephyrine", "zephyrinx") in (snip_twin, MARK + snip_twin), f"{snip!r} vs {snip_twin!r}")
    status, ffound = call("GET", "/api/v1/search?q=quillback", trees=True)
    status_t, ffound_twin = call("GET", "/api/v1/search?q=quillbacx", trees=True)
    fsnip = snippet_of((ffound or {}).get("results") or [], fdoc)
    fsnip_twin = snippet_of((ffound_twin or {}).get("results") or [], fdoc_twin)
    observe("snippet of the fenced seeded document", repr(fsnip))
    observe("snippet of the fenced twin", repr(fsnip_twin))
    if check("search finds the fenced document and its twin", fsnip is not None and fsnip_twin is not None,
             f"{status} {status_t}"):
        check("the fenced snippet is the twin's, cut at the same bytes past the mark",
              fsnip.replace("quillback", "quillbacx") == fsnip_twin, f"{fsnip!r} vs {fsnip_twin!r}")
        check("the fenced snippet starts with the fence line the source opens behind the mark",
              fsnip.startswith("```\r\n"), repr(fsnip[:12]))

    # Force the headline window into a later paragraph whose initial U+FEFF is
    # content. Dense matches make that paragraph, rather than its introduction,
    # the window PostgreSQL selects.
    for name, opening in (("plain", ""), ("literal", "_under_ ")):
        needle = "aardwolf" if name == "plain" else "bushbuck"
        piece = MARK + opening + " ".join([needle] * 30)
        source = " ".join(["Introduction words before the match."] * 20) + "\n\n" + piece + "\n\nTail."
        artifact = upload(key, f"snippet-{name}.md", source)["id"]
        time.sleep(1)
        status, found = call("GET", "/api/v1/search?" + urllib.parse.urlencode({"q": needle}), trees=True)
        hits = [hit for hit in (found or {}).get("results", []) if hit.get("id") == artifact]
        check(f"content snippet {name}: search finds its document", status == 200 and len(hits) == 1,
              f"{status} {str(found)[:300]}")
        if not hits:
            continue
        snippet = html.unescape(re.sub(r"</?mark>", "", hits[0].get("snippet") or ""))
        tree = hits[0].get("snippet_tree") or {}
        observe(f"content snippet {name}: returned text and tree", f"{snippet!r} {json.dumps(tree)[:400]}")
        check(f"content snippet {name}: selected window keeps the paragraph's U+FEFF", MARK in snippet, repr(snippet))
        check(f"content snippet {name}: displayed text keeps the paragraph's U+FEFF", MARK in text_of(tree), json.dumps(tree)[:400])
        if opening:
            check(f"content snippet {name}: underscores remain literal text",
                  "_under_" in text_of(tree) and not any(
                      mark.get("type") in ("emphasis", "strong") for node in walk(tree) for mark in node.get("marks", [])
                  ), json.dumps(tree)[:400])

    def post_comment(body, extra=None):
        payload = {"body": body}
        payload.update(extra or {})
        status, made = call("POST", f"/api/v1/issues/{key}/comments", payload)
        made = made.get("comment", made) if isinstance(made, dict) else {}
        return status, made

    def blocks_of(body):
        status, made = post_comment(body)
        if not check(f"comment {body[:14]!r} stored", status == 201, f"{status} {str(made)[:200]}"):
            return None, []
        status, read = call("GET", f"/api/v1/comments/{made.get('id')}", trees=True)
        shown = read.get("comment", read) if isinstance(read, dict) else {}
        status, answer = comment_blocks(made.get("id"))
        check(f"comment {body[:14]!r} blocks read answers 200, indexed",
              status == 200 and answer.get("indexed") is True, f"{status} {str(answer)[:200]}")
        return shown, answer.get("blocks") or []

    # The block index of a comment keeps the cut it had before the drop: the body's own mark is the
    # first character of block 0, which starts at unit 0, and each block cuts the stored body at its
    # own range. The whole body's display read still drops the mark.
    for body in (MARK + "# Note heading\r\n\r\nSome plain words.\r\n\r\n- [x] Done note\r\n",
                 MARK + "# Tight heading\nTight words.\n- [x] Tight task\n> quoted\n"):
        shown, items = blocks_of(body)
        if shown is None:
            continue
        stored_body = shown.get("body") or ""
        check(f"comment {body[:14]!r} stored with its mark", stored_body.startswith(MARK), repr(stored_body[:8]))
        tree = shown.get("body_tree") or {}
        check(f"comment {body[:14]!r} display read draws its heading and checked task",
              any(n.get("type") == "heading" for n in walk(tree)) and any(
                  n.get("type") == "list_item" and (n.get("attrs") or {}).get("checked") is True for n in walk(tree)),
              json.dumps(tree)[:300])
        check(f"comment {body[:14]!r} block 0 starts at unit 0 and its text starts with the mark (main's cut)",
              bool(items) and items[0]["from"] == 0 and items[0]["text"].startswith(MARK),
              f"{[(b['type'], b['from'], b['to'], b['text'][:14]) for b in items]}")
        for block in items:
            cut = u16(stored_body, block["from"], block["to"])
            check(f"comment {body[:14]!r} {block.get('type')} [{block['from']}, {block['to']}) cuts its own text from the stored body",
                  cut.rstrip("\r\n") == block["text"].rstrip("\r\n"), f"{cut!r} vs {block['text']!r}")

    # Pieces: a later block of a body that starts with a U+FEFF of the body keeps it in every read
    # of that block alone.
    piece_heading, piece_flank = MARK + "# Not a heading quokka", MARK + "_under_ words quokka"
    body = "Intro words.\r\n\r\n" + piece_heading + "\r\n\r\n" + piece_flank + "\r\n"
    shown, items = blocks_of(body)
    if shown is not None:
        stored_body = shown.get("body") or ""
        btree = shown.get("body_tree") or {}
        content = btree.get("content") or []
        check("piece body: its display read draws three paragraphs, the later two starting with U+FEFF",
              [n.get("type") for n in content] == ["paragraph"] * 3 and text_of(content[1]) == piece_heading
              and text_of(content[2]) == piece_flank, json.dumps(btree)[:400])
        observe("piece body: the runs of its third paragraph", runs(content[2]) if len(content) > 2 else None)
        body_blocks = {"b2": content[1] if len(content) > 1 else {}, "b3": content[2] if len(content) > 2 else {}}
        check("piece body: the blocks route answers three paragraphs",
              [b.get("type") for b in items] == ["paragraph"] * 3, str([b.get("type") for b in items]))
        cuts = [u16(stored_body, b["from"], b["to"]) for b in items]
        check("piece body: the later blocks cut their pieces with the U+FEFF they start with",
              cuts[1:] == [piece_heading, piece_flank], repr(cuts))
        comment_id = shown.get("id")
        for block_id, piece in (("b2", piece_heading), ("b3", piece_flank)):
            ref = f"dispatch://{key}/comment/{comment_id}#b-{block_id}"
            status, answer, ttree = tree_read("/api/v1/reference-targets?" + urllib.parse.urlencode({"ref": ref}), "targets.0.text_tree")
            check(f"piece body: the reference target of {block_id} draws the body's paragraph, U+FEFF first",
                  status == 200 and one_paragraph(ttree, piece) and same_paragraph(ttree, body_blocks[block_id]),
                  f"{status} {json.dumps(ttree)[:300]}")
            status, answer, ntree = tree_read("/api/v1/references?" + urllib.parse.urlencode({"to": ref}), "node.text_tree")
            check(f"piece body: the reference graph's text of {block_id} draws the body's paragraph, U+FEFF first",
                  status == 200 and one_paragraph(ntree, piece) and same_paragraph(ntree, body_blocks[block_id]),
                  f"{status} {json.dumps(ntree)[:300]}")
        status, reply = post_comment("On the marked words.", {"reply_to": comment_id, "reply_to_block": "b2",
                                                              "quote": MARK + "# Not a"})
        check("piece body: a reply quoting the later block from its U+FEFF on is stored", status == 201,
              f"{status} {str(reply)[:300]}")
        if status == 201:
            status, read = call("GET", f"/api/v1/comments/{reply.get('id')}", trees=True)
            rtree = at_path(read, "comment.reply_block.text_tree")
            check("piece body: the reply's quoted block draws one paragraph of its piece",
                  status == 200 and one_paragraph(rtree, piece_heading), f"{status} {json.dumps(rtree)[:300]}")

    status, message = call("POST", f"/api/v1/issues/{key}/messages", {"body": "Message intro.\n\n" + piece_heading + "\n"})
    observe("message with a later block that starts with U+FEFF", f"{status} {str(message)[:200]}")
    message = message.get("message", message) if isinstance(message, dict) else {}
    if check("piece message: stored", status == 201 and bool(message.get("id")), f"{status} {str(message)[:200]}"):
        ref = f"dispatch://{key}/message/{message['id']}#b-b2"
        status, answer, mtree = tree_read("/api/v1/reference-targets?" + urllib.parse.urlencode({"ref": ref}), "targets.0.text_tree")
        check("piece message: the reference target of b2 draws one paragraph of its piece",
              status == 200 and one_paragraph(mtree, piece_heading), f"{status} {json.dumps(mtree)[:300]}")

    # A document's later block and a typed block's content that start with a U+FEFF of the document.
    pdoc = upload(key, "pieces.md", "Doc intro words.\n\n&#65279;# Not a heading in the doc\n\n"
                  ':::callout{#c9 kind="note" title="T"}\n&#65279;Callout marked words.\n:::\n')
    status, version = call("GET", f"/api/v1/artifacts/{pdoc['id']}/versions/1")
    pmarkdown = (version or {}).get("markdown") or ""
    check("piece document: stored with the later U+FEFFs as themselves",
          pmarkdown == 'Doc intro words.\n\n\ufeff# Not a heading in the doc\n\n:::callout{#c9 kind="note" title="T"}\n\ufeffCallout marked words.\n:::\n',
          repr(pmarkdown))
    status, dblocks = call("GET", f"/api/v1/artifacts/{pdoc['id']}/blocks")
    blocks_list = (dblocks or {}).get("blocks") if isinstance(dblocks, dict) else dblocks
    observe("piece document blocks", f"{status} {str(blocks_list)[:300]}")
    marked_paragraphs = [
        b for b in blocks_list or []
        if isinstance(b, dict) and b.get("type") == "paragraph"
        and pmarkdown.encode()[b["from"]:b["to"]].decode().startswith(MARK + "#")
    ]
    if check("piece document: its blocks identify the marked paragraph and callout",
             len(marked_paragraphs) == 1 and any(b.get("id") == "c9" for b in blocks_list or []),
             str(blocks_list)[:300]):
        for block_id, want_text in ((marked_paragraphs[0].get("id"), MARK + "# Not a heading in the doc"), ("c9", None)):
            ref = f"dispatch://{key}/artifact/{pdoc['slug']}#b-{block_id}"
            status, answer, dtree = tree_read("/api/v1/reference-targets?" + urllib.parse.urlencode({"ref": ref}), "targets.0.text_tree")
            if want_text is None:
                ok = status == 200 and any(n.get("type") == "paragraph" and text_of(n) == MARK + "Callout marked words."
                                           for n in walk(dtree or {}))
            else:
                ok = status == 200 and one_paragraph(dtree, want_text)
            check(f"piece document: the reference target of block {block_id} keeps the U+FEFF it starts with",
                  ok, f"{status} {json.dumps(dtree)[:300]}")

    # An ask's question is a whole text: its leading mark is dropped in every read of it.
    status, ask = call("POST", f"/api/v1/issues/{key}/asks", {"question": MARK + "Which one ships?",
                                                              "options": [{"label": "Yes"}, {"label": "No"}]})
    observe("ask whose question starts with U+FEFF", f"{status} {str(ask)[:200]}")
    ask = ask.get("ask", ask) if isinstance(ask, dict) else {}
    if check("whole ask question: the ask opens", status == 201 and bool(ask.get("id")), f"{status} {str(ask)[:200]}"):
        ref = f"dispatch://{key}/ask/{ask['id']}#b-b1"
        status, answer, atree = tree_read("/api/v1/reference-targets?" + urllib.parse.urlencode({"ref": ref}), "targets.0.text_tree")
        check("whole ask question: the reference target of its question drops the leading mark",
              status == 200 and one_paragraph(atree, "Which one ships?"), f"{status} {json.dumps(atree)[:300]}")

    for artifact, state in before.items():
        status, answer = call("GET", f"/api/v1/artifacts/{artifact}")
        check(f"version count of {artifact[:8]} unchanged by the reads",
              len((answer or {}).get("versions") or []) == counts[artifact], f"{counts[artifact]} -> {len((answer or {}).get('versions') or [])}")
        after = stored_state(artifact)
        check(f"stored bytes of {artifact[:8]} unchanged by the reads", after == state, f"{state} -> {after}")

    ask_block = ':::ask{urgency="med"}\nWhich queue should carry the retries?\n\n- Kafka: durable\n- Redis: simple\n:::\n'
    status0, plain = post_comment(ask_block)
    status1, one = post_comment(MARK + ask_block)
    status2, two = post_comment(MARK + MARK + ask_block)
    check("comment: an ask block alone is refused", status0 == 400, f"{status0} {str(plain)[:200]}")
    check("comment: an ask block behind one mark is refused as it is without the mark",
          status1 == status0 and one.get("code") == plain.get("code"), f"{status1} {str(one)[:200]}")
    check("comment: an ask block behind two marks is stored", status2 == 201, f"{status2} {str(two)[:200]}")
    status, base_comment = post_comment("Plain words to edit.")
    if check("comment edit: the comment to edit is stored", status == 201 and bool(base_comment.get("id")),
             f"{status} {str(base_comment)[:200]}"):
        cid = base_comment["id"]
        status0, plain = call("PATCH", f"/api/v1/comments/{cid}", {"body": ask_block})
        status1, one = call("PATCH", f"/api/v1/comments/{cid}", {"body": MARK + ask_block})
        status2, two = call("PATCH", f"/api/v1/comments/{cid}", {"body": MARK + MARK + ask_block})
        check("comment edit: an ask block alone is refused", status0 == 400, f"{status0} {str(plain)[:200]}")
        check("comment edit: an ask block behind one mark is refused as it is without the mark",
              status1 == status0 and isinstance(one, dict) and isinstance(plain, dict) and one.get("code") == plain.get("code"),
              f"{status1} {str(one)[:200]}")
        check("comment edit: an ask block behind two marks is taken", status2 in (200, 201), f"{status2} {str(two)[:200]}")

    for name, content, stored_start, paragraph in (
            ("dec.md", "&#65279;x", "&#xFEFF;x", MARK + "x"),
            ("mark-dec.md", MARK + "&#65279;y", "&#xFEFF;y", MARK + "y"),
            ("two-marks.md", MARK + MARK + "z", "&#xFEFF;z", MARK + "z")):
        artifact = upload(key, name, content)["id"]
        status, version = call("GET", f"/api/v1/artifacts/{artifact}/versions/1", trees=True)
        markdown = (version or {}).get("markdown") or ""
        check(f"{name}: stored as {stored_start!r} and a line feed", markdown == stored_start + "\n", repr(markdown))
        paragraphs = [n for n in walk((version or {}).get("markdown_tree") or {}) if n.get("type") == "paragraph"]
        check(f"{name}: read back as a paragraph whose text is {paragraph!r}",
              len(paragraphs) == 1 and text_of(paragraphs[0]) == paragraph, json.dumps((version or {}).get("markdown_tree"))[:200])

    artifact = upload(key, "insert.md", "Second paragraph.")["id"]
    status, edited = call("POST", f"/api/v1/artifacts/{artifact}/edits",
                          {"ops": [{"op": "insert", "before": "start", "markdown": MARK + "First words."}]})
    check("insert of a piece starting with U+FEFF at the start answers 200", status == 200, f"{status} {str(edited)[:300]}")
    status, text = call("GET", f"/api/v1/artifacts/{artifact}/text", trees=True)
    markdown = (text or {}).get("markdown") or ""
    check("the inserted piece keeps its U+FEFF as content, written as the reference at the start",
          markdown == "&#xFEFF;First words.\n\nSecond paragraph.\n", repr(markdown))

    print(f"RESULT {'FAIL' if FAILED else 'PASS'}: {len(FAILED)} failed: {FAILED}")
    return 1 if FAILED else 0


if __name__ == "__main__":
    sys.exit(main())
PY
cat >"$work/py/snippets.py" <<'PY'
#!/usr/bin/env python3
"""Drive content-U+FEFF snippet cuts through the running Dispatch search endpoint."""
import json
import re
import time
import urllib.parse
import reads as r

r.COOKIE = r.sign_in("alice")
status, project = r.call("POST", "/api/v1/projects", {"key": "SNIP", "name": "Snippet cuts"})
if not r.check("create snippet project", status == 201, str(project)):
    raise SystemExit(1)
status, issue = r.call("POST", "/api/v1/issues", {"project": "SNIP", "title": "Content mark snippets"})
if not r.check("create snippet issue", status == 201, str(issue)):
    raise SystemExit(1)
key = issue["key"]
for name, piece in (
    ("plain", "\ufeff" + " ".join(["quokka"] * 30)),
    ("literal", "\ufeff_under_ " + " ".join(["quokka"] * 30)),
):
    # More than SearchSnippetWords whitespace-delimited words, but no PostgreSQL
    # word token before the marked paragraph. Its first selected token is later
    # in the source, so the snippet must retain a content mark, not drop a BOM.
    source = "!!! " * 40 + "\n\n" + piece + "\n\n"
    artifact = r.upload(key, f"{name}.md", source)["id"]
    time.sleep(1)
    r.seed(artifact, source)
    query = "under | quokka" if name == "literal" else "quokka"
    status, answer = r.call("GET", "/api/v1/search?" + urllib.parse.urlencode({"q": query}), trees=True)
    hits = [hit for hit in (answer or {}).get("results", []) if hit.get("id") == artifact]
    if not r.check(f"{name}: search returns the document", status == 200 and len(hits) == 1, f"{status} {str(answer)[:300]}"):
        continue
    snippet = r.html.unescape(re.sub(r"</?mark>", "", hits[0].get("snippet") or ""))
    tree = hits[0].get("snippet_tree") or {}
    r.observe(f"{name}: snippet and tree", f"{snippet!r} {json.dumps(tree)}")
    r.check(f"{name}: the selected snippet starts at the content mark",
            snippet.lstrip("\n").startswith(r.MARK), repr(snippet))
    r.check(f"{name}: the display tree preserves the content mark", r.MARK in r.text_of(tree), json.dumps(tree))
    r.check(f"{name}: the selected text remains a paragraph",
            len(tree.get("content") or []) == 1 and tree["content"][0].get("type") == "paragraph", json.dumps(tree))
    if name == "literal":
        r.check("literal: underscores remain literal text", r.text_of(tree).startswith(r.MARK + "_under_ "), json.dumps(tree))
        r.check("literal: the cut introduces no emphasis", not any(
            mark.get("type") in ("emphasis", "strong")
            for node in r.walk(tree) for mark in node.get("marks", [])
        ), json.dumps(tree))
print(f"RESULT {'FAIL' if r.FAILED else 'PASS'}: {len(r.FAILED)} failed: {r.FAILED}")
raise SystemExit(1 if r.FAILED else 0)
PY
cat >"$work/py/first_lines.py" <<'PY'
#!/usr/bin/env python3
"""The first line a person reads of a whole text that starts with U+FEFF.

A first line cut from a whole text is chosen after one leading U+FEFF is dropped. The line's
string is a cut of the given text, so a line at the text's first byte keeps the mark in its string,
and the line's tree, read as a whole text, drops that one mark and keeps a second as text. The
Inbox (GET /api/v1/me/replies) shows both cuts of a thread: the root comment's first line as the
row's subject, with its tree, and the reply's first line. alice posts a root comment, bob replies
to it, and alice reads her Inbox. Usage: DATABASE_URL=<the stack's database> first_lines.py BASE_URL
"""
import json
import sys
import time

import reads as r
MARK = "\ufeff"
CASES = [
    # (name, root body, reply body, the subject and reply first-line strings, the subject tree's text)
    ("one mark", MARK + "\nShip it", MARK + "\nShip it now", ("Ship it", "Ship it now"), "Ship it"),
    ("two marks", MARK + MARK + "\nShip it", MARK + MARK + "\nShip it now", (MARK + MARK, MARK + MARK), MARK),
    ("no mark", "\nShip it", "\nShip it now", ("Ship it", "Ship it now"), "Ship it"),
]


def main():
    alice = r.sign_in("alice")
    bob = r.sign_in("bob")
    r.COOKIE = alice
    status, made = r.call("POST", "/api/v1/projects", {"key": "FLN", "name": "First lines", "default_assignee": "alice"})
    if not r.check("create project", status in (200, 201), str(made)[:300]):
        return 1
    status, issue = r.call("POST", "/api/v1/issues", {"project": "FLN", "title": "First lines of marked texts"})
    if not r.check("create issue", status in (200, 201) and isinstance(issue, dict) and bool(issue.get("key")),
                   f"{status} {str(issue)[:300]}"):
        return 1
    key = issue["key"]
    threads = {}
    for name, root, reply, want, tree_text in CASES:
        r.COOKIE = alice
        status, made = r.call("POST", f"/api/v1/issues/{key}/comments", {"body": root})
        made = made.get("comment", made) if isinstance(made, dict) else {}
        r.check(f"{name}: root comment stored", status == 201 and made.get("body") == root, f"{status} {str(made)[:200]}")
        r.COOKIE = bob
        status, answer = r.call("POST", f"/api/v1/issues/{key}/comments", {"body": reply, "reply_to": made.get("id")})
        answer = answer.get("comment", answer) if isinstance(answer, dict) else {}
        r.check(f"{name}: bob's reply stored", status == 201 and answer.get("body") == reply, f"{status} {str(answer)[:200]}")
        threads[made.get("id")] = (name, want, tree_text)
    r.COOKIE = alice
    rows = []
    for _ in range(30):
        status, inbox = r.call("GET", "/api/v1/me/replies", trees=True)
        rows = [row for row in (inbox or {}).get("rows") or [] if (row.get("issue") or {}).get("key") == key]
        if len(rows) >= len(CASES):
            break
        time.sleep(1)
    r.observe("inbox rows", json.dumps([{k: row.get(k) for k in ("thread_id", "ref", "subject", "subject_tree")}
                                        | {"reply": (row.get("reply") or {}).get("first_line")} for row in rows], ensure_ascii=True)[:3000])
    for root_id, (name, want, tree_text) in threads.items():
        row = next((row for row in rows if root_id and root_id in (row.get("ref") or "") + (row.get("thread_id") or "")), None)
        got = (row or {}).get("subject"), ((row or {}).get("reply") or {}).get("first_line")
        r.check(f"{name}: the Inbox row's subject and reply first line read {want!r}", got == want, f"{got!r}")
        tree = (row or {}).get("subject_tree") or {}
        paragraphs = [node for node in r.walk(tree) if node.get("type") == "paragraph"] if isinstance(tree, dict) else []
        r.check(f"{name}: the subject tree is one paragraph whose text is {tree_text!r}",
                len(paragraphs) == 1 and r.text_of(paragraphs[0]) == tree_text and r.text_of(tree) == tree_text,
                json.dumps(tree, ensure_ascii=True)[:400])
    print(f"RESULT {'FAIL' if r.FAILED else 'PASS'}: {len(r.FAILED)} failed: {r.FAILED}", flush=True)
    return 1 if r.FAILED else 0


if __name__ == "__main__":
    sys.exit(main())
PY
cat >"$work/py/decision_cuts.py" <<'PY'
#!/usr/bin/env python3
"""RenderingOutline's positions (LineStart, Start, ContainerEnd) through their one production
caller, docs.decisionCuts, for a stored version that starts with U+FEFF.

decisionCuts runs in `convert-decisions` when a Keep holds the sum of a section as another
renderer version spelled it (issueRestore.keptAcrossRenderers): it cuts that stored version into
decisions by the outline's positions and compares the cut's sum with the Keep's. Each issue here
has a decisions document whose live text spells a loose list one way and whose stored version
spells it another way, under an older renderer stamp, with a Keep summing the stored spelling's
section. A quoted `##` heading closes the section, so the cut reads all three positions. The
server's own step is held (DISPATCH_TEST_HOLD_DECISIONS_STEP, set by the launch wrapper), and the
conversion runs by hand. Six issues. Four are asserted: the stored text with and without a leading
U+FEFF, each with the two candidate ends of the cut (the quote's end without and with the final line
feed); the candidate that matches without the mark must match with it too. Two more seed the same
text, with and without the mark, stamped with this build's own renderer, which the conversion's
historical comparison skips: their seeding is asserted like the others', and what the conversion
does with them is recorded, not asserted, so a reader can compare it with another build's.
Usage: DATABASE_URL=<the stack's database> DCUT_BIN=<the raw server binary> decision_cuts.py BASE_URL
"""
import base64
import hashlib
import json
import os
import subprocess
import sys
import time

import reads as r


MARK = "\ufeff"
LOOSE = "- first\n\n- second\n\n- third\n"
RESPELLED = "- first\n- second\n\n- third\n"
HEADING = "The corpus lists three sources"
CONTENT = "## " + HEADING + "\n\n" + LOOSE + "\n> ## Quote closes the cut\n>\n> End of the quote.\n"


def text_sum(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def wait_for(name, probe, attempts=180):
    value = None
    for _ in range(attempts):
        value = probe()
        if value:
            return value
        time.sleep(1)
    r.check(name, False, repr(value))
    return None


def seed_issue(project, label, marked, cut, current=False):
    status, issue = r.call("POST", "/api/v1/issues", {"project": project, "title": f"Keep across renderers {label}",
                                                    "spec": "# Spec\n\nThe spec words.\n"})
    if not r.check(f"{label}: issue created", status == 201, str(issue)[:300]):
        return None
    key = issue["key"]
    doc = r.upload(key, "outline-probe.md", CONTENT)["id"]
    spec = r.sql("select id from artifacts where issue_key = :'v1' and kind = 'doc' and is_primary", key)
    heading = wait_for(f"{label}: one heading block indexed", lambda: (lambda rows: rows[0] if len(rows) == 1 else None)(
        r.sql("select block_id from document_blocks where artifact_id = :'v1'::uuid and type = 'heading' "
              "and excerpt like :'v2'", doc, f"%{HEADING}%").split()))
    wait_for(f"{label}: both documents indexed and settled", lambda: r.sql(
        "select (select count(*) from document_block_versions where artifact_id in (:'v1'::uuid, :'v2'::uuid) "
        "and version is not null) = 2 and not exists (select from doc_settlements_pending "
        "where artifact_id in (:'v1'::uuid, :'v2'::uuid))", doc, spec) == "t")
    number, renderer = r.sql("select number || ' ' || coalesce(renderer_version::text, '') from artifact_versions "
                             "where artifact_id = :'v1'::uuid order by number desc limit 1", doc).split(" ")
    original = base64.b64decode(r.sql(
        "select translate(encode(convert_to(case when markdown is not null then markdown "
        "else artifact_version_text(artifact_id, number) end, 'UTF8'), 'base64'), E'\\n', '') from artifact_versions "
        "where artifact_id = :'v1'::uuid and number = :'v2'::integer", doc, number)).decode("utf-8")
    shape = (original.startswith("## " + HEADING + "\n") and original.count(LOOSE) == 1 and original.endswith("\n")
             and not original.endswith("\n\n"))
    if not r.check(f"{label}: stored rendering has the expected shape", shape, repr(original)):
        return None
    old_body = original.replace(LOOSE, RESPELLED, 1)
    kept = old_body[:-1] if cut == "no-final-lf" else old_body
    keep_sha = text_sum(kept)
    r.check(f"{label}: the Keep's sum differs from the live section's", keep_sha != text_sum(original[:-1]) and
            keep_sha != text_sum(original), keep_sha)
    stored = (MARK if marked else "") + old_body
    # current: the stored version is stamped with this build's own renderer, so the conversion's
    # historical comparison (renderer_version is distinct from this build's) skips it.
    old_renderer = (renderer or "8") if current else (str(int(renderer) - 1) if renderer else "7")
    r.sql("begin;"
          "update artifact_versions set markdown = :'v1', renderer_version = :'v2'::integer, document_token = null, "
          "head_version = null, doc_update_row = null where artifact_id = :'v3'::uuid and number = :'v4'::integer;"
          "insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by) "
          "values (:'v3'::uuid, :'v5', :'v6', :'v4'::integer, 'alice');"
          "update artifacts set role = 'decisions' where id = :'v3'::uuid;"
          "commit;", stored, old_renderer, doc, number, heading, keep_sha)
    state = r.sql("select octet_length(case when markdown is not null then markdown "
                  "else artifact_version_text(artifact_id, number) end) || ':' || coalesce(renderer_version::text, 'null') "
                  "from artifact_versions where artifact_id = :'v1'::uuid and number = :'v2'::integer", doc, number)
    r.observe(f"{label}: seeded", f"issue {key}, document {doc}, version {number} (bytes:renderer {state}, live renderer "
              f"{renderer or 'null'}), heading {heading}, keep {keep_sha[:12]}, starts with U+FEFF {stored.startswith(MARK)}")
    return {"label": label, "key": key, "spec": spec, "marked": marked, "cut": cut}


def main():
    r.COOKIE = r.sign_in("alice")
    status, made = r.call("POST", "/api/v1/projects", {"key": "DCUT", "name": "Outline cut marks", "default_assignee": "alice"})
    if not r.check("create project", status in (200, 201), str(made)[:300]):
        return 1
    issues = [i for i in (seed_issue("DCUT", f"{'marked' if m else 'plain'}/{c}", m, c)
                          for m in (False, True) for c in ("no-final-lf", "final-lf")) if i]
    # The same seeds stamped with this build's own renderer, which the conversion's historical
    # comparison skips: recorded, not asserted, so a reader can compare them with another build's.
    issues += [i for i in (seed_issue("DCUT", f"{'marked' if m else 'plain'}-current/no-final-lf", m, "no-final-lf", True)
                           for m in (False, True)) if i]
    run = subprocess.run([os.environ["DCUT_BIN"], "convert-decisions", "--project", "DCUT"], capture_output=True, text=True,
                         env={**os.environ, "DATABASE_URL": r.DATABASE_URL}, timeout=600)
    r.observe("convert-decisions", f"exit {run.returncode}; stdout {run.stdout.strip()[:1500]!r}; stderr {run.stderr.strip()[-800:]!r}")
    r.check("convert-decisions exits 0", run.returncode == 0, str(run.returncode))
    matched = {}
    for issue in issues:
        keeps = r.sql("select coalesce(string_agg(length(text_sha256) || ':' || kept_by, ','), '') from decision_keeps "
                      "where artifact_id = :'v1'::uuid", issue["spec"])
        status, answer = r.call("GET", f"/api/v1/issues/{issue['key']}/decisions")
        entries = (answer or {}).get("entries") or []
        entry = entries[0] if len(entries) == 1 else {}
        # writeFacts writes the converted decision's sum where the Keep matched and '' where it did not.
        matched[issue["label"]] = keeps.startswith("64:")
        r.observe(f"{issue['label']}: after the conversion", f"spec keeps {keeps!r}; decisions {status} "
                  f"{json.dumps({k: entry.get(k) for k in ('kept', 'waiting_review', 'kept_text_sum', 'text_sha256')})}")
    print("MATCHED " + json.dumps(matched), flush=True)
    plain = [c for c in ("no-final-lf", "final-lf") if matched.get(f"plain/{c}")]
    if r.check("exactly one candidate cut matches the Keep without the mark (the setup reaches decisionCuts)", len(plain) == 1,
               json.dumps(matched)):
        cut = plain[0]
        r.check(f"with a stored version that starts with U+FEFF, the same cut ({cut}) matches the Keep: decisionCuts "
                f"reads the outline's positions three bytes on", matched.get(f"marked/{cut}") is True, json.dumps(matched))
    print(f"RESULT {'FAIL' if r.FAILED else 'PASS'}: {len(r.FAILED)} failed: {r.FAILED}", flush=True)
    return 1 if r.FAILED else 0


if __name__ == "__main__":
    sys.exit(main())
PY

# ---- builds -------------------------------------------------------------------------------------
check=builds
echo "== builds"
(cd "$root" && bun install --frozen-lockfile >"$evidence/logs/bun-install.log" 2>&1) ||
  lmr_fail "bun install failed; see $evidence/logs/bun-install.log"
(cd "$root/packages/envoy" && go build -tags testhooks -o "$work/dispatch" ./cmd/dispatch >"$evidence/logs/build-go.log" 2>&1) ||
  lmr_fail "Dispatch did not build; see $evidence/logs/build-go.log"
# Every part's server runs the version pass every 200 ms, so the older versions the reads meet can
# be deltas, and the decisions part's server also holds its own decisions step, so the conversion runs
# once, by hand. The harness's run-server.sh unsets every inherited DISPATCH_* setting, so each is
# set by a launch wrapper after that sweep.
printf '#!/bin/sh\nexport DISPATCH_TEST_VERSION_PASS_INTERVAL=200ms\nexec "%s" "$@"\n' "$work/dispatch" >"$work/dispatch-passing"
printf '#!/bin/sh\nexport DISPATCH_TEST_HOLD_DECISIONS_STEP=1\nexec "%s" "$@"\n' "$work/dispatch-passing" >"$work/dispatch-held"
chmod +x "$work/dispatch-passing" "$work/dispatch-held"

# ---- parts --------------------------------------------------------------------------------------
# The harness runs from packages/dispatch, as packages/dispatch/e2e/README.md starts it.
cd "$root/packages/dispatch"
lmr_part reads "$work/dispatch-passing" reads.py
lmr_part snippets "$work/dispatch-passing" snippets.py
lmr_part first-lines "$work/dispatch-passing" first_lines.py
export DCUT_BIN=$work/dispatch
lmr_part decision-cuts "$work/dispatch-held" decision_cuts.py
check=verdict
[ "${#lmr_failed[@]}" -eq 0 ] || lmr_fail "parts failed: ${lmr_failed[*]}"
run_end
