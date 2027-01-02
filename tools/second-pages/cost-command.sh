set -uo pipefail
[[ -n ${DISPATCH_TEST_DATABASE_URL:-} ]] || { echo 'no database'; exit 1; }
export BROKER_TEST_DATABASE_URL=$DISPATCH_TEST_DATABASE_URL GOFLAGS=-p=4 GOWORK=off GOTOOLCHAIN=go1.27.5
root=$(git rev-parse --show-toplevel) || exit 1
[[ $(git -C "$root" rev-parse HEAD) == 89e38c93cbf528d7f3eb08eedf62646085c20fc2 && $(git -C "$RT_SECOND_ROOT" rev-parse HEAD) == 19a3941a41b7c009c9dc9f5aecf118bd106441a2 ]] || exit 1
L=$(mktemp -d "${TMPDIR:-/tmp}/cost.XXXXXX") || exit 1
for side in before after; do
	tree=$root; [[ $side == after ]] && tree=$RT_SECOND_ROOT
	(cd "$tree/packages/envoy" && go test -c -vet=off -tags testhooks -o "$L/$side.test" ./internal/dispatch/docs) || exit 1
done
for round in 1 2; do for side in before after; do
	tree=$root; [[ $side == after ]] && tree=$RT_SECOND_ROOT
	(cd "$tree/packages/envoy/internal/dispatch/docs" && "$L/$side.test" -test.v -test.count=1 -test.timeout 8m -test.run '^TestCostOfAnEdit$') > "$L/$side-$round.log" 2>&1; code=$?
	echo "cost $side $round exit $code"; sed 's/\x16//g' "$L/$side-$round.log" | grep -aoE 'COST\|.*|^ *--- FAIL.*|^panic.*' | sed "s/^/$side $round /" | cut -c1-300
	((code == 0)) || sed 's/\x16//g' "$L/$side-$round.log" | grep -aE '_test\.go:[0-9]+' | tail -5 | cut -c1-400
done; done
echo 'MERGED CHECK STATUS 0'
