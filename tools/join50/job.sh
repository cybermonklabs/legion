#!/usr/bin/env bash
# job.sh <commit> <log name> <command.in> <deadline> <mem>: runs a command file at a commit that is on origin.
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1
sed "s/@HEAD@/$1/" "$3" > "join50/command-$2.sh"; bash -n "join50/command-$2.sh" || exit 1
cat > "join50/launch-$2.sh" <<Y
#!/usr/bin/env bash
set -euo pipefail
S=/legion/scratch/tmp/edit-size.EMSQLO
exec env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $1 --sh "\$(<"\$S/join50/command-$2.sh")" --deadline $4 --mem ${5:-16Gi} --out "\$S/$2.log" --title "INFRA-7364: main merged into the size limit, $2"
Y
(setsid nohup ./relaunch.sh "$2" "join50/launch-$2.sh" 1798499999999999974 >/dev/null 2>&1 </dev/null &); date -u +%H:%M:%SZ
