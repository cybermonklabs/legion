#!/usr/bin/env bash
# Measures what the decisions arm of the ask repeat check (internal/dispatch/api
# ask_repeat_decisions.go) costs one ask on one project's real decisions.md documents, without
# writing anything to the Dispatch server it reads (dispatch://INFRA-7188, plan Step 4).
#
#   DISPATCH_URL=<server> DISPATCH_TOKEN_FILE=<token file> \
#     LEGION_TEST_PG_DSN=<the pod's own Postgres> \
#     bash packages/envoy/scripts/ask-repeat-scan-cost.sh INFRA
#
# It reads, with GET requests alone, one at a time, the latest stored version of each decisions.md
# of the project the token may read, found as the Decisions view finds it (the document at the
# slug decisions-md, else the one document of the issue named decisions.md). Before any of an
# issue's or a document's text is read, its node is read through GET /api/v1/references?to=, which
# applies the item rule, and a hidden one is never read. Each block of a visible document's latest
# version is then checked before the version is loaded, as the replay's export (plan Step 5) checks
# one: its id as the block index's record of that version establishes it (GET
# /api/v1/artifacts/{id}/text?as_of=<the version's time>&blocks=true), each distinct id read once
# through GET /api/v1/references?to=<document>#b-<block>@v<n>, which answers 404 `no block` for a
# block the item rule hides and a 404 of its own, `has no record of its blocks`, for a version the
# block index never recorded. Where the latest version has no record, the id is read at another
# version that holds it (GET /api/v1/artifacts/{id}/versions/{n}?blocks=true names the typed blocks
# a version holds) and that the index recorded, newest first; an id no recorded version holds is
# unverified. A block is withheld where its id is hidden or unverified, or where no id is
# established for it and its text is the text of no block whose established id is visible, in that
# version, in another version or in the live document. A version from which nothing is withheld is
# loaded as stored, its bytes checked against the version read's sha256; one from which something
# is withheld is loaded as the text route renders it with each withheld block cut out, and a
# withheld heading cut out with every block under it to the next heading of its level or higher, as
# the view's walk cuts a section. A latest version the text route will not read (no parser of this
# build reads it) is withheld whole and counted by the code the route refused it with.
#
# Every file it reads goes under $TMPDIR, mode 600 (umask 077), and is removed on exit. Nothing is
# committed, and nothing is sent anywhere but the scratch server below.
#
# It then builds envoy-dispatch from this checkout (or runs --binary), starts it on a fresh
# database of LEGION_TEST_PG_DSN's server (the pod's own Postgres, which must be on loopback; the
# database is dropped on exit), makes a scratch project there with one issue for each document and
# one for the questions, and inserts each loaded version with psql as that issue's decisions.md:
# an artifacts row and an artifact_versions row holding the markdown as loaded, with no upload
# parser (which refuses some renderings Dispatch stored), so the triggers build its
# document_search row. It compares the loaded documents' count and the sha256 of each markdown
# with what it read, and stops on any difference. An agent session then asks --questions questions
# (50) drawn from the documents' `## ` headings with --seed (7188), each the heading and a
# question mark. It requires one timed near_copy_checks row per question, then prints their p50,
# p95 and largest read_ms and how many checks were not made. A check past the 2 s bound is not
# made, as R3 says.
#
# stdout gets counts, bytes, sums and times only, never a document's text.
#
# Its Go build reads the caller's environment; in an issue pod run it with GOCACHE=$TMPDIR/go-build
# GOGC=20 GOMAXPROCS=2 and nothing else compiling, or pass a built --binary.
set -euo pipefail

usage() {
  printf 'usage: DISPATCH_URL=<server> DISPATCH_TOKEN_FILE=<file> LEGION_TEST_PG_DSN=<loopback Postgres> %s PROJECT [--questions N] [--seed N] [--binary <envoy-dispatch>]\n' "$0" >&2
  exit 2
}

