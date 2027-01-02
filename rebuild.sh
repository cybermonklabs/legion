#!/usr/bin/env bash
# rebuild.sh <part2 sha> <background sha> : prints the new base N and the new head H; refuses a conflict.
set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7364 S=/legion/scratch/tmp/bc
. $S/ident.sh
P2=$1 BG=$2 OLD=46f12ad72c740fe6effbb3fb38107c8f177a3809 C2=$(cat $S/C2)
g() { git -C $R "$@"; }
T=$(g merge-tree --write-tree --name-only $P2 $BG) || { echo "CONFLICT base"; echo "$T" | grep -v ^Auto; exit 1; }
printf 'scratch: the two changes that the background steps rest on\n\nIt holds %s and %s.\n' $P2 $BG > $S/msg-base.txt
N=$(g commit-tree $T -p $OLD -p $P2 -p $BG -F $S/msg-base.txt)
T=$(g merge-tree --write-tree --name-only --merge-base=$OLD $N $C2) || { echo "N $N"; echo "CONFLICT head"; echo "$T" | grep -v ^Auto; exit 1; }
{ printf 'Merge the newest heads of the two changes this one rests on (INFRA-7364)\n\n'; sed -n '/^Legion-Role/,$p' $S/msg.txt; } > $S/msg-merge.txt
H=$(g commit-tree $T -p $C2 -p $N -F $S/msg-merge.txt)
echo "N $N"; echo "H $H"; echo "$N $H" > $S/NH
