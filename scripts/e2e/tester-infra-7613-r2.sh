#!/usr/bin/env bash
# The tester's second-round scratch proof of INFRA-7613 on a scratch branch that never merges: the
# head 3b2abd5d of pull request #6975 with main merged in (packages/daemon/docker/tar and
# worker.Dockerfile byte-identical to the head), plus this script and its row. On a GitHub-hosted
# runner, whose kernel implements openat2, it takes the head's shipped /usr/bin/tar from the image
# worker-image / build published for the head, and main's from the worker image before the change,
# and prints a verdict line for each expectation:
#   B. the head's tar-stress.sh with each tar, at the stage's size, on the runner and in the tar
#      stage's Alpine image;
#   C. strace's fault injection of EAGAIN and ENOSYS into each shipped binary's openat2 calls;
#   D. the head's new refusal: a renamer that stops early (its folder made read-only during the
#      runs, so mv fails) makes the head's tar-stress.sh exit 3, where 291876d2's printed PASS.
# Run it as: gh workflow run e2e.yaml --ref scratch/infra-7613-tester-r2 -f script=tester-infra-7613-r2
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
ev=${TESTER_INFRA_7613_R2_EVIDENCE_DIR:-$(mktemp -d)}
mkdir -p "$ev"
w=$(mktemp -d)
chmod 0755 "$w"
alpine=ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
stress=$root/packages/daemon/docker/tar/tar-stress.sh
head_digest=sha256:f0e7db4fa817abe052ca5426f0aab2ef29b41722d617e6e6f514f656a2aabbe0
head_tar_sha=bb4c091ba7a9f9a6921656f896e8147d53d263bc7757c11f502e7533806e1f3d
main_digest=sha256:c5691ac2f0e3b54df1deecc2c182a82b6b490b5a65b12504f36101ab6d2157aa
main_tar_sha=b0b0adc7fb8f20d658b7be51d3b59b945de96c9e90312fd827b6badc52f72207
verdicts=$ev/verdicts.txt
: > "$verdicts"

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

echo "== host"
uname -a
nproc
id
git -C "$root" log -1 --format='checkout %H %s'
# The checkout is shallow: fetch the head and the earlier head this script names.
git -C "$root" fetch -q --depth 1 origin 3b2abd5d988a45245aed5d9526c9285b7960c93f 291876d293729e30243f03d8c02d12f581282ea2 ||
  { echo "the two commits could not be fetched"; exit 1; }
git -C "$root" diff --quiet 3b2abd5d988a45245aed5d9526c9285b7960c93f HEAD -- packages/daemon/docker/tar packages/daemon/docker/worker.Dockerfile &&
  echo "tar folder and worker.Dockerfile: identical to 3b2abd5d988a45245aed5d9526c9285b7960c93f" ||
  { echo "the tar files differ from the head"; exit 1; }
strace -V | sed -n 1p

# fetch_tar OUT DIGEST: /usr/bin/tar of ghcr.io/cybermonklabs/legion-worker@DIGEST (amd64), read
# from the newest layer that holds it, the manifest's bytes checked against the digest.
fetch_tar() {
  python3 - "$1" cybermonklabs/legion-worker "$2" << 'EOF'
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
                    print(dig, "tar: layer", layer["digest"], "sha256", hashlib.sha256(data).hexdigest())
                    sys.exit(0)
    except tarfile.ReadError as e:
        print("layer", layer["digest"], "unread:", e)
sys.exit("no layer holds usr/bin/tar")
EOF
  chmod 0755 "$1"
}
echo "== the two tars"
fetch_tar "$w/head-tar" "$head_digest" || exit 1
fetch_tar "$w/main-tar" "$main_digest" || exit 1
expect "the head image's tar is the one worker-image / build printed at the head" eval '[ "$(sha256sum < "$w/head-tar" | cut -c1-64)" = "$head_tar_sha" ]'
expect "main's tar is the one c-stress names" eval '[ "$(sha256sum < "$w/main-tar" | cut -c1-64)" = "$main_tar_sha" ]'
"$w/head-tar" --version | sed -n 1p
gcc -static -O2 -Wall -Wextra -Werror -o "$w/openat2-enosys" "$root/packages/daemon/docker/tar/openat2-enosys.c" || exit 1
export OPENAT2_ENOSYS=$w/openat2-enosys
"$OPENAT2_ENOSYS" probe

echo "== B tar-stress.sh of the head, 2000 runs, 2 renamers"
for which in main head; do
  for rep in 1 2 3; do
    sh "$stress" "$w/$which-tar" 2000 2 "$which-runner-$rep" > "$ev/b-$which-runner-$rep.log" 2>&1
    echo "$which runner $rep: exit $? $(grep -E '^tar-stress: .* (renames|"Cross-device link"|"Resource temporarily unavailable"|victim-changed|failed-runs|PASS|FAIL)' "$ev/b-$which-runner-$rep.log" | sed 's/^tar-stress: //' | tr '\n' ';')"
    docker run --rm -u 1000:1000 -e OPENAT2_ENOSYS=/w/openat2-enosys -v "$w:/w:ro" \
      -v "$root/packages/daemon/docker/tar:/t:ro" "$alpine" \
      sh /t/tar-stress.sh "/w/$which-tar" 2000 2 "$which-alpine-$rep" > "$ev/b-$which-alpine-$rep.log" 2>&1
    echo "$which alpine $rep: exit $? $(grep -E '^tar-stress: .* (renames|"Cross-device link"|"Resource temporarily unavailable"|victim-changed|failed-runs|PASS|FAIL)' "$ev/b-$which-alpine-$rep.log" | sed 's/^tar-stress: //' | tr '\n' ';')"
  done
