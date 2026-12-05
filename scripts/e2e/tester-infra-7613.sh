#!/usr/bin/env bash
# The tester's scratch proof of INFRA-7613 on a scratch branch that never merges: the head
# 2659225d of pull request #6975 (main merged forward; the download curls carry --retry 1
# --retry-all-errors under `timeout 125`, and the tar stage's apk add runs under retry-fetch.sh)
# plus this script and its row. On a GitHub-hosted runner, whose kernel implements openat2, it
# drives the change through its real surfaces and prints a verdict line for each expectation:
#   A. the tar stage of packages/daemon/docker/worker.Dockerfile, built with --no-cache-filter tar
#      and hosts made unreachable with --add-host: 192.0.2.1 (TEST-NET-1, where nothing answers) or
#      a listener on this runner that accepts the connection and never answers (a hanging host);
#   D. the stage's own fetch(), cut from the Dockerfile, run in the built tar stage image as uid
#      1000 against an HTTP server on this runner whose first address answers 503 with
#      Retry-After: 300, so only `timeout 125` ends that address; and e7228579's fetch() beside it;
#   B. tar-stress.sh with main's tar (read here from the worker image's digest) and with the
#      head's tar from build A1;
#   C. strace's fault injection of EAGAIN and ENOSYS into the shipped binaries' openat2 calls.
# Run it as: gh workflow run e2e.yaml --ref scratch/infra-7613-tester-r5 -f script=tester-infra-7613
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
ev=${TESTER_INFRA_7613_EVIDENCE_DIR:-$(mktemp -d)}
mkdir -p "$ev"
w=$(mktemp -d)
chmod 0755 "$w"
df=packages/daemon/docker/worker.Dockerfile
alpine=ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
stress=$root/packages/daemon/docker/tar/tar-stress.sh
main_image=cybermonklabs/legion-worker
main_digest=sha256:c5691ac2f0e3b54df1deecc2c182a82b6b490b5a65b12504f36101ab6d2157aa
main_tar_sha=b0b0adc7fb8f20d658b7be51d3b59b945de96c9e90312fd827b6badc52f72207
zeros=0000000000000000000000000000000000000000000000000000000000000000
verdicts=$ev/verdicts.txt
: > "$verdicts"

# expect NAME CONDITION...: records whether the shell test CONDITION holds.
expect() {
  local name=$1
  shift
  if "$@"; then
    echo "tester-7613: $name: as expected" | tee -a "$verdicts"
  else
    echo "tester-7613: $name: NOT as expected" | tee -a "$verdicts"
  fi
}
has() { grep -a -q -F -- "$2" "$1"; }
count() { grep -a -c -F -- "$2" "$1"; }

echo "== host"
uname -a
nproc
git -C "$root" log -1 --format='head %H %s'
docker version --format 'docker {{.Server.Version}}'
strace -V | sed -n 1p

hostip=$(ip -4 addr show docker0 | sed -n 's/.*inet \([0-9.]*\)\/.*/\1/p')
echo "docker0: $hostip"
# The hanging host: accepts each connection on port 443 of docker0's address and never answers.
sudo python3 -c '
import socket, sys
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind((sys.argv[1], 443)); s.listen(64); held = []
while True:
    c, a = s.accept(); held.append(c)
    with open(sys.argv[2], "a") as f: print("accepted", a[0], flush=True, file=f)
' "$hostip" "$ev/hang-accepts.log" &
hang_pid=$!
sleep 2

# build NAME DOCKERFILE ARGS...: builds the tar stage with ARGS, its log in build-NAME.log.
build() {
  local name=$1 file=$2
  shift 2
  local start=$SECONDS rc
  (cd "$root" && docker buildx build --progress plain --target tar --no-cache-filter tar "$@" \
    -f "$file" --load -t "tester-$name" .) > "$ev/build-$name.log" 2>&1
  rc=$?
  echo "== build $name: exit $rc after $((SECONDS - start))s ($*)"
  grep -a -E 'tar: .*(from https|did not download|any of its addresses)|: OK$|: FAILED|computed checksum|apply-patches: (added|applied)|tests were successful|tests were skipped|unexpectedly|tar-stress: tar-stage|tar-check: tar-stage-(kernel|enosys) PASS|ERROR:' \
    "$ev/build-$name.log" | sed -E 's/^#[0-9]+ ([0-9.]+) /[\1 s] /' | head -n 60
  return "$rc"
}

