#!/usr/bin/env bash
# The tester's scratch proof of INFRA-7613 on a scratch branch that never merges: the head of
# pull request #6975 plus this script and its row. On a GitHub-hosted runner, whose kernel
# implements openat2, it drives the change through its real surfaces and prints a verdict line for
# each expectation:
#   A. the tar stage of packages/daemon/docker/worker.Dockerfile, built with --no-cache-filter tar
#      and hosts made unreachable with --add-host: 192.0.2.1 (TEST-NET-1, where nothing answers) or
#      a listener on this runner that accepts the connection and never answers (a hanging host);
#   B. tar-stress.sh, and a loop of this script's own, with main's tar (read here from the worker
#      image's digest) and with the head's tar from build A1;
#   C. strace's fault injection of EAGAIN and ENOSYS into the shipped binaries' openat2 calls.
# Run it as: gh workflow run e2e.yaml --ref scratch/infra-7613-tester -f script=tester-infra-7613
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
    "$ev/build-$name.log" | sed -E 's/^#[0-9]+ [0-9.]+ //' | head -n 60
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

# B2: a loop of this script's own, not tar-stress.sh: extrac31's two archives RUNS times while
# RENAMERS shell loops rename a file; counts the error texts of every b.err and checks victimdir.
own_loop() {
  local t=$1 n=$2 k=$3 lab=$4 d i s pids=
  d=$(mktemp -d)
  (cd "$d" && mkdir -p dira/sub dirb/sym dirb/sub/sym victimdir && ln -s .. dira/sub/dotdot &&
    ln -s dotdot/../victimdir dira/sub/sym && ln -s ../victimdir dira/sym &&
    echo b1 > dirb/sym/file1 && echo b2 > dirb/sub/sym/file2 && echo v > victimdir/keep &&
    "$t" -cf a.tar -C dira sub sym && "$t" -cf b.tar -C dirb sym/file1 sub/sym/file2) || {
    echo "own $lab: setup failed"
    return 1
  }
  for i in $(seq "$k"); do
    (mkdir -p "$d/r$i" && cd "$d/r$i" && : > x && while [ ! -e "$d/stop" ]; do mv x y && mv y x || break; done) &
    pids="$pids $!"
  done
  local a_bad=0 b_not2=0 victim=0
  : > "$d/all.err"
  for i in $(seq "$n"); do
    rm -rf "$d/ext" && mkdir "$d/ext"
    "$t" -xf "$d/a.tar" -C "$d/ext" 2>> "$d/all.err" || a_bad=$((a_bad + 1))
    "$t" -xf "$d/b.tar" -C "$d/ext" 2>> "$d/all.err"
    s=$?
    [ "$s" -eq 2 ] || b_not2=$((b_not2 + 1))
    if [ -e "$d/victimdir/file1" ] || [ -e "$d/victimdir/file2" ]; then
      victim=$((victim + 1))
      rm -f "$d/victimdir/file1" "$d/victimdir/file2"
    fi
  done
  touch "$d/stop"
  wait $pids
  echo "own $lab: runs $n renamers $k a-failed $a_bad b-not-2 $b_not2 victim-written $victim xdev $(grep -c 'ross-device link' "$d/all.err") eagain $(grep -c 'Resource temporarily unavailable' "$d/all.err") lines $(wc -l < "$d/all.err")" | tee "$ev/own-$lab.txt"
  rm -rf "$d"
}
echo "== B2 own loop"
own_loop "$w/main-tar" 2000 2 main-2000-2
own_loop "$w/head-tar" 2000 2 head-2000-2
expect "B2 main's tar shows EAGAIN in this script's own loop" eval '! grep -q " eagain 0 " "$ev/own-main-2000-2.txt"'
expect "B2 head's tar: no EAGAIN, both members refused every run, victim untouched" eval 'grep -q "a-failed 0 b-not-2 0 victim-written 0 xdev 4000 eagain 0 lines 6000" "$ev/own-head-2000-2.txt"'

# B3: heavier rename load, reported for the record (the spec bounds the retry, so a bound reached
# under a load far above the stage's is no expectation of this script).
echo "== B3 tar-stress.sh under more renamers, 4000 runs"
for k in 4 8 16; do
  for which in head main; do
    sh "$stress" "$w/$which-tar" 4000 "$k" "$which-$k" > "$ev/b3-$which-$k.log" 2>&1
    echo "$which, $k renamers: exit $? $(grep -E '^tar-stress: .* (renames|seconds|"Resource temporarily unavailable"|failed-runs)' "$ev/b3-$which-$k.log" | sed 's/^tar-stress: //' | tr '\n' ';')"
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
