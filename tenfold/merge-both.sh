# merge-both.sh <branch or commit of #16330>: today's main with #17019 and that; prints and stores the merge
set -u; cd /legion/scratch/tmp/rl/price; export GIT_NO_LAZY_FETCH=0; unset GIT_INDEX_FILE
for try in 1 2 3; do git -c pack.threads=1 fetch -q --no-tags --refmap= origin +refs/heads/main:refs/rl/ten/main +refs/heads/legion/INFRA-7364.edit-size:refs/rl/ten/a "+refs/heads/$1:refs/rl/ten/b" && break; sleep 5; done
M=$(git rev-parse refs/rl/ten/main) A=$(git rev-parse refs/rl/ten/a) B=$(git rev-parse refs/rl/ten/b); echo "main $M size $A steps $B"
m() { git commit-tree "$1" -p "$2" -p "$3" -m "scratch: main with both changes, for a measurement, never to merge"; }
T=$(git merge-tree --write-tree $M $A) || { echo "#17019 conflicts"; echo "$T" | tail -5; exit 1; }; C=$(m "$T" $M $A)
T=$(git merge-tree --write-tree $C $B) || { echo "#16330 conflicts"; echo "$T" | tail -5; exit 1; }; C=$(m "$T" $C $B)
git -c pack.threads=1 -c pack.windowMemory=32m -c pack.deltaCacheSize=32m -c push.negotiate=true push --no-thin origin "$C:refs/heads/scratch/infra-7364-ten-both-${C:0:8}" 2>&1 | tail -1; echo "merge $C"; echo $C >../tenfold/both.head