# A1: musl.libc.org gives no answer and launchpad.net hangs: musl from Alpine's edge folder, each
# tar file from the snapshot archive, every SHA-256 check passing, then the whole stage.
build a1 "$df" --add-host musl.libc.org:192.0.2.1 --add-host "launchpad.net:$hostip"
a1=$?
l=$ev/build-a1.log
expect "A1 build passes with musl.libc.org and launchpad.net down" test "$a1" -eq 0
expect "A1 musl from edge after musl.libc.org failed" eval 'has "$l" "musl-1.2.6.tar.gz did not download from https://musl.libc.org/releases/musl-1.2.6.tar.gz (curl exit 28)" && has "$l" "tar: musl-1.2.6.tar.gz from https://distfiles.alpinelinux.org/distfiles/edge/musl-1.2.6.tar.gz"'
expect "A1 both tar files from the snapshot archive after launchpad hung" eval '[ "$(count "$l" "did not download from https://launchpad.net/")" -eq 2 ] && [ "$(count "$l" "from https://snapshot.ubuntu.com/ubuntu/")" -eq 2 ]'
expect "A1 three SHA-256 OK lines" eval '[ "$(grep -a -c -E "(musl.tar.gz|orig.tar.xz|debian.tar.xz): OK$" "$l")" -eq 3 ]'
expect "A1 the hanging host took connections" test -s "$ev/hang-accepts.log"

# A2: musl.libc.org hangs, launchpad.net and snapshot.ubuntu.com give no answer: each tar file
# from the third address, the archive's pool.
build a2 "$df" --add-host "musl.libc.org:$hostip" --add-host launchpad.net:192.0.2.1 --add-host snapshot.ubuntu.com:192.0.2.1
a2=$?
l=$ev/build-a2.log
expect "A2 build passes with launchpad.net and snapshot.ubuntu.com down" test "$a2" -eq 0
expect "A2 musl from edge after musl.libc.org hung" eval 'has "$l" "musl.libc.org/releases/musl-1.2.6.tar.gz (curl exit 28)" && has "$l" "from https://distfiles.alpinelinux.org/distfiles/edge/"'
expect "A2 both tar files from archive.ubuntu.com" eval '[ "$(count "$l" "from https://archive.ubuntu.com/ubuntu/pool/main/t/tar/")" -eq 2 ]'
expect "A2 three SHA-256 OK lines" eval '[ "$(grep -a -c -E "(musl.tar.gz|orig.tar.xz|debian.tar.xz): OK$" "$l")" -eq 3 ]'

# A3, negative: every musl host down.
build a3 "$df" --add-host musl.libc.org:192.0.2.1 --add-host distfiles.alpinelinux.org:192.0.2.1
a3=$?
expect "A3 build fails with every musl address down" eval '[ "$a3" -ne 0 ] && has "$ev/build-a3.log" "musl'"'"'s release did not download from any of its addresses"'

# A4, negative: every tar source host down.
build a4 "$df" --add-host launchpad.net:192.0.2.1 --add-host snapshot.ubuntu.com:192.0.2.1 --add-host archive.ubuntu.com:192.0.2.1
a4=$?
expect "A4 build fails with every tar source address down" eval '[ "$a4" -ne 0 ] && has "$ev/build-a4.log" "did not download from any of its addresses"'
# elapsed FILE TEXT: the BuildKit elapsed seconds, as a whole number, of the first line holding TEXT.
elapsed() { grep -a -F -- "$2" "$1" | sed -n 's/^#[0-9]* \([0-9]*\)\.[0-9]* .*/\1/p' | head -n 1; }
# A3 and A4: each address now takes two curl attempts of 15 s (--retry 1 --retry-all-errors) before
# the next, so the first failure is printed after 30 s, not after 15 s as at d2b0ff54.
expect "A3 musl.libc.org failed after two 15-s attempts (30 s or more)" eval '[ "$(elapsed "$ev/build-a3.log" "did not download from https://musl.libc.org/")" -ge 30 ]'
expect "A4 launchpad.net failed after two 15-s attempts (30 s or more)" eval '[ "$(elapsed "$ev/build-a4.log" "did not download from https://launchpad.net/")" -ge 30 ]'

