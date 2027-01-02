#!/bin/bash
# put.sh <branch suffix>: commits the scratch tests on main's commit and pushes the branch
set -e; B=/legion/scratch/tmp/t3/batch; R=/legion/workspaces/cybermonklabs/legion/infra-8537; D=packages/envoy/cmd/cipherd; P=$B/src/$D; H=f414c9ea5bf7c5e466f62c8e028c04fd4fd80602
git -C $R cat-file -e $H || git -C $R fetch -q origin $H
git -C $R show $H:$D/BUILD.bazel > $B/put/BUILD; python3 -I $B/put/target.py $B/put/BUILD
export GIT_INDEX_FILE=$B/put/z.index; rm -f $GIT_INDEX_FILE; git -C $R read-tree $H
git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $B/put/BUILD),$D/BUILD.bazel
for f in zz_full_test.go zz_batch_test.go zz_stopped_test.go zz_job_test.go zz_job_cadence_test.go zz_job_more_test.go; do git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $P/$f),$D/$f; done
for f in zz_fanout_stopped_test.go real_mail_service_live_test.go zz_way_back_test.go zz_stopped_move_test.go zz_slice_fanout_test.go; do git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $B/src/packages/envoy/nativeclient/$f),packages/envoy/nativeclient/$f; done
mkdir -p $B/put/keep; for f in put.sh target.py read.sh lines.sh put-role.sh put-program.sh run.sh run-role.sh run-fanout.sh digest.sh imports.py; do git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $B/put/$f),packages/envoy/testdata/zz-tester/$f; done
N=packages/envoy/nativeclient/BUILD.bazel; git -C $R show $H:$N | sed 's|^\(  *\)"//packages/envoy/cmd/envoy-probe/probe:__pkg__",|&\n\1"//packages/envoy/cmd/cipherd:__pkg__",|' > $B/put/BUILD.native; grep -q cmd/cipherd $B/put/BUILD.native; git -C $R update-index --cacheinfo 100644,$(git -C $R hash-object -w $B/put/BUILD.native),$N
T=$(git -C $R write-tree); unset GIT_INDEX_FILE
C=$(git -C $R commit-tree $T -p $H -m "test(envoy): scratch measurement of many moves at once (INFRA-8537)"); echo $C > $B/put/$1.sha; echo "$C"
git -C $R push -q origin +$C:refs/heads/scratch/INFRA-8537-$1 2>&1 | grep -v '^remote:' || true
git -C $R diff --stat $H $C | cat
