#!/usr/bin/env bash
# second-job.sh <branch> <job number> <arrival> <test pattern>: commits second-tree, pushes it and runs the tests of the pattern at it.
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; G="git -C push-clone.git"
python3 -I join48/second.py join48/second.msg || exit 1; h=$(cat join48/second-work.sha)
[[ -z ${PICK:-} ]] || h=$(./join48/pick.sh $h $PICK) || exit 1; [[ -n $h ]] || exit 1; echo "$h" > join48/second-head.sha
[[ -n ${NOPUSH:-} ]] || $G -c pack.threads=1 -c pack.window=0 -c push.negotiate=true push origin "$h:refs/heads/$1" 2>&1 | tail -1; $G ls-remote origin "refs/heads/$1"
n=second-$2; sed "s/@HEAD@/$h/; s#@TESTS@#$4#" join48/${CMD:-command-second.in} > join48/command-$n.sh; bash -n join48/command-$n.sh || exit 1
cat > join48/launch-$n.sh <<Y
#!/usr/bin/env bash
set -euo pipefail
S=/legion/scratch/tmp/edit-size.EMSQLO
exec env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $h --sh "\$(<"\$S/join48/command-$n.sh")" --deadline ${DEADLINE:-2400} --mem ${MEM:-16Gi} --out "\$S/$n.log" --title "INFRA-7364: the second part of the size limit, $2"
Y
(setsid nohup ./relaunch.sh $n join48/launch-$n.sh $3 >/dev/null 2>&1 </dev/null &); date -u +%H:%M:%SZ
