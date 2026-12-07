#!/usr/bin/env bash
# packages/envoy/scripts/dispatch-export.test.sh
#
# Proves what lib/dispatch-export.sh's markdown, through its get, writes for each answer of the
# version route: near-copy-replay.sh and related-recall.sh read every spec version they export
# that way. Each case runs markdown as an export runs it, in a shell of its own under
# `set -euo pipefail` with the library sourced and dispatch_export_open called, and with the real
# curl, against a fake Dispatch: one Python process on a port the kernel chose, which serves each
# version below and records every path it served.
#
# Dispatch answers a version that stores a file's bytes as an attachment (serveFileVersion),
# whatever the bytes spell, and markdown refuses each such version at once, with a line that
# names the stored file, writes no file, and asks for the version once:
#   (a) a JSON file shaped like a version's answer, typed application/json;
#   (b) bytes that are no JSON, the header's name in lower case and its type in capitals, with no
#       space before the parameter.
# These answers are read as they were before the check:
#   (c) a version whose markdown is "" is written as an empty file;
#   (d) a version answered with Content-Disposition: inline is written as its markdown;
#   (f) a 404 still returns 4, which stops the export as every other refused read does.
# And one answer is new: (e) an answer with no markdown is refused and writes no file, where it
# was written as the text null.
# It needs bash, curl, jq and python3, and takes about a second.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly project_root
readonly lib="${project_root}/packages/envoy/scripts/lib/dispatch-export.sh"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
readonly server="${temporary_dir}/dispatch.py"
readonly reader="${temporary_dir}/read-version.sh"
readonly port_file="${temporary_dir}/port"
readonly served="${temporary_dir}/served"
readonly version_file="${temporary_dir}/version"
readonly out="${temporary_dir}/out"
readonly err="${temporary_dir}/err"
server_pid=""
cleanup() {
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$temporary_dir"
}
trap cleanup EXIT

for needed in curl jq python3; do
  command -v "$needed" >/dev/null || {
    printf 'ERR: %s is required\n' "$needed" >&2
    exit 4
  }
done

# The fake Dispatch. Every answer names its Content-Type, and the versions that store a file name
# their Content-Disposition as serveFileVersion does; any other path is 404, and a request without
# the run's bearer is 401.
cat >"$server" <<'EOF'
import http.server
import os
import sys

port_file, served = sys.argv[1], sys.argv[2]
VERSIONS = {
    "/api/v1/artifacts/json-file/versions/1": (
        "application/json",
        [("Content-Disposition", 'attachment; filename="plan.json"')],
        b'{"markdown":"A stored file\'s bytes, shaped as a version.\\n","number":1,"blocks":[]}',
    ),
    "/api/v1/artifacts/byte-file/versions/1": (
        "image/png",
        [("content-disposition", "ATTACHMENT;filename=plan.png")],
        b"\x89PNG\r\n\x1a\n",
    ),
    "/api/v1/artifacts/empty/versions/1": ("application/json", [], b'{"markdown":"","number":1}'),
    "/api/v1/artifacts/inline/versions/1": (
        "application/json",
        [("Content-Disposition", 'inline; filename="spec.md"')],
        b'{"markdown":"# Kept\\n","number":1}',
    ),
    "/api/v1/artifacts/no-markdown/versions/1": ("application/json", [], b'{"number":1}'),
}


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def answer(self, code, kind, headers, body):
        self.send_response(code)
        self.send_header("Content-Type", kind)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        with open(served, "a") as log:
            log.write(self.path + "\n")
        if self.headers.get("Authorization") != "Bearer export-token":
            return self.answer(401, "application/json", [], b'{"code":"UNAUTHORIZED","error":"invalid bearer token"}')
        if self.path not in VERSIONS:
            return self.answer(404, "application/json", [], b'{"code":"NOT_FOUND","error":"not found"}')
        kind, headers, body = VERSIONS[self.path]
        return self.answer(200, kind, headers, body)


server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file + ".tmp", "w") as out:
    out.write("%d\n" % server.server_address[1])
os.rename(port_file + ".tmp", port_file)
server.serve_forever()
EOF

