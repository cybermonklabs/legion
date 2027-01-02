#!/bin/bash
# put.sh <branch suffix>: commits the scratch tests on the pull request's head and pushes the branch
set -e; B=/legion/scratch/tmp/t3/repair/atk; R=/legion/workspaces/cybermonklabs/legion/infra-8537.repair; D=packages/envoy/cmd/cipherd; H=86067724cba6f3ea5243721ad6d31491dac86395
git -C $R show $H:$D/BUILD.bazel > $B/put/BUILD; python3 -I $B/put/target.py $B/put/BUILD
export GIT_INDEX_FILE=$B/put/z.index; rm -f $GIT_INDEX_FILE; git -C $R read-tree $H
git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $B/put/BUILD),$D/BUILD.bazel
for f in $B/src/zz_*.go; do git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $f),$D/${f##*/}; done
for f in put.sh target.py; do git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $B/put/$f),packages/envoy/testdata/zz-tester/repair/$f; done
N=packages/envoy/nativeclient/BUILD.bazel; git -C $R show $H:$N | sed 's|^\(  *\)"//packages/envoy/cmd/envoy-probe/probe:__pkg__",|&\n\1"//packages/envoy/cmd/cipherd:__pkg__",|' > $B/put/BUILD.native; grep -q cmd/cipherd $B/put/BUILD.native; git -C $R update-index --cacheinfo 100644,$(git -C $R hash-object -w $B/put/BUILD.native),$N
T=$(git -C $R write-tree); unset GIT_INDEX_FILE
C=$(git -C $R commit-tree $T -p $H -m "test(envoy): scratch attacks on the repair of a move's record (INFRA-8537)"); echo $C > $B/put/$1.sha; echo "$C"
git -C $R push -q origin +$C:refs/heads/scratch/INFRA-8537-$1 2>&1 | grep -v '^remote:' || true
git -C $R diff --stat $H $C | cat
