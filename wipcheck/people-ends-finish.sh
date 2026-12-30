#!/usr/bin/env bash
# people-ends-finish.sh: after the three peopleendsagain runs, stages part 6 and closes its report section, only if each run is green
set -uo pipefail
I=/legion/scratch/tmp/impl T=/legion/scratch/tmp/impl/w-s13 H=/legion/scratch/tmp/impl/ends-hold.1T7Olj
stop() { echo "FINISH_STOPPED $*"; exit 1; }
for name in check faults build; do
  for pid in $(pgrep -f "worktest-sh.sh peopleendsagain$name "); do tail --pid="$pid" -f /dev/null; done
done
last() { ls -t "$I"/work-peopleendsagain"$1"-*.log | sed -n 1p; }
C=$(last check) F=$(last faults) B=$(last build)
for log in "$C" "$F" "$B"; do echo "log $log"; done
grep -hE '^ENDS_[A-Za-z_]*EXIT|^ok|^FAIL|^ *--- FAIL|^ENDS_FAULTS_RAN|^(PASS|FAIL|UNKNOWN):|^//.*(PASSED|FAILED)|^WHY: service-end-(trade|route-judges|policy)' "$C" "$F" "$B" | cut -c1-330
grep -q '^ENDS_RUN_EXIT 0' "$C" || stop "the check is not green"
grep -q '^ENDS_FAULTS_RAN 10 of 10, exit 0' "$F" || stop "not each fault is caught"
grep -q '^ENDS_BUILD_EXIT 0' "$B" || stop "the build is not green"
cd "$T" || stop "no tree"
git add -A
odd=$(git status --short | grep -vE '^[AM]  ')
[ -z "$odd" ] || stop "the index has other states: $odd"
git diff --cached --name-only | grep -E 'wipcheck|airlock-mutants-ends-why' && stop "a check file is staged"
states=()
for name in check faults build; do
  state=$(git for-each-ref --format='%(objectname)' "refs/heads/legion/INFRA-9351.wip-work-peopleendsagain$name" | sed -n 1p)
  [ -n "$state" ] || state=$(grep -hoE '^state [0-9a-f]{40}' "$(last "$name")" "$(last "$name" | sed 's/log$/console/')" | sed -n '1s/state //p')
  [ -n "$state" ] || stop "no snapshot of $name"
  differs=$(git diff --cached --name-only "$state" | grep -vE '(^|/)wipcheck/|airlock-mutants-ends-why')
  [ -z "$differs" ] || stop "the staged files are not those of $name: $differs"
  states+=("$state")
done
python3 -I - "$I/s13-ends.md" "$F" "${states[@]}" <<'E' || stop "the report"
import re, sys
report, faults, check, fault, build = sys.argv[1:]
text = open(report).read()
why = [line for line in open(faults, errors='replace') if line.startswith('WHY: service-end-trade-states-no-actor')]
said = why[0].split('|')[-1].strip()[:200].replace('|', '/') if why else 'caught; see the log'
rows = f'''On the staged tree, whose files are equal to the snapshots of these runs:

| Run | Snapshot | Result |
| --- | --- | --- |
| `peopleendslastcheck` | `07665b3e7bad` | before the actor's statement came back: both vets 0; `api`, `oauth`, `requests`, `cipher-refgen` and four live tests pass |
| `peopleendslastbuild` | `8ed24de2e2b5` | before the actor's statement came back: Bazel 7 of 7 pass, Gazelle changes nothing |
| `peopleendsagaincheck` | `{check[:12]}` | both vets 0; `api`, `oauth` and the four live tests of an end pass |
| `peopleendsagainfaults` | `{fault[:12]}` | 10 of 10 faults caught |
| `peopleendsagainbuild` | `{build[:12]}` | Bazel passes `cipherd_end_route_test`, `api_test`, `oauth_test`; Gazelle changes nothing |'''
rows = rows.replace('On the staged tree, whose files are equal to the snapshots of these runs:', 'The last runs. The staged files are equal to the snapshots of the three `peopleendsagain` runs:')
text, n = re.subn(r'<!-- part6-last-runs -->\nOpen when this was written:[^\n]*', lambda _: rows, text)
text, m = re.subn(r'<!-- part6-actor -->run open', lambda _: said, text)
assert (n, m) == (1, 1), (n, m)
open(report, 'w').write(text)
E
rm -r "$H"
echo "FINISH_STAGED $(git diff --cached --name-only | wc -l) files on $(git rev-parse HEAD)"
git diff --cached --shortstat