# A5, negative: musl.libc.org down and a wrong MUSL_SHA256: the bytes edge served fail the check.
build a5 "$df" --add-host musl.libc.org:192.0.2.1 --build-arg "MUSL_SHA256=$zeros"
a5=$?
expect "A5 build fails the SHA-256 check on the bytes the second address served" eval '[ "$a5" -ne 0 ] && has "$ev/build-a5.log" "from https://distfiles.alpinelinux.org/distfiles/edge/" && has "$ev/build-a5.log" "musl.tar.gz: FAILED"'

# A6, negative control of c-mirrors: main's Dockerfile with musl.libc.org refusing connections.
git -C "$root" fetch -q --depth 1 origin main && git -C "$root" show FETCH_HEAD:"$df" > "$w/main.Dockerfile"
echo "main: $(git -C "$root" rev-parse FETCH_HEAD)"
build a6 "$w/main.Dockerfile" --add-host musl.libc.org:127.0.0.1
a6=$?
expect "A6 main's stage fails with musl.libc.org down" eval '[ "$a6" -ne 0 ] && has "$ev/build-a6.log" "musl'"'"'s release did not download from https://musl.libc.org/"'

sudo kill "$hang_pid" 2> /dev/null

# D: the tar stage's own fetch(), cut from the Dockerfile, in the built tar stage image (its
# coreutils timeout and its curl) as uid 1000, against an HTTP server on this runner. The first
# address answers 503 with Retry-After: 300, which --retry-all-errors retries after that wait, so
# only `timeout 125` ends the address; the second address serves the file.
echo "== D fetch() against a 503 with Retry-After: 300"
# cut_fetch FILE: prints the first fetch() function of FILE's tar stage, line-end backslashes removed.
cut_fetch() { awk '/ AS tar$/ { tar = 1 } tar && /^    fetch\(\) \{ \\$/ { on = 1 } on { sub(/ \\$/, ""); print } on && /^    \};$/ { exit }' "$1"; }
cut_fetch "$root/$df" > "$w/fetch-head.sh"
git -C "$root" fetch -q --depth 1 origin e7228579cfafe06dbed83517995ad3854fc08d6d &&
  git -C "$root" show e7228579cfafe06dbed83517995ad3854fc08d6d:"$df" > "$w/e7228579.Dockerfile" &&
  cut_fetch "$w/e7228579.Dockerfile" > "$w/fetch-e7228579.sh"
echo "-- fetch() at the head:"
cat "$w/fetch-head.sh"
echo "-- fetch() at e7228579:"
cat "$w/fetch-e7228579.sh"
python3 -c '
import http.server, sys, time
log = sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with open(log, "a") as f:
            print(int(time.time()), self.path, flush=True, file=f)
        if self.path.startswith("/slow"):
            self.send_response(503); self.send_header("Retry-After", "300"); body = b"busy\n"
        else:
            self.send_response(200); body = b"the second address\n"
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer((sys.argv[1], 8080), H).serve_forever()
' "$hostip" "$ev/d-http.log" &
http_pid=$!
sleep 2
# drive WHICH OUTER: runs fetch-WHICH.sh's fetch() over /slow?WHICH then /ok?WHICH, under an outer
# `timeout OUTER` inside the container, and prints fetch's status, the seconds and the body.
drive() {
  docker run --rm -u 1000:1000 --add-host "mirror.test:$hostip" -v "$w/fetch-$1.sh:/f.sh:ro" tester-a1 \
    sh -c '. /f.sh; d=$(mktemp -d); s=$(date +%s); timeout "$2" sh -c ". /f.sh; fetch \"\$0\" probe \"\$1\" \"\$2\"" "$d/out" "http://mirror.test:8080/slow?$1" "http://mirror.test:8080/ok?$1"; rc=$?; echo "fetch status $rc after $(($(date +%s) - s)) s; body: $(cat "$d/out" 2>/dev/null)"' sh "$1" "$2" > "$ev/d-$1.log" 2>&1
  echo "D $1: $(tr '\n' '|' < "$ev/d-$1.log")"
}
drive e7228579 200 &
old_pid=$!
drive head 600
wait "$old_pid"
kill "$http_pid" 2> /dev/null
echo "-- requests (epoch seconds, path):"
cat "$ev/d-http.log"
secs() { sed -n 's/.*fetch status [0-9]* after \([0-9]*\) s.*/\1/p' "$1"; }
expect "D head: the 503 address ends with curl exit 124, then the second address serves the file" eval 'has "$ev/d-head.log" "probe did not download from http://mirror.test:8080/slow?head (curl exit 124)" && has "$ev/d-head.log" "probe from http://mirror.test:8080/ok?head" && has "$ev/d-head.log" "fetch status 0 " && has "$ev/d-head.log" "body: the second address"'
expect "D head: about 125 s (120 to 140)" eval '[ "$(secs "$ev/d-head.log")" -ge 120 ] && [ "$(secs "$ev/d-head.log")" -le 140 ]'
expect "D e7228579: still waiting on the Retry-After after 200 s (the outer timeout ends it, status 124, no address line)" eval 'has "$ev/d-e7228579.log" "fetch status 124 " && ! has "$ev/d-e7228579.log" "did not download" && ! grep -q "/ok?e7228579" "$ev/d-http.log"'