project=""
questions=50
seed=7188
binary=""
while (($# > 0)); do
  case "$1" in
    --questions) questions="${2:?}"; shift 2 ;;
    --seed) seed="${2:?}"; shift 2 ;;
    --binary) binary="${2:?}"; shift 2 ;;
    -h | --help | -*) usage ;;
    *)
      [[ -z "$project" ]] || usage
      project="$1"
      shift
      ;;
  esac
done
[[ -n "$project" ]] || usage
[[ "$questions" =~ ^[1-9][0-9]*$ && "$seed" =~ ^[0-9]+$ ]] || usage
readonly project questions seed
: "${LEGION_TEST_PG_DSN:?LEGION_TEST_PG_DSN must name the Postgres of this pod; the run creates and drops a database there}"
for tool in psql python3 sha256sum; do
  command -v "$tool" >/dev/null || { printf '%s is required\n' "$tool" >&2; exit 1; }
done
if [[ -z "$binary" ]]; then
  command -v go >/dev/null || { printf 'go is required, or name a built envoy-dispatch with --binary\n' >&2; exit 1; }
fi
# psql reads these beside the DSN, and the loopback guard reads the DSN alone
# (scripts/e2e/lib/loopback-dsn.sh, require_loopback_dsn).
unset PGHOSTADDR PGSERVICE PGSERVICEFILE

scripts_dir="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "${scripts_dir}/../../.." && pwd)"
readonly scripts_dir root
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-export.sh
. "${scripts_dir}/lib/dispatch-export.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-blocks.sh
. "${scripts_dir}/lib/dispatch-blocks.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/loopback-dsn.sh
. "${root}/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
. "${root}/scripts/e2e/lib/port-file.sh"

# dispatch_export_open checks DISPATCH_URL, DISPATCH_TOKEN_FILE, curl and jq, sets umask 077, base
# and workdir (under TMPDIR), and writes the token header curl reads; get and uri come from the
# same file. Its EXIT trap is replaced by cleanup below, which removes workdir too. The node and
# block checks and the cut of a version (node_visible, blocks_document, read_version_text,
# cut_version and the Python half they run, blocks) are lib/dispatch-blocks.sh's, which the
# replay's export (ask-repeat-replay.sh) cuts every version with.
dispatch_export_open ask-repeat-scan-cost
readonly base workdir

database="ask_repeat_scan_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
readonly database
database_created=""
server_pid=""
cleanup() {
  local status=$?
  set +e
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null && wait "$server_pid" 2>/dev/null
  fi
  if [[ -n "$database_created" ]]; then
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null ||
      printf 'could not drop database %s; drop it by hand\n' "$database" >&2
  fi
  rm -rf "$workdir"
  exit "$status"
}
trap cleanup EXIT
fail() {
  printf 'ask-repeat-scan-cost: %s\n' "$*" >&2
  exit 1
}

database_url=""
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "the scan creates and drops a database there" ||
  fail "$database_url"

# The helper that draws the questions: N of the files' `## ` headings, `## Replaced` left out,
# drawn with SEED, one per line.
cat >"$workdir/headings.py" <<'PY'
import random, sys

found = []
for path in sys.argv[3:]:
    with open(path, encoding="utf-8") as f:
        for line in f:
            if line.startswith("## ") and line[3:].strip() and line[3:].strip() != "Replaced":
                found.append(line[3:].strip())
random.Random(int(sys.argv[1])).shuffle(found)
for heading in found[: int(sys.argv[2])]:
    print(heading)
PY