done
for where in runner alpine; do
  for rep in 1 2 3; do
    expect "B head $where $rep PASS, both members refused every run, no EAGAIN" eval 'has "$ev/b-head-$where-$rep.log" "tar-stress: head-$where-$rep PASS" && has "$ev/b-head-$where-$rep.log" "text \"Cross-device link\" 4000" && has "$ev/b-head-$where-$rep.log" "\"Resource temporarily unavailable\" 0"'
    expect "B main $where $rep FAIL on EAGAIN" eval 'has "$ev/b-main-$where-$rep.log" "tar-stress: main-$where-$rep FAIL" && ! has "$ev/b-main-$where-$rep.log" "\"Resource temporarily unavailable\" 0"'
  done
done

echo "== C strace inject"
strace_case() {
  local which=$1 lab=$2 inj=$3 d rc calls injected
  d=$(mktemp -d)
  mkdir -p "$d/src/a/b/c" "$d/ext" && echo f > "$d/src/a/b/c/f" && "$w/$which-tar" -cf "$d/n.tar" -C "$d/src" a/b/c/f
  strace -f -o "$d/st" -e trace=openat2 -e "inject=openat2:$inj" "$w/$which-tar" -xf "$d/n.tar" -C "$d/ext" 2> "$d/err"
  rc=$?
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
expect "C main, EAGAIN on every call: 1 call, the member fails" eval '[ "$(calls_of main-all)" -eq 1 ] && sf main-all | grep -q "Resource temporarily unavailable"'
expect "C head, EAGAIN on every call: 16 calls, the member fails with EAGAIN" eval '[ "$(calls_of head-all)" -eq 16 ] && sf head-all | grep -q "Resource temporarily unavailable"'
expect "C head, EAGAIN on calls 1..15: extracts, exit 0" eval 'sf head-w15 | grep -q "tar exit 0, .* a/b/c/f extracted"'
expect "C main, EAGAIN on calls 1..15: fails" eval 'sf main-w15 | grep -q "Resource temporarily unavailable"'
expect "C head, EAGAIN on calls 1..16: gives up after 16 calls" eval '[ "$(calls_of head-w16)" -eq 16 ] && sf head-w16 | grep -q "Resource temporarily unavailable"'
expect "C head and main, ENOSYS: the user-space walk extracts" eval 'sf head-enosys | grep -q "tar exit 0, .* a/b/c/f extracted" && sf main-enosys | grep -q "tar exit 0, .* a/b/c/f extracted"'

echo "== D a renamer that stops early"
git -C "$root" show 291876d293729e30243f03d8c02d12f581282ea2:packages/daemon/docker/tar/tar-stress.sh > "$w/tar-stress-291876d2.sh" || exit 1
# stop_one SCRIPT TAR LABEL: runs SCRIPT with TAR, 8000 runs and 2 renamers, in a TMPDIR of its
# own, and makes renamers/1 read-only 4 seconds after renamers/1/a exists, so renamer 1's next mv
# fails while the runs go on. Prints the exit status and every note and result line.
stop_one() {
  local script=$1 tar=$2 lab=$3 t pid i dir
  t=$(mktemp -d)
  TMPDIR=$t sh "$script" "$tar" 8000 2 "$lab" > "$ev/d-$lab.log" 2>&1 &
  pid=$!
  dir=
  for i in $(seq 200); do
    dir=$(ls -d "$t"/tar-stress.*/renamers/1 2> /dev/null | head -n 1)
    [ -n "$dir" ] && [ -e "$dir/a" -o -e "$dir/b" ] && break
    sleep 0.1
  done
  sleep 4
  if [ -n "$dir" ] && chmod 0555 "$dir"; then echo "D $lab: made $dir read-only"; else echo "D $lab: no renamers/1 to make read-only"; fi
  wait "$pid"
  echo "D $lab: exit $?" | tee "$ev/d-$lab.exit"
  grep -E 'tar-stress' "$ev/d-$lab.log" | grep -vE 'run [0-9]+ (a.err|b.err|diff)' | head -n 30
  chmod -R u+w "$t" 2> /dev/null
  rm -rf "$t"
}
stop_one "$stress" "$w/head-tar" head-new
stop_one "$w/tar-stress-291876d2.sh" "$w/head-tar" head-old
stop_one "$stress" "$w/main-tar" main-new
expect "D head's script, head's tar: a renamer stopped early, exit 3, no PASS" eval 'has "$ev/d-head-new.exit" "exit 3" && has "$ev/d-head-new.log" "renamer 1 stopped early, when mv failed" && has "$ev/d-head-new.log" "a renamer stopped before the runs ended" && ! has "$ev/d-head-new.log" "tar-stress: head-new PASS"'
expect "D 291876d2's script, same fault: exit 0 and PASS (what the change fixes)" eval 'has "$ev/d-head-old.exit" "exit 0" && has "$ev/d-head-old.log" "renamer 1 stopped early" && has "$ev/d-head-old.log" "tar-stress: head-old PASS"'
expect "D head's script, main's tar, same fault: nonzero exit" eval '! has "$ev/d-main-new.exit" "exit 0"'

echo "== verdicts"
cat "$verdicts"
if grep -q 'NOT as expected' "$verdicts"; then
  echo "tester-7613: FAIL"
  exit 1
fi
echo "tester-7613: PASS"
