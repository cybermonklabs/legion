# wayback-commit.sh <head> <branch suffix> : the head with the way-back test and its script; prints the commit
set -euo pipefail
R=$TMPDIR/tester10598/head; U=https://github.com/cybermonklabs/legion; H=$1; D=def8ba692e912e37280c3366f95b50fbb6b48c3e
git -C $R fetch -q $U $H; T=packages/envoy/cmd/dispatch/recorded_rows_upgrade_test.go; S=scripts/scratch/upgrade-and-back.sh
W=$TMPDIR/tester10598/wayback; mkdir -p $W; git -C $R show $D:$T > $W/test.go; git -C $R show $D:$S > $W/run.sh
n=$(grep -c 'startLaneMigrate(t, b.executable, b.databaseURL(t), page)' $W/test.go); [ "$n" = 1 ]
sed -i 's/startLaneMigrate(t, b.executable, b.databaseURL(t), page)/startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil)/' $W/test.go
export GIT_INDEX_FILE=$(mktemp -u); git -C $R read-tree $H
git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $W/test.go),$T --cacheinfo 100755,$(git -C $R hash-object -w $W/run.sh),$S
t=$(git -C $R write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
c=$(git -C $R commit-tree $t -p $H -m "scratch: the way-back test on ${H:0:12}"); git -C $R push -q -f $U $c:refs/heads/scratch-infra-10598-tester-wayback$2 2>&1 | grep -v '^remote' || true
[ "$(git -C $R ls-remote $U refs/heads/scratch-infra-10598-tester-wayback$2 | cut -f1)" = $c ]; echo $c