mkdir "$workdir/docs"
list_issue_keys "$project" "$workdir/keys"
hidden_issues=0
hidden_documents=0
: >"$workdir/refused"
withheld_hidden=0
withheld_unverified=0
withheld_unestablished=0
cut_versions=0
: >"$workdir/loaded.tsv"
while read -r key; do
  if ! node_visible "dispatch://$key"; then
    hidden_issues=$((hidden_issues + 1))
    continue
  fi
  get "/issues/$(uri "$key")" >"$workdir/issue.json"
  # The decisions document as the Decisions view finds it (issueDecisionsDocument): the slug its
  # role names, else the one document of the issue whose filename it is; its latest version that
  # holds markdown, the one document_search indexes, and every other such version, newest first.
  # The text route reads a version at the later of its time and the document's: a document's row
  # can be written a few microseconds after its first version, and at a cut before the row the
  # document does not exist yet.
  jq -c "$times"'[.artifacts[]?] as $all
    | ([$all[] | select(.slug == "decisions-md")]
       + (if any($all[]; .slug == "decisions-md") then []
          else [$all[] | select(.kind == "doc" and .name == "decisions.md")] | if length == 1 then . else [] end end))
    | first // empty
    | (.created_at | t) as $made
    | {id, slug, versions: ([.versions[]? | select(.mime == null)
                             | {number, at: ([$made, (.created_at | t)] | max)}] | sort_by(-.number))}
    | select(.versions | length > 0)' \
    "$workdir/issue.json" >"$workdir/document.json"
  [[ -s "$workdir/document.json" ]] || continue
  id="$(jq -r .id "$workdir/document.json")"
  slug="$(jq -r .slug "$workdir/document.json")"
  number="$(jq -r '.versions[0].number' "$workdir/document.json")"
  at="$(jq -r '.versions[0].at' "$workdir/document.json")"
  jq -r '.versions[1:][] | "\(.number)\t\(.at)"' "$workdir/document.json" >"$workdir/others.tsv"
  ref="dispatch://$key/artifact/$slug"
  if ! node_visible "$ref"; then
    hidden_documents=$((hidden_documents + 1))
    continue
  fi
  # The version's blocks, each with the id the block index's record of that version establishes.
  # A version the route will not read is withheld whole, and counted by the code it answered.
  blocks_document
  if ! read_version_text; then
    printf '%s\n' "$refused_code" >>"$workdir/refused"
    continue
  fi
  cut_version "$workdir/docs/$id.md"
  withheld_hidden=$((withheld_hidden + cut_hidden))
  withheld_unverified=$((withheld_unverified + cut_unverified))
  withheld_unestablished=$((withheld_unestablished + cut_none))
  [[ "$cut_how" == stored ]] || cut_versions=$((cut_versions + 1))
  sum="$(blocks sha256 "$workdir/docs/$id.md")"
  printf '%s\t%s\t%s\n' "$id" "$sum" "$(wc -c <"$workdir/docs/$id.md")" >>"$workdir/loaded.tsv"
done <"$workdir/keys"

documents="$(wc -l <"$workdir/loaded.tsv")"
printf 'project: %s\n' "$project"
printf 'issues read: %d (hidden: %d)\n' "$(wc -l <"$workdir/keys")" "$hidden_issues"
printf 'decisions documents loaded: %d (hidden: %d)\n' "$documents" "$hidden_documents"
printf 'latest versions the text route refused: %d%s\n' "$(wc -l <"$workdir/refused")" \
  "$(sort "$workdir/refused" | uniq -c | awk '{ code = $2; for (i = 3; i <= NF; i++) code = code " " $i
    list = list sep code " x" $1; sep = ", " } END { if (list != "") print " (" list ")" }')"
printf 'bytes loaded: %d\n' "$(awk -F'\t' '{ bytes += $3 } END { print bytes + 0 }' "$workdir/loaded.tsv")"
printf 'versions loaded with blocks cut: %d (blocks withheld: hidden %d, unverified %d, no established id %d)\n' \
  "$cut_versions" "$withheld_hidden" "$withheld_unverified" "$withheld_unestablished"
((documents > 0)) || fail "project $project holds no decisions.md this token may read"

# ---- the scratch server --------------------------------------------------------------------------
if [[ -z "$binary" ]]; then
  binary="$workdir/envoy-dispatch"
  (cd "${scripts_dir}/.." && go build -o "$binary" ./cmd/dispatch) || fail "envoy-dispatch did not build"
fi
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
  fail "could not create database $database on LEGION_TEST_PG_DSN's server"
