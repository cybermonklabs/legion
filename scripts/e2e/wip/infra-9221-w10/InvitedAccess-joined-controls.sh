case_name=TestPasskeySignInThroughAListedGroup

run_direct_only_control() {
    local label=$1 path=$2 from=$3 to=$4 line=$5 status=$6 code=$7
    local control_dir control_tree result
    control_dir=$(mktemp -d "${RUNNER_TEMP:?}/w10-${label}.XXXXXX")
    GIT_INDEX_FILE="$control_dir/index" git read-tree "$joined_tree"
    python3 - "$path" "$from" "$to" <<'PY'
from pathlib import Path
import sys

path, old, new = sys.argv[1:]
file = Path(path)
source = file.read_text()
assert source.count(old) == 1, (path, source.count(old))
file.write_text(source.replace(old, new))
PY
    GIT_INDEX_FILE="$control_dir/index" git add -- "$path"
    control_tree=$(GIT_INDEX_FILE="$control_dir/index" git write-tree)
    [[ $control_tree != "$joined_tree" ]]
    [[ $(GIT_INDEX_FILE="$control_dir/index" git diff --cached --name-only "$joined_tree") == "$path" ]]
    GIT_INDEX_FILE="$control_dir/index" git diff --cached --check "$joined_tree"
    printf 'CONTROL_TREE %s %s %s\n' "$label" "$control_tree" "$path"
    result=0
    go test -C packages/envoy -tags testhooks -count=1 -p 1 -timeout 8m -v -run "^${case_name}$" ./cmd/dispatch >"$control_dir/test.log" 2>&1 || result=$?
    cat "$control_dir/test.log"
    reader_git checkout-index -f -- "$path"
    reader_git diff-files --quiet
    [[ $(reader_git write-tree) == "$joined_tree" ]]
    python3 - "$control_dir/test.log" "$label" "$case_name" "$line" "$status" "$code" "$result" <<'PY'
from pathlib import Path
import re
import sys

log, label, case, line, status, code, result = sys.argv[1:]
text = Path(log).read_text()
assert result == "1", (label, result)
starts = re.findall(r"(?m)^=== RUN\s+(\S+)", text)
assert starts == [case], (label, starts)
failures = re.findall(r"(?m)^--- FAIL: (\S+)", text)
assert failures == [case], (label, failures)
assert "[build failed]" not in text and "--- SKIP:" not in text
expected = rf'(?m)^\s+passkey_end_test\.go:{line}: answered {status} \{{"code":"{code}".*want 200'
assert len(re.findall(expected, text)) == 1, label
print(f"EXPECTED_DIRECT_ONLY_REFUSAL {label} {line} {status} {code}")
PY
}

run_direct_only_control login-settlement packages/envoy/internal/dispatch/access/invitations.go \
    'listed, err := PasskeyInvited(ctx, tx, lockedLogin)' 'listed, err := Listed(ctx, tx, lockedLogin)' 79 403 NOT_LISTED
run_direct_only_control session-renewal packages/envoy/internal/dispatch/identity/passkey.go \
    'invited: access.PasskeyInvited' 'invited: access.Listed' 82 401 NO_IDENTITY

run_named_go_cases() {
    local package=$1 prefix=$2
    shift 2
    local match
    match=$(IFS='|'; printf '%s' "$*")
    go test -C packages/envoy -tags testhooks -count=1 -p 1 -parallel 2 -timeout 8m -v -run "^(${match})$" "$package" | tee "$RUNNER_TEMP/${prefix}.log"
    python3 - "$RUNNER_TEMP/${prefix}.log" "$prefix" "$@" <<'PY'
from pathlib import Path
import re
import sys

path, label, *expected = sys.argv[1:]
log = Path(path).read_text()
roots = re.findall(r"(?m)^=== RUN\s+([^/\s]+)\s*$", log)
passed = re.findall(r"(?m)^--- PASS: (\S+)", log)
assert sorted(roots) == sorted(expected), (label, roots)
assert sorted(passed) == sorted(expected), (label, passed)
assert not re.search(r"(?m)^\s*--- (FAIL|SKIP):", log)
print(f"NAMED_CASES_PASS {label} {' '.join(expected)}")
PY
}

run_named_go_cases ./cmd/dispatch group-process "$case_name" TestMaintenanceEndsAWithdrawnGroupSignIn
run_named_go_cases ./internal/dispatch/graphcensus graphcensus TestTheSizingCountsEveryTupleTheWritersAppend
reader_git diff-files --quiet
[[ $(reader_git write-tree) == "$joined_tree" ]]
printf 'FINAL_JOINED_TREE=%s\n' "$joined_tree"
