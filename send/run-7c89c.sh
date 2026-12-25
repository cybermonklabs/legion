#!/bin/bash
# run-7c89c.sh: #12513's changed test functions (e92bdeeb..7c891f37) at the head, and the same test
# files on c9e37145's code (the head's rows against the previous code). Logs in send/r7c891f37-c/.
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r7c891f37-c; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=7c891f37c4308cc6ee08fdc395dc797a77badb3b; B=e92bdeeb8a4a7305e547234f4a2423f98b10b34c; P=c9e37145a597fc6f4617bc6a03ade553a1c636a8
changed() {
  python3 - "$REPO" "$B" "$N" "$1" <<'PY'
import re, subprocess, sys
repo, prev, head, pkg = sys.argv[1:]
names = set()
files = subprocess.run(["git", "-C", repo, "diff", "--name-only", prev, head, "--", f"packages/envoy/{pkg}"], capture_output=True, text=True).stdout.split()
for f in files:
    if not f.endswith("_test.go"):
        continue
    def funcs(rev):
        out = subprocess.run(["git", "-C", repo, "show", f"{rev}:{f}"], capture_output=True, text=True).stdout
        found, cur = {}, None
        for line in out.splitlines():
            m = re.match(r"^func (Test\w+)\(", line)
            if m:
                cur = m.group(1); found[cur] = []
            elif cur:
                found[cur].append(line)
        return {k: "\n".join(v) for k, v in found.items()}
    a, b = funcs(prev), funcs(head)
    names |= {n for n in b if a.get(n) != b[n]}
print("|".join(sorted(names)))
PY
}
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$re' $pkg" > $R/$label.log
  (cd $dir && go test -race -count=1 -v -timeout 20m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
CL=$(changed cmd/listener); CS=$(changed internal/session)
echo "changed cmd/listener: $CL" >> $R/results.txt; echo "changed internal/session: $CS" >> $R/results.txt
H=$S/t-7c891f37/packages/envoy
run prrows-listener-head $H ./cmd/listener "^($CL)\$"
run prrows-session-head $H ./internal/session "^($CS)\$"
T=$S/t-c9e3-headtests; rm -rf $T; mkdir -p $T
git -C $REPO archive $P packages/envoy go.work go.work.sum packages/daemon tools | tar -x -C $T
for f in $(git -C $REPO diff --name-only $B $N -- packages/envoy | grep '_test.go$'); do git -C $REPO show $N:$f > $T/$f; done
echo "tree: c9e37145 code with 7c891f37's changed test files" >> $R/results.txt
run prrows-listener-c9e3 $T/packages/envoy ./cmd/listener "^($CL)\$"
run prrows-session-c9e3 $T/packages/envoy ./internal/session "^($CS)\$"
echo "ended $(date -u +%T)" >> $R/results.txt