database_created=1
# The scratch server's agent token, in a header file as the read's own token is, so it is on no
# command line.
printf 'Authorization: Bearer %s\n' "$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')" >"$workdir/scratch-auth"
mkdir "$workdir/home"
# The server inherits nothing of this shell but PATH: DISPATCH_URL and DISPATCH_TOKEN_FILE name the
# server read above, which it must never reach. held-port.py opens 127.0.0.1:0 and hands the socket
# over as DISPATCH_LISTEN_FD, so the port the kernel chose stays held until the server serves on
# it; it then runs as the server, so $! is the server's PID. xtrace is off while the line that
# holds the database URL, which carries the DSN's password, is expanded.
case $- in *x*) traced=1 ;; *) traced=0 ;; esac
set +x
env -i PATH="$PATH" HOME="$workdir/home" \
  DATABASE_URL="$database_url" \
  DISPATCH_AGENT_TOKEN="$(sed 's/^Authorization: Bearer //' "$workdir/scratch-auth")" \
  DISPATCH_IDENTITY=header:X-Dispatch-User \
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
  DISPATCH_NATS_DISABLED=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 \
  python3 "${root}/scripts/e2e/lib/held-port.py" exec --port-file "$workdir/port" \
  --fd-env DISPATCH_LISTEN_FD \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
  -- "$binary" >"$workdir/server.log" 2>&1 &
server_pid=$!
((traced == 0)) || set -x
port=""
waited=0
read_port_file "$workdir/port" "$server_pid" port || waited=$?
case $waited in
  0) ;;
  1) fail "the scratch server exited before its port was held; its log is $(tail -n 20 "$workdir/server.log")" ;;
  *) fail "no port was held for the scratch server within ${port_file_seconds} seconds" ;;
esac
readonly scratch="http://127.0.0.1:${port}"
# The held socket queues a request until the server serves it, so each poll is bounded.
for _ in $(seq 1 300); do
  curl -fsS --max-time 2 "${scratch}/healthz" >/dev/null 2>&1 && break
  kill -0 "$server_pid" 2>/dev/null || fail "the scratch server exited; its log ends: $(tail -n 20 "$workdir/server.log")"
  sleep 1
done
curl -fsS "${scratch}/healthz" >/dev/null || fail "the scratch server did not serve"

# post PATH BODY [person]: POST to the scratch server as the person `scan` (the trusted identity
# header) or as the agent session ses_scan_cost (the shared agent token and the body's actor);
# prints the status and leaves the body in $workdir/answer.
post() {
  local as=(-H 'X-Dispatch-User: scan')
  [[ "${3:-}" == person ]] || as=(-H "@$workdir/scratch-auth")
  curl -sS --max-time 60 -o "$workdir/answer" -w '%{http_code}' "${as[@]}" \
    -H 'Content-Type: application/json' --data-binary "$2" "${scratch}/api/v1$1"
}
readonly scratch_project=SCAN
[[ "$(post /projects '{"key":"SCAN","name":"Ask repeat scan cost"}' person)" == 201 ]] ||
  fail "the scratch project was not created: $(cat "$workdir/answer")"
issue() {
  [[ "$(post /issues "$(jq -nc --arg title "$1" '{project: "SCAN", title: $title, force: true}')" person)" == 201 ]] ||
    fail "a scratch issue was not created: $(cat "$workdir/answer")"
  jq -r .key "$workdir/answer"
}
asker="$(issue 'Questions of the scan')"
readonly asker

# Each loaded version as its issue's decisions.md, inserted as stored: the markdown goes through
# base64 in a file psql reads, so no byte of it is changed or put on a command line. psql_env
# (scripts/e2e/lib/loopback-dsn.sh) reads the connection string from the variable it is named.
index=0
while IFS=$'\t' read -r id _ _; do
  index=$((index + 1))
  key="$(issue "Decisions $index")"
  {
    printf 'with document as (\n'
    printf "  insert into artifacts (issue_key, project_key, slug, name, kind, created_by)\n"
    printf "  values ('%s', '%s', 'decisions-md', 'decisions.md', 'doc', '{\"kind\":\"user\",\"id\":\"scan\"}')\n" "$key" "$scratch_project"
    printf '  returning id\n)\n'
    printf 'insert into artifact_versions (artifact_id, number, markdown, authors)\n'
    printf "select id, 1, convert_from(decode('%s', 'base64'), 'UTF8'), '[{\"kind\":\"user\",\"id\":\"scan\"}]' from document;\n" \
      "$(base64 -w0 "$workdir/docs/$id.md")"
  } >"$workdir/load.sql"
  psql_env database_url -X -q -v ON_ERROR_STOP=1 -f "$workdir/load.sql" >/dev/null ||
    fail "version of document $index was not loaded"
