#!/usr/bin/env bash
# send-xeon.sh [parts]: orders the timed rows at the final head on the filled Xeon database.
B=/legion/scratch/tmp/bc; [ $# -gt 0 ] && echo "$*" > $B/ten/x-parts
cd /legion/scratch/tmp/ghq && python3 /legion/scratch/tmp/rl/tenfold/command.py legion/INFRA-7364.ten-xeon "$(cat $B/G66)" $B/ten/parts.sh tenfold/parts=$B/ten/x-parts tenfold/rows3.sh=$B/ten/rows3.sh tenfold/switch.py=$B/ten/switch2.py tenfold/a.env=$B/ten/x-a.env tenfold/b.env=$B/ten/x-b.env tenfold/m.env=$B/ten/x-m.env | tee $B/ten/x-order
