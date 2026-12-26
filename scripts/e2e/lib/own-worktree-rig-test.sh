#!/usr/bin/env bash
# The single-node rig's producer against its own judge: ow_process's row is given to the judge as
# the rig writes it, with no field added by hand. The rig's workflow and database reads are stood
# in for; everything the judge reads comes from ow_process itself.
# shellcheck disable=SC2034 # the rig's globals, which it reads from its caller
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
issue=SNAB-1
issue_copy=/state/workspaces/sjawhar/legion-smoke/snab-1
ptoken='test'
# shellcheck source=/dev/null
source "$here/own-worktree-rig.sh"

ow_api() {
  [ "$1" = workflow ] || return 1
  cat <<'EOF'
{"plan": {"tasks": [{"id": "b", "block_id": "SNAB-1/default/b"}]},
 "tasks": [{"id": "b", "attempts": [{"id": "att-1", "launches": [
   {"number": 1, "placement": {"workspace": "worktree", "place_key": "SNAB-1/default/b"}},
   {"number": 2, "placement": {"workspace": "worktree", "place_key": "SNAB-1/default/b"}}]}]}]}
EOF
}
counter_db() { printf '%s\n' '[{"attempt": "att-1", "launch": 2, "pane": "%1"}]'; }
tmux() { printf '4242\n'; }
pgrep() { return 1; }
readlink() { printf '%s\n' "$issue_copy.snab-1-default-b-88d6d808c041"; }
ps() { printf 'Fri Dec 26 00:00:00 2026\n'; }

row=$(ow_process b) || { echo "FAIL: ow_process did not print a row"; exit 1; }
printf 'the row the rig writes: %s\n' "$row"
for field in place place_key; do
  jq -e --arg f "$field" 'has($f) and (.[$f] | type == "string") and (.[$f] != "")' <<<"$row" >/dev/null ||
    { printf 'FAIL: the row holds no %s, so its judge can only answer UNKNOWN\n' "$field"; exit 1; }
done

# The judge reads the row as the rig wrote it, inside the observations the rig assembles.
answer=$(python3 - "$here/own-worktree-judge-test.py" "$row" <<'PY'
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location('jt', sys.argv[1])
jt = importlib.util.module_from_spec(spec)
spec.loader.exec_module(jt)
produced = json.loads(sys.argv[2])
row = jt.placed('tmux')
row['issue_copy'] = '/state/workspaces/sjawhar/legion-smoke/snab-1'
# b's rows take what the rig's producer wrote about where that launch ran: the fixture keeps the
# plan change's own order, which this producer does not speak to.
where = {key: produced[key] for key in ('pod', 'cwd', 'alive', 'place', 'place_key')}
for at in (row['tasks'], row['plan_change']):
    for key, value in at.items():
        if isinstance(value, dict) and value.get('cwd', '').endswith('-88d6d808c041'):
            at[key] = {**value, **where}
print(sorted(jt.judge.placed_failures(row)))
PY
) || { printf 'FAIL: the judge refused the rig row: %s\n' "$answer"; exit 1; }
printf 'the judge on the rig row: %s\n' "$answer"
[ "$answer" = "[]" ] || { printf 'FAIL: the judge answered %s, want no failure\n' "$answer"; exit 1; }
echo "PASS: the rig's producer satisfies its own judge"
