#!/usr/bin/env bash
set -uo pipefail
umask 077

here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
mode=${1:-run}
refuse() { printf 'REFUSED|input|%s\n' "$1"; exit 3; }

case "$mode" in
stage)
	[[ $# == 3 ]] || { printf 'usage: %s stage <source-checkout> <new-stage-directory>\n' "$0" >&2; exit 2; }
	source=$(realpath "$2") || exit 2
	stage=$3
	[[ ! -e $stage ]] || { printf 'stage directory already exists\n' >&2; exit 2; }
	[[ ${CB_RECALL_HEAD_SHA:-} =~ ^[0-9a-f]{40}$ ]] || refuse CB_RECALL_HEAD_SHA
	[[ ${CB_RECALL_MAIN_SHA:-} =~ ^[0-9a-f]{40}$ ]] || refuse CB_RECALL_MAIN_SHA
	[[ $(git -C "$source" rev-parse HEAD) == "$CB_RECALL_HEAD_SHA" ]] || refuse CB_RECALL_HEAD_SHA
	git -C "$source" merge-base --is-ancestor "$CB_RECALL_MAIN_SHA" "$CB_RECALL_HEAD_SHA" || refuse CB_RECALL_MAIN_SHA
	mkdir -m 700 "$stage" || exit 2
	git -C "$source" archive "$CB_RECALL_HEAD_SHA" packages/envoy | tar -x -C "$stage"
	status=(${PIPESTATUS[@]})
	((status[0] == 0 && status[1] == 0)) || exit 2
	api=$stage/packages/envoy/internal/dispatch/api
	cp "$here/api__meaning_recall_check_test.go" "$api/meaning_recall_check_test.go" &&
		cp "$here/meaning_recall_contract_test.go.txt" "$api/meaning_recall_contract_test.go" || exit 2
	printf '%s\n' "$CB_RECALL_HEAD_SHA" >"$stage/recall-head.txt"
	printf '%s\n' "$CB_RECALL_MAIN_SHA" >"$stage/recall-main.txt"
	cat "$here/meaning-recall-check.md" "$here/meaning-recall-check.sh" "$here/api__meaning_recall_check_test.go" "$here/meaning_recall_contract_test.go.txt" | sha256sum >"$stage/recall-version.txt"
	exit 0
	;;
build)
	[[ $# == 2 ]] || { printf 'usage: %s build <stage-directory>\n' "$0" >&2; exit 2; }
	stage=$(realpath "$2") || exit 2
	(cd "$stage/packages/envoy" && GOWORK=off GOFLAGS=-p=2 go test -c -vet=off -tags measure -o "$stage/meaning-recall.test" ./internal/dispatch/api) || exit $?
	sha256sum "$stage/meaning-recall.test" >"$stage/recall-binary.sha256" || exit 2
	exit 0
	;;
contract|observe-contract|run|observe)
	trap 'exit 143' TERM
	trap 'exit 130' INT
	[[ $# == 2 ]] || { printf 'usage: %s run|observe|contract|observe-contract <stage-directory>\n' "$0" >&2; exit 2; }
	stage=$(realpath "$2") || exit 2
	[[ -x $stage/meaning-recall.test && -r $stage/recall-binary.sha256 ]] || exit 2
	binary_line=$(sha256sum "$stage/meaning-recall.test") || exit 2
	[[ $binary_line == "$(cat "$stage/recall-binary.sha256")" ]] || { printf 'ERROR|stale_binary_sha256\n' >&2; exit 2; }
	binary_sha=${binary_line%% *}
	api=$stage/packages/envoy/internal/dispatch/api
	if [[ $mode == contract ]]; then
		(cd "$api" && env -u DISPATCH_TEST_DATABASE_URL -u DISPATCH_TEST_DATABASE_URL_FROM -u LEGION_TEST_PG_DSN \
			"$stage/meaning-recall.test" \
			-test.run '^TestMeaningRecall(RejectsInputsBeforeOpening|RequiredExactNeedsExecutedPath|DiagnosticDoesNotChangeCountedBounds|ReferenceSQLAndSelfAdjustment|RanksTiesByProjectAndID|CountsRowsTiedWithTheHundredth|TimesAStatementOfSeveralSlicesOnce|FloorIncludesItsLimits|FloorAllowsOnlyForRounding|RejectsAReferenceCutShort|TimesAnExactReadWithoutAGraph|ScoresAShortWalk|KeepsTheReasonOfAFailedSearch|PrintsNoScoreOfAReferenceCutShort|HalvesToTen|InterruptedCountedUnitLeavesNoClaim|InterruptedDiagnosticClaimsNoStop|InterruptedReportGivesNoVerdict|InterruptedCheckScoresFinishedForms|InterruptedCheckRepeatsTheKLineScore|SignalBoundsAnUnansweredRollback|CloseWaitsForCancelRequests)$' \
			-test.count=1 -test.parallel=1 -test.timeout=60s)
		exit $?
	fi
	if [[ $mode == observe-contract ]]; then
		(cd "$api" && env -u DISPATCH_TEST_DATABASE_URL -u DISPATCH_TEST_DATABASE_URL_FROM -u LEGION_TEST_PG_DSN \
			"$stage/meaning-recall.test" \
			-test.run '^TestMeaningRecallObservation(CancellationAndUnknown|DeadlineAndSelection|RequiresFortyPrerequisites|RefusesBeforeOpening|InterruptedUnitAndCustody|CancellationCannotCompleteNilWork)$' \
			-test.count=1 -test.parallel=1 -test.timeout=60s)
		exit $?
	fi
	[[ ${CB_RECALL_HEAD_SHA:-} == "$(cat "$stage/recall-head.txt")" ]] || refuse CB_RECALL_HEAD_SHA
	[[ ${CB_RECALL_MAIN_SHA:-} == "$(cat "$stage/recall-main.txt")" ]] || refuse CB_RECALL_MAIN_SHA
	version=$(cat "$here/meaning-recall-check.md" "$here/meaning-recall-check.sh" "$here/api__meaning_recall_check_test.go" "$here/meaning_recall_contract_test.go.txt" | sha256sum)
	[[ $version == "$(cat "$stage/recall-version.txt")" ]] || { printf 'ERROR|stale_staged_version\n' >&2; exit 2; }
	[[ -n ${CB_RECALL_OUT:-} && $CB_RECALL_OUT == /* ]] || refuse CB_RECALL_OUT
	mkdir -p -m 700 "$CB_RECALL_OUT" || exit 2
	if [[ $mode == observe ]]; then
		check=TestMeaningRecallObservationOnMarkedCopy
	else
		check=TestMeaningRecallOnMarkedCopy
	fi
	cd "$api" || exit 2
	exec env -u DISPATCH_TEST_DATABASE_URL -u DISPATCH_TEST_DATABASE_URL_FROM -u LEGION_TEST_PG_DSN \
		CB_RECALL_FILES="$here" CB_RECALL_BINARY_SHA256="$binary_sha" \
		"$stage/meaning-recall.test" -test.run "^$check\$" -test.count=1 -test.parallel=1 -test.timeout=0
	;;
*)
	printf 'usage: %s stage|build|contract|observe-contract|run|observe ...\n' "$0" >&2
	exit 2
	;;
esac
