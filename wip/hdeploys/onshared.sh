#!/bin/bash
# onshared.sh <new base> : the deploys as one commit on the shared branch
H=/legion/scratch/tmp/i10462/f/hdeploys; B=packages/envoy/internal/dispatch/app/BUILD.bazel; cd /legion/scratch/tmp/i10462/clone1 || exit 1
T=$(mktemp -d /tmp/hdeploys-rebase.XXXX); export GIT_INDEX_FILE=$T/index
git read-tree $1 || exit 1
git diff --binary --no-renames --full-index 71291d7b4d9f179cf7da6323dd479dca1935e63b d5398063fc64fbaee5739c829dacd22c42f7bcff > $T/own.patch
git apply --cached --exclude=$B $T/own.patch || { echo "does not apply; kept $T"; exit 1; }
git show $1:$B > $T/BUILD
python3 -I - $T/BUILD <<'PY' || exit 1
import sys
p=sys.argv[1]; t=open(p).read()
for old,new in (('        "declared.go",\n','        "declared.go",\n        "deploys.go",\n'),
 ('        "declared_operation_test.go",\n','        "declared_operation_test.go",\n        "deploys_test.go",\n'),
 ('        "//packages/envoy/internal/dispatch/api/core/requestkit",\n        "//packages/envoy/internal/dispatch/app/docbuild",\n','        "//packages/envoy/internal/dispatch/api/core/requestkit",\n        "//packages/envoy/internal/dispatch/api/delivery",\n        "//packages/envoy/internal/dispatch/app/docbuild",\n'),
 ('        ":app",\n','        ":app",\n        "//packages/envoy/dispatchops/deploys",\n')):
    if t.count(old)!=1: sys.exit(f'{t.count(old)} of {old!r}')
    t=t.replace(old,new)
open(p,'w').write(t)
PY
git update-index --cacheinfo 100644,$(git hash-object -w $T/BUILD),$B
[ -f $H/fragment.yaml ] && git update-index --add --cacheinfo 100644,$(git hash-object -w $H/fragment.yaml),packages/envoy/.changes/unreleased/INFRA-10462-deploys-on-huma-Changed-20270102-060000.yaml
N=$(git commit-tree $(git write-tree) -p $1 -F $H/m-policy.txt) && echo "new $N" && echo $N > $H/deploys.head; rm -rf $T; unset GIT_INDEX_FILE
git diff --stat=130 $1 $N | cat; git diff $1 $N -- $B | cat
