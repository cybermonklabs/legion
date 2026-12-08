#!/usr/bin/env bash
# No build or stack: shared parsers, declared controls and captured-document verdicts.
# shellcheck disable=SC2031 # Sourced modes own scratch subshells; this test's work remains unchanged.
# shellcheck disable=SC2016 # Assertions pass jq expressions through check without shell expansion.
set -uo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$script_dir/../../.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/pending-cap-test.XXXXXX")" || exit 1
trap 'rm -rf "$work"' EXIT
# shellcheck source-path=SCRIPTDIR source=pending-cap-check.sh
. "$script_dir/pending-cap-check.sh"
failed=0
check() {
	local title="$1"; shift
	if "$@"; then printf 'PASS: %s\n' "$title"; else printf 'FAIL: %s\n' "$title"; failed=$((failed+1)); fi
}
exit_is() {
	local want="$1" status=0; shift
	"$@" >"$work/stdout" 2>"$work/stderr" || status=$?
	if [[ "$status" != "$want" ]]; then cat "$work/stdout" "$work/stderr"; return 1; fi
}
check 'help exits zero' exit_is 0 bash "$script_dir/pending-cap-check.sh" --help
check 'unknown mode is usage' exit_is 2 bash "$script_dir/pending-cap-check.sh" absent
check 'production requires full merge SHAs' exit_is 2 bash "$script_dir/pending-cap-check.sh" production --merge bad --infra-merge bad --evidence "$work/usage"
# Avoid inheriting any deployment setting from the machine that runs this test.
for key in DISPATCH_URL PENDING_DEPLOY_REPO PENDING_DEPLOY_PROGRAM PENDING_PIN_PATH PENDING_PIN_KEY PENDING_BROKER_NAMESPACE PENDING_BROKER_DEPLOYMENT PENDING_BROKER_CONTAINER PENDING_BROKER_SELECTOR PENDING_LOG_PROJECT PENDING_LOG_BUCKET PENDING_LOG_LOCATION PENDING_LOG_VIEW PENDING_DISPATCH_NAMESPACE PENDING_DISPATCH_CONTAINER; do unset "$key"; done
sha="$(git -C "$root" rev-parse HEAD)" || exit 1
check 'required deployment inputs are refused together' exit_is 2 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --evidence "$work/missing"
check 'each missing deployment input is named' test "$(grep -c 'pending-cap-check: missing' "$work/stderr")" = 9
for patch_file in "$script_dir/testdata/pending-cap-mutants/"*.patch; do
	declaration="$(patch_headers "$patch_file")" || exit 1
	check "patch headers ${patch_file##*/}" jq -e '.check!="" and (.binary=="broker" or .binary=="dispatch") and (.must_fail|length>0)' <<<"$declaration"
	check "patch applies ${patch_file##*/}" git -C "$root" apply --check "$patch_file"
done
cat >"$work/properties.jsonl" <<'EOF'
{"property":"stack-boot","status":"PASS"}
{"property":"corpus-seeded","status":"PASS"}
{"property":"causal","status":"FAIL"}
{"property":"independent","status":"PASS"}
{"property":"scenario-complete","status":"PASS"}
EOF
declaration='{"must_fail":["causal"],"must_pass":["independent"]}'
check 'a causal assertion catches a booted seeded completed control' test "$(control_verdict "$work/properties.jsonl" "$declaration")" = CAUGHT
jq -c 'select(.property!="scenario-complete")' "$work/properties.jsonl" >"$work/incomplete.jsonl"
check 'a startup or unfinished failure never catches a control' test "$(control_verdict "$work/incomplete.jsonl" "$declaration")" = UNKNOWN
check 'a missing causal observation is unknown' test "$(control_verdict "$work/properties.jsonl" '{"must_fail":["absent"],"must_pass":[]}')" = UNKNOWN
# shellcheck disable=SC2034 # Read by ancestry from the sourced harness.
SOURCE_ROOT="$root"
check 'identical commit ancestry uses real git' test "$(ancestry "$sha" "$sha")" = compatible
bun "$PARSER" inventory "$root/packages/envoy/internal/textcheck/pending_readers_test.go" >"$work/inventory.jsonl" || exit 1
check 'inventory expands recordings and behavioral contracts' jq -se 'length>100 and any(.[];.role=="dispatch" and (.tests|length>0)) and any(.[];.member|endswith(".har"))' "$work/inventory.jsonl"
cat >"$work/plans.txt" <<'EOF'
2026-12-08 UTC [123] LOG:  duration: 1.0 ms  plan:
	{
	  "Query Text": "select cr.id from credential_requests cr where cr.approver=$1 limit $2",
	  "Plan": {"Node Type":"Limit","Actual Rows":101,"Shared Hit Blocks":20,"Shared Read Blocks":2}
	}
