#!/usr/bin/env bash
set -euo pipefail
S=/legion/scratch/tmp/edit-size.EMSQLO
exec env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh /legion/scratch/tmp/rt-turn/rt-turn.sh --ref 89e38c93cbf528d7f3eb08eedf62646085c20fc2 --second-ref 19a3941a41b7c009c9dc9f5aecf118bd106441a2 --sh "$(<"$S/second-pages/cost-command.sh")" --deadline 2400 --mem 16Gi --out "$S/cost-50k-1.log" --title "INFRA-7364: what an edit costs in a large document"
