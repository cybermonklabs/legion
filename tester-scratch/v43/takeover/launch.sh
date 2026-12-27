#!/usr/bin/env bash
# launch.sh: the timing Job at 6e3a8637 and 565b5de3.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); read -r S T < $N/takeover/inputs
"$LEGION_REMOTE_TEST" --ref 6e3a86376585e7ac4a73cdcfbe79e1f589023ec7 --second-ref 565b5de3ee5787299da8a4ad6e8a69c17d0ceffd --input "takeover-remote.sh=$S" --input "takeover_test.go.txt=$T" --class build-nosandbox-spot --cpus 8 --mem 20Gi --work-disk 64Gi --artifacts /work/tester-proof --out $N/logs/takeover2.log --tail 60 --sh 'bash "$RT_INPUTS/takeover-remote.sh"' > $N/logs/launch-takeover2.out 2>&1; echo "exit $?"
grep -E 'TAKEOVER|exit [0-9]|wrong|cpus|zz_tester' $N/logs/takeover2.log | cut -c1-260
