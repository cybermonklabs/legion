#!/usr/bin/env bash
# start.sh <pages|merged> <number> <arrival> <deadline> <title>: the script command-<name>.in at join46/head.sha
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1
n=$1-$2; h=$(<join46/head.sha); m=$(<join46/main-now.sha)
sed "s/@HEAD@/$h/; s/@MAIN@/$m/" join46/command-$1.in > join46/command-$n.sh
cat > join46/launch-$n.sh <<Y
#!/usr/bin/env bash
set -euo pipefail
S=/legion/scratch/tmp/edit-size.EMSQLO
exec env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $h --sh "\$(<"\$S/join46/command-$n.sh")" --deadline $4 --mem 16Gi --out "\$S/$n.log" --title "INFRA-7364: $5"
Y
chmod +x join46/launch-$n.sh; (setsid nohup ./relaunch.sh $n join46/launch-$n.sh $3 >/dev/null 2>&1 </dev/null &)
