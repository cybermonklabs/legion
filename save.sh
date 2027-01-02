# saves the tester's files to a branch of their own; no parent, so it never looks like a change of the repository
set -euo pipefail; B=/legion/scratch/tmp/t8535b; BR=scratch/INFRA-8535-tester-files; URL=https://github.com/cybermonklabs/legion
S=$(mktemp -d $B/save.XXXX); mkdir -p $S/t/{joined,reader2,podjob,rec3,logs-of-the-pod}; cd $B
cp joined/* $S/t/joined/; find reader2 podjob -maxdepth 1 -type f -exec cp --parents {} $S/t/ \;; cp rec3/gen.py rec3/*.sh rec3/reason.txt $S/t/rec3/; cp runs/{rules,acts,tidy}-{built,planted}-26f6c8e9.log runs/allevents2-{before,e085f9c1}.log runs/model-control.log fits.py reach.sh reader5/nine-corrections.txt $S/t/logs-of-the-pod/; cp rec3/lc-v-*.{run,observed,negative} $S/t/rec3/ 2>/dev/null || true
cp evidence.md named.py report.py refresh-reader.sh save.sh go-*.sh $S/t/; cp q-*.md $S/t/ 2>/dev/null || true
printf '%s\n' '# Files of the tester of INFRA-8535' '' 'Scenes (`zz_*.go`), planted faults (`plant*.py`), start scripts, notes (`evidence.md`) and the text generator of the check results.' 'The log of each run is at `gs://theorem-build-io/out/legion/<run>/pod.log`. The runs that were made in the pod itself have their logs in `logs-of-the-pod`.' 'This branch is no change of the repository. Never merge it.' > $S/t/README.md
if grep -rnE 'BEGIN [A-Z ]*PRIVATE|gh[sopu]_[A-Za-z0-9]{20}|xox[bpa]-|AKIA[0-9A-Z]{12}|eyJ[A-Za-z0-9_-]{20}|sk-[A-Za-z0-9]{20}' $S/t; then echo "NOT SAVED: looks like a credential"; exit 3; fi
export GIT_DIR=$B/rules/.git GIT_INDEX_FILE=$S/index GIT_WORK_TREE=$S/t; cd $S/t; git add -A -f . ; T=$(git write-tree)
OLD=$(git ls-remote $URL refs/heads/$BR | cut -f1); [ -z "$OLD" ] || git cat-file -e $OLD 2>/dev/null || git fetch -q $URL $OLD
if [ -n "$OLD" ] && [ "$(git rev-parse $OLD^{tree})" = $T ]; then echo "nothing new, $BR at $OLD"; else C=$(git commit-tree $T ${OLD:+-p $OLD} -m 'test(envoy): files of the tester of INFRA-8535, not for a merge'); git push -q $URL $C:refs/heads/$BR; echo "pushed $C, $(git ls-tree -r --name-only $T | wc -l) files"; fi
echo "GitHub has $(git ls-remote $URL refs/heads/$BR)"; rm -rf $S
