# slow/make.sh: b934759236 alone on the newest main (slow/head), and a control on it (slow/ctl)
cd /legion/scratch/tmp/sc
L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
C=b934759236917f774dcdc86dad68c3c0810b6b04; S=packages/envoy/internal/dispatch/store
$L fetch -q --no-write-fetch-head origin main:refs/scratch-impl10/main; M=$($L rev-parse refs/scratch-impl10/main); echo "main $M"
T=$($L merge-tree --write-tree --merge-base=$C^ $M $C) || { echo conflict; exit 1; }
export GIT_AUTHOR_NAME="$($L log -1 --format=%an $C)" GIT_AUTHOR_EMAIL="$($L log -1 --format=%ae $C)" GIT_AUTHOR_DATE="$($L log -1 --format=%aI $C)"; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
H=$($L log -1 --format=%B $C | $L commit-tree $T -p $M); echo $H > slow/head; echo "head $H"; $L diff --stat $M $H
[ "$($L diff $M $H | $L patch-id --stable | cut -d' ' -f1)" = "$($L diff $C^ $C | $L patch-id --stable | cut -d' ' -f1)" ] && echo "same patch as b934759236"
F=$S/migrations/20270102002800_comment_act_tables.up.sql; $L show $H:$F > slow/mig.sql; tail -5 slow/mig.sql | cut -c1-200
printf '\ndrop trigger zz_row_security_stamp on public.comments;\n' >> slow/mig.sql
export GIT_INDEX_FILE=$PWD/slow/index; rm -f slow/index; $L read-tree $H; B=$($L hash-object -w slow/mig.sql); $L update-index --cacheinfo 100644,$B,$F; CT=$($L write-tree); unset GIT_INDEX_FILE; rm -f slow/index
K=$(printf 'INFRA-10507: a control, not for a pull request: one migration drops the trigger that stamps a comment\n\nLegion-Role: implementer\n' | $L commit-tree $CT -p $H); echo $K > slow/ctl; echo "control $K"; $L diff --stat $H $K
$L push origin $K:refs/heads/scratch/infra-10507-slow-store-test-control 2>&1 | tail -1
