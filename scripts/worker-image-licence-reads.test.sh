#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/.." && pwd)
dockerfile="$repository/packages/daemon/docker/worker.Dockerfile"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

mkdir -p "$work/in"

cat >"$work/raw-host.py" <<'PY'
import collections
import http.server
import json
import sys

counts = collections.Counter()


class Host(http.server.BaseHTTPRequestHandler):
    def answer(self, status, body=b""):
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if body and self.command != "HEAD":
            self.wfile.write(body)

    def serve(self):
        if self.path == "/counts":
            self.answer(200, json.dumps(counts).encode())
            return
        counts[self.path] += 1
        if self.path.startswith("/missing/"):
            self.answer(404)
        elif self.path.startswith("/always503/"):
            self.answer(503)
        elif self.path.startswith("/flaky"):
            failures = int(self.path[len("/flaky"):].split("/", 1)[0])
            self.answer(503 if counts[self.path] <= failures else 200, b"LICENCE TEXT\n")
        else:
            self.answer(200, b"LICENCE TEXT\n")

    do_GET = serve
    do_HEAD = serve

    def log_message(self, *args):
        pass


server = http.server.HTTPServer(("127.0.0.1", 0), Host)
print(server.server_port, flush=True)
server.serve_forever()
PY

python3 "$work/raw-host.py" >"$work/port" &
host_pid=$!
trap 'kill "$host_pid" 2>/dev/null; rm -rf "$work"' EXIT
port=''
for _ in $(seq 1 100); do
  port=$(cat "$work/port")
  [ -n "$port" ] && break
  sleep 0.1
done
[ -n "$port" ] || {
  echo "worker-image-licence-reads.test.sh: the stand-in raw host printed no port" >&2
  exit 1
}

# The reads under test are the committed ones: raw(), fetch() and reachable() are read out of the
# Dockerfile and joined at their line continuations as Docker joins them, with only the write root
# moved off /in, which this test cannot create.
helpers=$(sed -n '/^    raw() {/,/^    reachable() /p' "$dockerfile" |
  sed -e 's/[[:space:]]*\\$//' -e "s|\"/in/|\"$work/in/|" | tr '\n' ' ')
grep -q -- '--retry' <<<"$helpers" || {
  echo "worker-image-licence-reads.test.sh: read no retry policy out of $dockerfile" >&2
  exit 1
}
eval "$helpers"
# The stand-in raw host in place of raw.githubusercontent.com, under the same three-field address.
gh_raw_url() { printf 'http://127.0.0.1:%s/%s/%s/%s' "$port" "$1" "$2" "$3"; }
# The policy before this change, which two 503s one second apart were enough to defeat.
one_retry() { curl --retry 1 --retry-all-errors -fsSIo /dev/null "$(gh_raw_url "$1" "$2" "$3")"; }

run() {
  status=0
  out_text=$("$@" 2>&1) || status=$?
}
# The two cases below each spend the whole retry budget, so they run together.
apart_pids=()
run_apart() {
  local out=$1 st=$2
  shift 2
  {
    local s=0
    ("$@") >"$out" 2>&1 || s=$?
    echo "$s" >"$st"
  } &
  apart_pids+=("$!")
}
requests_for() { curl -fsS "http://127.0.0.1:$port/counts" | python3 -c 'import json,sys; print(json.load(sys.stdin).get(sys.argv[1], 0))' "$1"; }

echo "the policy before this change, against two 503s then a 200"
run one_retry flaky2 r control-LICENSE
check "it fails" "$(is "$status" 22)"
check "it reports the 503" "$(contains "$out_text" 'The requested URL returned error: 503')"
check "it made two attempts and stopped" "$(is "$(requests_for /flaky2/r/control-LICENSE)" 2)"

echo "a reachability check against two 503s then a 200"
run reachable flaky2 r head-LICENSE
check "it succeeds" "$(is "$status" 0)"
check "it read past the 503s" "$(is "$(requests_for /flaky2/r/head-LICENSE)" 3)"

echo "a licence fetch against two 503s then a 200"
run fetch flaky2 r LICENSE flaky-LICENSE
check "it succeeds" "$(is "$status" 0)"
check "it writes the licence text" "$(is "$(cat "$work/in/flaky-LICENSE")" "LICENCE TEXT")"

echo "a URL that is not there, and a host that stays down"
run_apart "$work/missing.out" "$work/missing.status" fetch missing r LICENSE missing-LICENSE
run_apart "$work/down.out" "$work/down.status" reachable always503 r LICENSE
started=$(date +%s)
wait "${apart_pids[@]}"
spread=$(($(date +%s) - started))
check "the missing URL fails" "$(is "$(($(cat "$work/missing.status") != 0))" 1)"
check "it names the missing URL" "$(contains "$(cat "$work/missing.out")" "http://127.0.0.1:$port/missing/r/LICENSE did not read")"
check "it writes no file" "$(is "$([ -e "$work/in/missing-LICENSE" ] && echo yes || echo no)" no)"
check "the host that stays down fails" "$(is "$(($(cat "$work/down.status") != 0))" 1)"
check "it names that URL" "$(contains "$(cat "$work/down.out")" "http://127.0.0.1:$port/always503/r/LICENSE did not read")"
check "it spends at least five attempts" "$(is "$(($(requests_for /always503/r/LICENSE) >= 5))" 1)"
check "its last attempt starts at least 120 s after the first" "$(is "$((spread >= 120))" 1)"

summary "the worker image's licence reads"
