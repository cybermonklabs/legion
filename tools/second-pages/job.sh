#!/usr/bin/env bash
# job.sh <number> <arrival>: runs command.in at second-pages/sha.
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1
h=$(cat second-pages/sha) b=$(tail -1 join48/assembled-1.sha) n=apart-$1
sed "s/@HEAD@/$h/; s/@BASE@/$b/" second-pages/command.in > second-pages/command-$n.sh; bash -n second-pages/command-$n.sh || exit 1
cat > second-pages/launch-$n.sh <<Y
#!/usr/bin/env bash
set -euo pipefail
S=/legion/scratch/tmp/edit-size.EMSQLO
exec env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $h --sh "\$(<"\$S/second-pages/command-$n.sh")" --class build-nosandbox-spot --request-limits --deadline 3600 --mem 16Gi --out "\$S/$n.log" --title "INFRA-7364: a page never sends what another tab has set apart"
Y
(setsid nohup ./relaunch.sh $n second-pages/launch-$n.sh $2 >/dev/null 2>&1 </dev/null &); date -u +%H:%M:%SZ