# One read of version 1 of the document EXPORT_ID into EXPORT_FILE, as an export makes it.
cat >"$reader" <<'EOF'
set -euo pipefail
# shellcheck source=/dev/null
. "$EXPORT_LIB"
dispatch_export_open dispatch-export-test
mkdir "$workdir/issues"
jq -n --arg id "$EXPORT_ID" '{spec_artifact: $id}' >"$workdir/issues/KEY-1.json"
markdown KEY-1 1 "$EXPORT_FILE"
EOF

python3 "$server" "$port_file" "$served" &
server_pid="$!"
for _ in $(seq 100); do
  [[ ! -s "$port_file" ]] || break
  kill -0 "$server_pid" 2>/dev/null || {
    printf 'FAIL: the fake Dispatch exited before it wrote its port\n' >&2
    exit 1
  }
  sleep 0.1
done
[[ -s "$port_file" ]] || {
  printf 'FAIL: the fake Dispatch never wrote its port\n' >&2
  exit 1
}
read -r port <"$port_file"
readonly port
printf 'export-token\n' >"${temporary_dir}/token"

# read_version ID runs the reader for the document ID, and sets status to its exit status.
status=0
read_version() {
  : >"$served"
  rm -f "$version_file"
  status=0
  env DISPATCH_URL="http://127.0.0.1:${port}" DISPATCH_TOKEN_FILE="${temporary_dir}/token" \
    TMPDIR="$temporary_dir" EXPORT_LIB="$lib" EXPORT_ID="$1" EXPORT_FILE="$version_file" \
    bash "$reader" >"$out" 2>"$err" || status=$?
}

fail() {
  printf -- '--- stdout:\n%s\n--- stderr:\n%s\n--- served:\n%s\n' "$(<"$out")" "$(<"$err")" "$(<"$served")" >&2
  if [[ -e "$version_file" ]]; then
    printf -- '--- the file written:\n%s\n' "$(<"$version_file")" >&2
  fi
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

# expect_refused ID STATUS LINE WHAT: the read of ID exits STATUS, prints LINE on stderr, writes no
# file and asked for the version once.
expect_refused() {
  read_version "$1"
  [[ "$status" == "$2" ]] || fail "$4: exit $status, want $2"
  grep -qxF -- "$3" "$err" || fail "$4: no line $(printf '%q' "$3") on stderr"
  [[ ! -e "$version_file" ]] || fail "$4: it wrote a file"
  [[ "$(<"$served")" == "/api/v1/artifacts/$1/versions/1" ]] || fail "$4: want the version asked for once"
}

# expect_written ID TEXT WHAT: the read of ID exits 0 and writes exactly TEXT.
expect_written() {
  read_version "$1"
  [[ "$status" == 0 ]] || fail "$3: exit $status, want 0"
  [[ -e "$version_file" ]] || fail "$3: it wrote no file"
  cmp -s "$version_file" <(printf '%s' "$2") || fail "$3: the file is not $(printf '%q' "$2")"
}

stored_file() {
  printf "GET /artifacts/%s/versions/1 answered 200 with a stored file's bytes (Content-Disposition: attachment), not JSON" "$1"
}

expect_refused json-file 1 "$(stored_file json-file)" "(a) a JSON file shaped like a version's answer"
printf "PASS: (a) a JSON file shaped like a version's answer, an attachment, is refused at once and writes no file\n"

expect_refused byte-file 1 "$(stored_file byte-file)" "(b) bytes that are no JSON"
printf 'PASS: (b) bytes that are no JSON, an attachment named in other letter cases, are refused at once and write no file\n'

expect_written empty '' '(c) a version whose markdown is ""'
printf 'PASS: (c) a version whose markdown is "" is written as an empty file\n'

expect_written inline $'# Kept\n' "(d) a version answered with Content-Disposition: inline"
printf 'PASS: (d) a version answered with Content-Disposition: inline is written as its markdown\n'

expect_refused no-markdown 1 'GET /artifacts/no-markdown/versions/1 answered no markdown' "(e) an answer with no markdown"
printf 'PASS: (e) an answer with no markdown is refused and never written as null\n'

expect_refused missing 4 'GET /artifacts/missing/versions/1 answered 404' "(f) a version Dispatch does not hold"
printf 'PASS: (f) a version Dispatch does not hold returns 4 and writes no file\n'