2026-12-08 UTC [123] LOG:  duration: 1.0 ms  plan:
	{
	  "Query Text": "select cr.id from credential_requests cr where cr.approver=$1 order by cr.created_at desc",
	  "Plan": {"Node Type":"Sort","Actual Rows":251,"Shared Hit Blocks":30,"Shared Read Blocks":2}
	}
EOF
check 'real-process plan parser retains the unbounded causal statement' exit_is 0 bun "$PARSER" plans "$work/plans.txt"
check 'plan blocks come from the top node' jq -se 'length==2 and .[0].shared_blocks==22 and .[0].bounded and (.[1].bounded|not) and .[1].rows==251' "$work/stdout"
printf 'no-record: no record exists\n' >"$work/no-record.txt"
check 'an absent apply record keeps explicit null identities' jq -e '.verdict=="no-record" and .appliedCommit==null and .applyCompletedAt==null' <<<"$(apply_document "$work/no-record.txt")"
check 'fractional apply time starts the window without rounding down' exit_is 0 bun "$PARSER" window 2026-12-08T10:00:00Z 2026-12-08T10:00:00.000001Z 2026-12-08T11:00:00Z
check 'the exact later observation is retained' test "$(cat "$work/stdout")" = 2026-12-08T10:00:00.000001Z
check 'a window ending before apply is invalid evidence' exit_is 1 bun "$PARSER" window 2026-12-08T10:00:00Z 2026-12-08T11:00:00Z 2026-12-08T10:30:00Z
printf 'example:image: registry.example/envoy@sha256:abc\n' >"$work/pin.yaml"
check 'literal namespaced pin keys are read whole' exit_is 0 bun "$PARSER" pin "$work/pin.yaml" example:image
check 'the namespaced pin value is preserved' test "$(cat "$work/stdout")" = registry.example/envoy@sha256:abc
record_id="$(printf 'b%.0s' {1..64})"
printf '<section id="record-%s"><form class="decide"><input name="token" value="must-not-survive"><input name="record" value="%s"><button name="decision" value="approve">Approve</button></form></section><p>151 more pending requests are not shown here; they appear once these are decided.</p>\n' "$record_id" "$record_id" >"$work/approval.html"
check 'approval parser counts record decision forms rather than buttons' exit_is 0 bun "$PARSER" approval "$work/approval.html" "$record_id" "$work/redacted.html"
check 'approval parser retains current card and unshown count' jq -e '.decision_forms==1 and .current_cards==1 and .current_occurrences==1 and .unshown==151' "$work/stdout"
check 'redacted approval HTML omits decision credentials' test "$(grep -c 'must-not-survive' "$work/redacted.html")" = 0
printf '{"verdict":"evidence_failed","violations":[]}\n' >"$work/unjudged.json"
check 'predicate evidence failure cannot catch a control' exit_is 1 predicate_judged "$work/unjudged.json"
printf '{"verdict":"pending","violations":[]}\n' >"$work/unjudged.json"
check 'refused-only evidence cannot catch a telemetry control' exit_is 1 predicate_judged "$work/unjudged.json"
printf '{"verdict":"fail","violations":[{"reason":"rows_mismatch"}]}\n' >"$work/violation.json"
check 'a recorded predicate violation can catch a control' exit_is 0 predicate_judged "$work/violation.json"
export DISPATCH_URL=http://127.0.0.1:1 PENDING_DEPLOY_REPO=example/infra PENDING_DEPLOY_PROGRAM=broker PENDING_PIN_PATH=broker/stack.yaml PENDING_PIN_KEY=example:image
export PENDING_BROKER_NAMESPACE=example PENDING_BROKER_DEPLOYMENT=example-broker PENDING_BROKER_CONTAINER=broker PENDING_BROKER_SELECTOR=app=example-broker
export PENDING_LOG_PROJECT=example PENDING_LOG_BUCKET=example PENDING_LOG_LOCATION=global PENDING_LOG_VIEW=example PENDING_DISPATCH_NAMESPACE=example PENDING_DISPATCH_CONTAINER=dispatch
mkdir -p "$work/captured" "$work/git-bin"
captured="$work/captured"
digest="sha256:$(printf 'a%.0s' {1..64})"; pin="registry.example/envoy@$digest"
printf '%s\n' "$pin" >"$captured/pin.txt"
printf 'applied: production carries the merge. Its appliedCommit is %s. Its apply completed at 2026-12-08T10:00:00Z.\n' "$sha" >"$captured/apply-record.txt"
jq -n --arg sha "$sha" '{commit:$sha,fleet_commit:$sha}' >"$captured/health.json"
jq -n --arg sha "$sha" '{config:{Labels:{"org.opencontainers.image.revision":$sha}}}' >"$captured/image.json"
printf '{"manifests":[]}\n' >"$captured/image-manifest.json"
jq -n --arg pin "$pin" '{metadata:{generation:2},spec:{replicas:2,template:{spec:{containers:[{name:"broker",image:$pin}]}}},status:{observedGeneration:2,updatedReplicas:2,readyReplicas:2}}' >"$captured/deployment.json"
jq -n --arg image "registry.example/envoy@$digest" '{items:[{metadata:{},status:{phase:"Running",containerStatuses:[{name:"broker",imageID:$image,ready:true}]}},{metadata:{deletionTimestamp:"2026-12-08T10:30:00Z"},status:{phase:"Running",containerStatuses:[{name:"broker",imageID:$image,ready:true}]}},{status:{phase:"Failed"}},{status:{phase:"Succeeded"}}]}' >"$captured/pods.json"
printf '{"read_at":"2026-12-08T11:00:00Z","fleet_observed_at":"2026-12-08T10:30:00Z"}\n' >"$captured/window.json"
fixtures="$root/scripts/e2e/lib/testdata/pending-relay-predicate"
cp "$fixtures/captured-json.jsonl" "$captured/dispatch-lines.jsonl"
check 'captured healthy rollout and relay pass' exit_is 0 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/good"
check 'deleting Running pods remain in the rollout evidence' jq -e 'length==2 and any(.[];.deleting)' "$work/good/pods.json"
cp "$fixtures/refused.jsonl" "$captured/dispatch-lines.jsonl"
check 'refused-only production traffic is pending' exit_is 3 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/refused"
cp "$fixtures/legacy-409.jsonl" "$captured/dispatch-lines.jsonl"
jq '.fleet_commit=null' "$captured/health.json" >"$work/next.json" && mv "$work/next.json" "$captured/health.json"
check 'a 409 line fails even beside a pending fleet' exit_is 1 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/conflict"
# Only these two git ancestry queries are adapted: the captured old commit is not in every
# shallow CI clone. Everything else, including identical-commit ancestry above, uses real git.
real_git="$(command -v git)"
{
	printf '#!/usr/bin/env bash\n'
	printf 'old=5f38fc74b966fd82f7a4f125c4661574a24e112e\n'
	cat <<'EOF'
case "${3:-}" in
cat-file) [[ "${5:-}" != "$old^{commit}" ]] || exit 0 ;;
merge-base) [[ "${6:-}" != "$old" ]] || exit 1 ;;
esac
EOF
	printf 'exec %q "$@"\n' "$real_git"
} >"$work/git-bin/git"
chmod 700 "$work/git-bin/git"
cp "$script_dir/testdata/pending-cap-check/pre-paging-health.json" "$captured/health.json"
cp "$fixtures/captured-json.jsonl" "$captured/dispatch-lines.jsonl"
check 'an old Dispatch commit fails production ancestry despite HTTP success' exit_is 1 env PATH="$work/git-bin:$PATH" bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/old-production"
rm "$captured/image.json"
check 'readers writes every member and remains open on an unread image' exit_is 3 env PATH="$work/git-bin:$PATH" bash "$script_dir/pending-cap-check.sh" readers --inventory-source "$root/packages/envoy/internal/textcheck/pending_readers_test.go" --required-commit "$sha" --from-captured "$captured" --evidence "$work/readers"
check 'captured pre-paging Dispatch is incompatible although its health route answered' jq -se 'any(.[];.role=="dispatch") and all(.[]|select(.role=="dispatch");.verdict=="incompatible")' "$work/readers/readers.jsonl"
check 'readers rows equal the single inventory exactly once' jq -se --slurpfile inventory "$work/inventory.jsonl" '([.[].member]|sort)==([$inventory[].member]|sort)' "$work/readers/readers.jsonl"
check 'proof-control matches the committed predicate captures' exit_is 0 bash "$script_dir/pending-cap-check.sh" proof-control --evidence "$work/proof"
if [[ "$failed" != 0 ]]; then printf 'pending-cap-check.test: %s failed\n' "$failed"; exit 1; fi
echo 'pending-cap-check.test: passed'
