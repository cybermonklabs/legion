python3 -c 'from pathlib import Path
path = Path("packages/envoy/internal/dispatch/identity/passkey.go")
source = path.read_text()
original = "invited: access.PasskeyInvited"
assert source.count(original) == 1
path.write_text(source.replace(original, "invited: access.Listed"))'
git add packages/envoy/internal/dispatch/identity/passkey.go
git diff --cached --check
printf 'CONTROL_TREE=%s\n' "$(git write-tree)"
rc=0
go test -C packages/envoy -tags testhooks -count=1 -p 1 -timeout 8m -v -run '^TestPasskeySignInThroughAListedGroup$' ./cmd/dispatch >"$RUNNER_TEMP/w10-direct-only.log" 2>&1 || rc=$?
cat "$RUNNER_TEMP/w10-direct-only.log"
test "$rc" -eq 1
python3 -c 'import re, sys
from pathlib import Path
receipt = Path(sys.argv[1]).read_text()
case = "TestPasskeySignInThroughAListedGroup"
started = re.findall(r"(?m)^=== RUN\s+(\S+)", receipt)
assert started == [case], started
assert f"--- FAIL: {case} (" in receipt
assert re.search(r"answered 403 .*\"code\":\"NOT_LISTED\".*want 200", receipt)
assert "[build failed]" not in receipt and "--- SKIP:" not in receipt
print("EXPECTED_GROUP_ONLY_REFUSAL")' "$RUNNER_TEMP/w10-direct-only.log"
