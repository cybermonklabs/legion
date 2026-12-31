#!/usr/bin/env bash
# people-final-expiry-start.sh TREE RUN DELAYS: people-final-expiry.sh on TREE's uncommitted state, with the setup of run 353
set -euo pipefail; I=/legion/scratch/tmp/impl; w=$1 run=$2 delays=$3; head=$(git -C "$w" rev-parse HEAD); b=legion/INFRA-9351.wip-work-peoplefinalexpiry$run; x=$(mktemp -u "$I/wsidx.XXXXXX"); trap 'rm -f "$x"' EXIT
cd "$w"; cp "$(git rev-parse --absolute-git-dir)/index" "$x"; export GIT_INDEX_FILE=$x; git add -A scripts/e2e
git update-index --add --cacheinfo "100755,$(git hash-object -w "$I/check/people-final-expiry.sh"),wipcheck/people-final-expiry.sh"; t=$(git write-tree); unset GIT_INDEX_FILE
a=$(git log -1 --format=%an 59459925bcbc); e=$(git log -1 --format=%ae 59459925bcbc)
c=$(printf 'test: a load driver of run %s for its checks (INFRA-9351)\n\nIt is not meant to merge.\n\nLegion-Role: implementer\n' "$run" | GIT_AUTHOR_NAME="$a" GIT_AUTHOR_EMAIL="$e" GIT_COMMITTER_NAME="$a" GIT_COMMITTER_EMAIL="$e" git commit-tree "$t" -p HEAD)
git push -q --force origin "$c:refs/heads/$b" 2>&1 | grep -v '^remote' >&2 || true; [ "$(git ls-remote origin "refs/heads/$b" | cut -f1)" = "$c" ]; echo "state $c on $b"
cd "$I"; o=$I/work-peoplefinalexpiry$run
"$I/start1.sh" "$c" "$o" --class build-nosandbox --request-limits --cpus 16 --mem 40Gi --postgres-cpus 8 --postgres-mem 4Gi --postgres-data-disk 24Gi --postgres-setting fsync=on --postgres-setting full_page_writes=on --postgres-setting synchronous_commit=on --artifacts /work/follower-evidence \
  --sh "bash wipcheck/people-final-expiry.sh 411d3e33feb49c622ec6e179eda24139238fcd2c $delays $head" || true
mkdir -p "art-run$run"; u=$(grep -oE 'gs://[^,]*artifacts.tar.gz' "$o.console" | tail -1); gcloud storage cp "$u" "art-run$run/" >/dev/null 2>&1; tar -xzf "art-run$run/artifacts.tar.gz" -C "art-run$run"
grep -aE '^EXPIRY_|^FOLLOWER .*"kind":"expiry"|--- (PASS|FAIL)|_test\.go:|LEGION_REMOTE_TEST_EXIT' "$o.log" | cut -c1-900
