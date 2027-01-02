# trial-make.sh <group tree> <landing head>: their merge, as the trial commit in trial.txt
set -e; cd /legion/scratch/tmp/join; T=$1; L=$2
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
F=packages/envoy/internal/dispatch/store/row_security_generated_functions_test.go
set +e; out=$(git merge-tree --write-tree --name-only --no-messages $T $L); set -e
tree=$(echo "$out" | head -1); apart=$(echo "$out" | tail -n +2 | grep -v '^$' || true)
[ -z "$apart" ] || [ "$apart" = "$F" ] || { echo "CONFLICT in: $apart"; exit 1; }
export GIT_INDEX_FILE=/legion/scratch/tmp/talks/trial.index; rm -f $GIT_INDEX_FILE; git read-tree $tree
if [ -n "$apart" ]; then # the group's list without the three lines that ours drops
  printf '100644 %s\t%s\n' "$(git show $T:$F | python3 -I /legion/scratch/tmp/talks/drop-three.py | git hash-object -w --stdin)" $F | git update-index --index-info; tree=$(git write-tree); fi
git commit-tree "$tree" -p $T -p $L -m 'trial: the landing head on the group' | tee /legion/scratch/tmp/talks/trial.txt
git diff --stat $T $(cat /legion/scratch/tmp/talks/trial.txt) | tail -3