echo "== the two tars"
id=$(docker create tester-a1) && docker cp "$id:/out/tar" "$w/head-tar" && docker cp "$id:/out/openat2-enosys" "$w/openat2-enosys"
docker rm "$id" > /dev/null
echo "head tar (A1): $(sha256sum < "$w/head-tar")"
if id2=$(docker create tester-a2 2> /dev/null); then
  docker cp "$id2:/out/tar" "$w/head-tar-a2" && echo "head tar (A2): $(sha256sum < "$w/head-tar-a2")"
  docker rm "$id2" > /dev/null
fi
python3 - "$w/main-tar" "$main_image" "$main_digest" << 'EOF'
import hashlib, json, sys, tarfile, urllib.request
out, img, dig = sys.argv[1:]
tok = json.load(urllib.request.urlopen(f"https://ghcr.io/token?scope=repository:{img}:pull"))["token"]
acc = ",".join(["application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json",
                 "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json"])
def get(path):
    return urllib.request.urlopen(urllib.request.Request(f"https://ghcr.io/v2/{img}/{path}",
        headers={"Authorization": "Bearer " + tok, "Accept": acc}))
raw = get("manifests/" + dig).read()
assert "sha256:" + hashlib.sha256(raw).hexdigest() == dig, "the manifest's bytes do not hash to the digest"
m = json.loads(raw)
if "manifests" in m:
    sub = [x for x in m["manifests"] if x.get("platform", {}).get("os") == "linux" and x["platform"].get("architecture") == "amd64"][0]["digest"]
    raw = get("manifests/" + sub).read()
    assert "sha256:" + hashlib.sha256(raw).hexdigest() == sub
    m = json.loads(raw)
for layer in reversed(m["layers"]):
    try:
        with tarfile.open(fileobj=get("blobs/" + layer["digest"]), mode="r|*") as t:
            for ti in t:
                if ti.name.lstrip("./") == "usr/bin/tar" and ti.isreg():
                    data = t.extractfile(ti).read()
                    open(out, "wb").write(data)
                    print("main tar: layer", layer["digest"], "sha256", hashlib.sha256(data).hexdigest())
                    sys.exit(0)
    except tarfile.ReadError as e:
        print("layer", layer["digest"], "unread:", e)
sys.exit("no layer holds usr/bin/tar")
EOF
chmod 0755 "$w/main-tar"
expect "main's tar is the one c-stress names" eval '[ "$(sha256sum < "$w/main-tar" | cut -c1-64)" = "$main_tar_sha" ]'
expect "the head's tar differs from main's" eval '! cmp -s "$w/main-tar" "$w/head-tar"'
export OPENAT2_ENOSYS=$w/openat2-enosys
"$OPENAT2_ENOSYS" probe

# B1: tar-stress.sh at the stage's own size, three times for each tar, on the runner and in the
# tar stage's Alpine image as uid 1000.
echo "== B1 tar-stress.sh, 2000 runs, 2 renamers"
for which in main head; do
  for rep in 1 2 3; do
    sh "$stress" "$w/$which-tar" 2000 2 "$which-runner-$rep" > "$ev/b1-$which-runner-$rep.log" 2>&1
    echo "$which runner $rep: exit $? $(grep -E '^tar-stress: .* (renames|"Resource temporarily unavailable"|failed-runs|PASS|FAIL)' "$ev/b1-$which-runner-$rep.log" | sed 's/^tar-stress: //' | tr '\n' ';')"
    docker run --rm -u 1000:1000 -e OPENAT2_ENOSYS=/w/openat2-enosys -v "$w:/w:ro" \
      -v "$root/packages/daemon/docker/tar:/t:ro" "$alpine" \
      sh /t/tar-stress.sh "/w/$which-tar" 2000 2 "$which-alpine-$rep" > "$ev/b1-$which-alpine-$rep.log" 2>&1
    echo "$which alpine $rep: exit $? $(grep -E '^tar-stress: .* (renames|"Resource temporarily unavailable"|failed-runs|PASS|FAIL)' "$ev/b1-$which-alpine-$rep.log" | sed 's/^tar-stress: //' | tr '\n' ';')"
  done
