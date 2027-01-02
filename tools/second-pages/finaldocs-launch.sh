#!/usr/bin/env bash
set -euo pipefail
S=/legion/scratch/tmp/edit-size.EMSQLO
exec env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh /legion/scratch/tmp/rt-turn/rt-turn.sh --ref d1af24ebc0985e62dac8a783d649dcf0880b13f0 --sh "$(<"$S/second-pages/finaldocs-command.sh")" --deadline 7200 --mem 16Gi --out "$S/assembled-docs-1.log" --title "INFRA-7364: the whole document set of the second part"
