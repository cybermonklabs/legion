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

# The /always503 path answers 503 with Retry-After: 1, which curl honours, so a case that can only
# fail spends its whole attempt budget in about ten seconds rather than curl's two-minute doubling
# wait. A real 404 (the /missing path) rides that doubling wait, since curl honours Retry-After on a
# 503 but not on a 404; --full exercises it.
cat >"$work/raw-host.py" <<'PY'
import collections
import http.server
import json

counts = collections.Counter()
methods = collections.defaultdict(set)


class Host(http.server.BaseHTTPRequestHandler):
    def answer(self, status, body=b"", headers=()):
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if body and self.command != "HEAD":
            self.wfile.write(body)

    def serve(self):
        if self.path == "/counts":
            report = {"counts": counts, "methods": {k: sorted(v) for k, v in methods.items()}}
            self.answer(200, json.dumps(report).encode())
            return
        counts[self.path] += 1
        methods[self.path].add(self.command)
        if self.path.startswith("/missing/"):
            self.answer(404)
        elif self.path.startswith("/always503/"):
            self.answer(503, headers=(("Retry-After", "1"),))
        elif self.path.startswith("/redirect/"):
            self.answer(302, headers=(("Location", self.path[len("/redirect"):]),))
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
report() { curl -fsS "http://127.0.0.1:$port/counts"; }
requests_for() { report | python3 -c 'import json,sys; print(json.load(sys.stdin)["counts"].get(sys.argv[1], 0))' "$1"; }
methods_for() { report | python3 -c 'import json,sys; print(",".join(json.load(sys.stdin)["methods"].get(sys.argv[1], [])))' "$1"; }

echo "the policy before this change, against two 503s then a 200"
run one_retry flaky2 r control-LICENSE
check "it fails" "$(is "$status" 22)"
check "it reports the 503" "$(contains "$out_text" 'The requested URL returned error: 503')"
check "it made two attempts and stopped" "$(is "$(requests_for /flaky2/r/control-LICENSE)" 2)"

echo "a reachability check against two 503s then a 200"
run reachable flaky2 r head-LICENSE
check "it succeeds" "$(is "$status" 0)"
check "it read past the 503s" "$(is "$(requests_for /flaky2/r/head-LICENSE)" 3)"
check "it asks for the head alone" "$(is "$(methods_for /flaky2/r/head-LICENSE)" HEAD)"

echo "a licence fetch against two 503s then a 200"
run fetch flaky2 r LICENSE flaky-LICENSE
check "it succeeds" "$(is "$status" 0)"
check "it writes the licence text" "$(is "$(cat "$work/in/flaky-LICENSE")" "LICENCE TEXT")"
check "it asks for the body" "$(is "$(methods_for /flaky2/r/LICENSE)" GET)"

echo "a licence fetch the host redirects"
run fetch redirect "ok/r" LICENSE redirected-LICENSE
check "it succeeds" "$(is "$status" 0)"
check "it follows the redirect and writes the licence text" "$(is "$(cat "$work/in/redirected-LICENSE")" "LICENCE TEXT")"

echo "a host that never recovers still fails the read"
run reachable always503 r LICENSE
check "it fails" "$(is "$((status != 0))" 1)"
check "it names the URL" "$(contains "$out_text" "http://127.0.0.1:$port/always503/r/LICENSE did not read")"
check "it spends the whole budget of eight attempts" "$(is "$(requests_for /always503/r/LICENSE)" 8)"

# A real 404 rides curl's full doubling wait (about two minutes), past the 60 seconds a Bazel test
# of this repository gets (CONTRIBUTING.md), so --full runs it and the Bazel target does not.
if [ "${1:-}" = --full ]; then
  echo "a URL that is not there"
  run fetch missing r LICENSE missing-LICENSE
  check "it fails" "$(is "$((status != 0))" 1)"
  check "it names the URL" "$(contains "$out_text" "http://127.0.0.1:$port/missing/r/LICENSE did not read")"
  check "it writes no file" "$(is "$([ -e "$work/in/missing-LICENSE" ] && echo yes || echo no)" no)"
else
  echo "the genuine-404 case rides curl's full doubling wait; --full runs it"
fi

summary "the worker image's licence reads"
