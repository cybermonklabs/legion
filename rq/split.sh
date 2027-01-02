set -e
G=/legion/repos/github.com/cybermonklabs/legion; R=/legion/scratch/tmp/rq; F=packages/envoy/cmd/dispatch/twobuild_agreements_test.go
P=$(cat $R/mergehead16); export GIT_INDEX_FILE=$R/split.index; rm -f $GIT_INDEX_FILE; git -C $G read-tree $P
[ "$(git -C $G rev-parse $P:$F)" = "$(git -C $G rev-parse refs/rq/main2:$F)" ]
B=$(git -C $G hash-object -w --path $F $R/agr.go); git -C $G update-index --cacheinfo 100644,$B,$F; T=$(git -C $G write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(printf '%s\n\n%s\n\n%s\n%s\n' "test(dispatch): the agreements of two builds have a test for each older build" "The limit of 60 s for one test subtracts only the time that a top-level test waited for a slot. The one test held both halves and their waits, and took 68.98 s on a 16-CPU runner. Each half is now a test of its own, as the tests beside it are." "Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b" "Legion-Role: implementer" | git -C $G commit-tree $T -p $P)
cp $R/mergehead $R/mergehead15; echo $C > $R/mergehead; echo $C; git -C $G show --stat --format=%s $C | cat
git -C $G grep -n TestAgreementsOfTwoBuildsStandBesideEachOther $C -- packages bazel .github tools scripts | head -3 || true