done <"$workdir/loaded.tsv"

# What the scratch database holds is what was read: the same count, and the same sha256 of each
# markdown.
psql_env database_url -X -q -A -t -v ON_ERROR_STOP=1 -c "
  select encode(sha256(convert_to(v.markdown, 'UTF8')), 'hex')
    from artifacts a join artifact_versions v on v.artifact_id = a.id
   where a.project_key = '$scratch_project' and a.name = 'decisions.md'" >"$workdir/held.unsorted" ||
  fail "the loaded versions could not be read back"
sort "$workdir/held.unsorted" >"$workdir/held.sums"
cut -f2 "$workdir/loaded.tsv" | sort >"$workdir/read.sums"
cmp -s "$workdir/held.sums" "$workdir/read.sums" ||
  fail "the scratch database holds $(wc -l <"$workdir/held.sums") versions whose sums differ from the $(wc -l <"$workdir/read.sums") read"
printf 'loaded and compared: %d versions, each sha256 as read\n' "$(wc -l <"$workdir/held.sums")"

# ---- the questions -------------------------------------------------------------------------------
docs=()
while IFS=$'\t' read -r id _ _; do docs+=("$workdir/docs/$id.md"); done <"$workdir/loaded.tsv"
python3 "$workdir/headings.py" "$seed" "$questions" "${docs[@]}" >"$workdir/questions"
asked="$(wc -l <"$workdir/questions")"
((asked > 0)) || fail "the loaded documents hold no \`## \` heading to ask"
refused=0
created=0
while IFS= read -r heading; do
  status="$(post "/issues/$asker/asks" "$(jq -nc --arg q "$heading?" \
    '{question: $q, actor: {kind: "session", id: "ses_scan_cost"}}')")"
  case $status in
    409) refused=$((refused + 1)) ;;
    201) created=$((created + 1)) ;;
    *) fail "an ask answered $status: $(jq -r '.code // .error // .' "$workdir/answer" 2>/dev/null)" ;;
  esac
done <"$workdir/questions"

: >"$workdir/checks.jsonl"
after=""
while :; do
  curl -fsS --max-time 60 -H 'X-Dispatch-User: scan' \
    "${scratch}/api/v1/near-copy-checks?project=${scratch_project}&limit=1000${after}" >"$workdir/checks.json" ||
    fail "the near-copy checks could not be read${after:+ ($after)}"
  jq -c '.checks[] | select(.kind == "ask" and .actor_id == "ses_scan_cost")' \
    "$workdir/checks.json" >>"$workdir/checks.jsonl"
  cursor="$(jq -r '.next_after // empty' "$workdir/checks.json")"
  [[ -n "$cursor" ]] || break
  after="&after=$(uri "$cursor")"
done
printf 'questions asked: %d (seed %d; refused %d, created %d)\n' "$asked" "$seed" "$refused" "$created"
jq -ers --argjson asked "$asked" '
  . as $rows
  | ($rows | map(.read_ms | numbers) | sort) as $ms
  | if ($rows | length) != $asked or ($ms | length) != $asked then
      error("expected \($asked) timed ask checks; found \($rows | length) ask checks, \($ms | length) timed")
    else . end
  | def rank($p): $ms[([($p * ($ms | length) | ceil) - 1, 0] | max)];
  "checks recorded: \($rows | length)",
  "read_ms p50: \(rank(0.5)), p95: \(rank(0.95)), max: \($ms | last)",
  "checks not made: \([$rows[] | select(.outcome == "not_made")] | length) (\([$rows[] | select(.outcome == "not_made") | .reason] | group_by(.) | map("\(.[0]) \(length)") | join(", ")))"' \
  "$workdir/checks.jsonl"
