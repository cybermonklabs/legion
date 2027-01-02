# Runs inside the Job: the two tests of hidden mentions at the merge, at main below it, and at a newer main.
set -u
cd "$(git rev-parse --show-toplevel)"
T='^(TestAWriterMentionsAnIssueThatTheyDoNotSee|TestAWriterRecordsADecisionByNodesThatTheyDoNotSee)$'
for c in HEAD b9da5401e8382ad02b64c423ffa7b825fe1b7d23 08b9d8fa63ffc6eda9fa5c5af02671c0ea50e1b5; do
	[ $c = HEAD ] || { git fetch -q --depth 1 https://github.com/cybermonklabs/legion $c && git checkout -qf $c || { echo "=== $c not fetched"; continue; }; }
	(cd packages/envoy && go test -tags testhooks -count=3 -v -timeout 15m -run "$T" ./internal/dispatch/refs) > /tmp/out 2>&1
	echo "=== at $(git rev-parse HEAD) exit $?: $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"
	grep -E 'does not exist|\.go:[0-9]+:[0-9]+: ' /tmp/out | sort | uniq -c | cut -c1-260 | head -4
done