done
for where in runner alpine; do
  for rep in 1 2 3; do
    expect "B1 head $where $rep PASS with no EAGAIN" eval 'has "$ev/b1-head-$where-$rep.log" "tar-stress: head-$where-$rep PASS" && has "$ev/b1-head-$where-$rep.log" "\"Resource temporarily unavailable\" 0"'
    expect "B1 main $where $rep FAIL on EAGAIN" eval 'has "$ev/b1-main-$where-$rep.log" "tar-stress: main-$where-$rep FAIL" && ! has "$ev/b1-main-$where-$rep.log" "\"Resource temporarily unavailable\" 0"'
  done
done

# C: strace's fault injection into the shipped binaries' openat2 calls, extracting one nested
# member into an empty folder.
echo "== C strace inject"
# strace_case WHICH LABEL INJECT: extracts with WHICH's tar under strace -e inject=openat2:INJECT.
# LABEL names the evidence files, which upload-artifact refuses to name with a colon.
strace_case() {
  local which=$1 lab=$2 inj=$3 d rc
  d=$(mktemp -d)
  mkdir -p "$d/src/a/b/c" "$d/ext" && echo f > "$d/src/a/b/c/f" && "$w/$which-tar" -cf "$d/n.tar" -C "$d/src" a/b/c/f
  strace -f -o "$d/st" -e trace=openat2 -e "inject=openat2:$inj" "$w/$which-tar" -xf "$d/n.tar" -C "$d/ext" 2> "$d/err"
  rc=$?
  local calls injected
  calls=$(grep -c 'openat2(' "$d/st")
  injected=$(grep -c 'INJECTED' "$d/st")
  echo "strace $which $lab ($inj): tar exit $rc, openat2 calls $calls, injected $injected, a/b/c/f $([ -f "$d/ext/a/b/c/f" ] && echo extracted || echo missing), stderr: $(tr '\n' '|' < "$d/err")" | tee "$ev/strace-$which-$lab.txt"
  cp "$d/st" "$ev/strace-$which-$lab.trace"
  rm -rf "$d"
}
for which in main head; do
  strace_case "$which" all error=EAGAIN
  strace_case "$which" w15 error=EAGAIN:when=1..15
  strace_case "$which" w16 error=EAGAIN:when=1..16
  strace_case "$which" enosys error=ENOSYS
done
sf() { cat "$ev/strace-$1.txt"; }
calls_of() { sed -n 's/.*openat2 calls \([0-9]*\),.*/\1/p' "$ev/strace-$1.txt"; }
expect "C main, EAGAIN on every call: the member fails" eval 'sf main-all | grep -q "Resource temporarily unavailable"'
expect "C head, EAGAIN on every call: 16 times main's calls, the member fails with EAGAIN" eval '[ "$(calls_of head-all)" -eq $((16 * $(calls_of main-all))) ] && sf head-all | grep -q "Resource temporarily unavailable"'
expect "C head, EAGAIN on calls 1..15: extracts, exit 0" eval 'sf head-w15 | grep -q "tar exit 0, .* a/b/c/f extracted"'
expect "C main, EAGAIN on calls 1..15: fails" eval 'sf main-w15 | grep -q "Resource temporarily unavailable"'
expect "C head, EAGAIN on calls 1..16: the first lookup gives up after 16 calls" eval 'sf head-w16 | grep -q "Resource temporarily unavailable"'
expect "C head and main, ENOSYS: the user-space walk extracts" eval 'sf head-enosys | grep -q "tar exit 0, .* a/b/c/f extracted" && sf main-enosys | grep -q "tar exit 0, .* a/b/c/f extracted"'

echo "== verdicts"
cat "$verdicts"
if grep -q 'NOT as expected' "$verdicts"; then
  echo "tester-7613: FAIL"
  exit 1
fi
echo "tester-7613: PASS"
