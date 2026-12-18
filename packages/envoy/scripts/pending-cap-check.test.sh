#!/usr/bin/env bash
# No build or real stack: declared controls, structured evidence verdicts, owned
# stack startup failures and captured-document verdicts.
# shellcheck disable=SC2030,SC2031 # Sourced modes own scratch subshells; this test's work remains unchanged.
# shellcheck disable=SC2016 # Assertions pass jq expressions through check without shell expansion.
# shellcheck disable=SC2329 # check runs cases by name; sourced pending-cap-check.sh calls stubs directly or through observe_read and checks kubectl through need.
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
check 'readers requires the compatible-reader source before any deployment read' exit_is 2 env -u PENDING_READER_COMMIT bash "$script_dir/pending-cap-check.sh" readers --inventory-source "$root/packages/envoy/internal/textcheck/pending_readers_test.go" --evidence "$work/no-reader-source"
check 'missing reader source names both supported inputs' grep -q -- '--required-commit SHA or PENDING_READER_COMMIT' "$work/stderr"
check 'readers rejects a malformed required source before any deployment read' exit_is 2 bash "$script_dir/pending-cap-check.sh" readers --required-commit not-a-sha --inventory-source "$root/packages/envoy/internal/textcheck/pending_readers_test.go" --evidence "$work/bad-reader-source"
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
SOURCE_ROOT="$root"
mutant_count="$(mutant_declarations | jq -s length)"
printf 'mutant compile diagnostic\n' >"$work/build.txt"
check 'failed builds print and retain their named diagnostics' exit_is 1 build_failed no-fields build "$work/build.txt"
check 'failed build diagnostics include the operation and original log' bash -c '[[ "$(<"$1")" == *"no-fields build failed"* && "$(<"$1")" == *"mutant compile diagnostic"* && -s "$2" ]]' _ "$work/stderr" "$work/build.txt"
repeat_run() (
	local kind="$1" code=0
	BINARIES="$work/unused-binaries"
	EVIDENCE="$work/repeat-$kind"; mkdir -p "$EVIDENCE"
	printf '{"property":"scenario-complete","status":"PASS"}\n{"property":"causal","status":"FAIL"}\n' >"$EVIDENCE/properties.jsonl"
	printf '{"input":"stale-success.jsonl","exit":0,"verdict":"pass"}\n' >"$EVIDENCE/replay-cases.jsonl"
	printf '{"outcome":"exited","exit_status":1}\n' >"$EVIDENCE/stack-startup.json"
	stack_start() { return 1; }
	if [[ "$kind" == scenario ]]; then scenario all unused unused || code=$?; else positive_controls || code=$?; fi
	[[ "$code" == 3 && ! -s "$EVIDENCE/properties.jsonl" && ! -s "$EVIDENCE/replay-cases.jsonl" && ! -e "$EVIDENCE/stack-startup.json" ]] &&
		[[ "$(control_verdict "$EVIDENCE/properties.jsonl" '{"must_fail":["causal"],"must_pass":[]}')" == UNKNOWN ]]
)
check 'a repeated scenario clears stale properties and replay successes before boot' repeat_run scenario
check 'repeated positive controls clear stale properties and replays before boot' repeat_run positive
incomplete_controls() (
	EVIDENCE="$work/incomplete-controls"; BINARIES="$work/incomplete-binaries"; SOURCE_ROOT="$root"
	mkdir -p "$EVIDENCE" "$BINARIES"
	printf '{"mutants":[]}\n' >"$BINARIES/manifest.json"
	runtime_inputs() { return 0; }
	stack_start() { touch "$work/unexpected-boot"; return 1; }
	controls_mode
)
check 'missing mutants fail before any stack boot' exit_is 1 incomplete_controls
check 'the incomplete manifest never boots a stack' test ! -e "$work/unexpected-boot"
# These stand-ins exercise the shared history and scenario wiring without running million-row SQL.
mkdir -p "$work/history-bin"
cat >"$work/history-bin/requestseed" <<'EOF'
#!/usr/bin/env bash
mode="$1"; shift
jq -cn --arg mode "$mode" --args '{mode:$mode,args:$ARGS.positional}' -- "$@" >>"$HISTORY_COMMANDS"
case "$mode" in
 ask) printf '{"requests":[{"request_id":"fixture-request","record_id":"%064d"}]}\n' 1 ;;
 withdraw) [[ "$HISTORY_DEFECT" != withdraw ]] ;;
 state)
  if [[ "$HISTORY_DEFECT" == pending ]]; then state=pending; else state=cancelled; fi
  jq -cn --arg state "$state" '{requests:[{request_id:"fixture-request",state:$state}]}'
  ;;
 *) exit 1 ;;
esac
EOF
chmod 700 "$work/history-bin/requestseed"
cat >"$work/history-counts.json" <<'EOF'
{"history_rows":1000000,"history_grants":1000000,"history_enrollments":10000,"history_enrollments_used":10000,"grants_per_enrollment_min":100,"grants_per_enrollment_max":100,"additional_stack_enrollments":4,"additional_live_stack_enrollments":3,"measured_viewer_decided":100000,"other_viewer_decided":900000,"expired_grants":1000000,"revoked_grants":500000,"long_lifetime_requests":250000,"invalid_rows":0}
EOF
# shellcheck disable=SC2034 # Read by seed and seed_history from the sourced harness.
history_setup() (
	local defect="$1"
	export HISTORY_DEFECT="$defect" HISTORY_COMMANDS="$work/history-$defect-commands.jsonl"
	WORK="$work/history-$defect"; EVIDENCE="$WORK/evidence"; BINARIES="$work/history-bin"
	AGENT_SECRETS_URL=http://127.0.0.1:1; DEV_STACK_ISSUER_URL=http://127.0.0.1:2; AGENT_SECRETS_APPROVER=viewer@example.com
	mkdir -p "$EVIDENCE"
	: >"$HISTORY_COMMANDS"
	offline_fixture() {
		jq -cn --arg phase seed --args '{phase:$phase,args:$ARGS.positional}' -- "$@" >>"$HISTORY_COMMANDS"
		[[ "$defect" != seed ]]
	}
	broker_sql() {
		local phase
		case "$1" in
		 -c) phase=analyze ;;
		 -At) phase=counts; cat >/dev/null ;;
		 *) phase=template; cat >/dev/null ;;
		esac
		jq -cn --arg phase "$phase" --args '{phase:$phase,args:$ARGS.positional}' -- "$@" >>"$HISTORY_COMMANDS"
		[[ "$defect" != "$phase" ]] || return 1
		if [[ "$phase" == counts ]]; then
			case "$defect" in
			 viewer) jq '.measured_viewer_decided=0' "$work/history-counts.json" ;;
			 grants) jq '.history_grants=999999' "$work/history-counts.json" ;;
			 enrollments) jq '.history_enrollments=9999' "$work/history-counts.json" ;;
			 distribution) jq '.invalid_rows=1' "$work/history-counts.json" ;;
			 *) cat "$work/history-counts.json" ;;
			esac
		fi
	}
	seed_history
)
check 'history setup withdraws a real seed and invokes offline BulkFixture history reconciliation' exit_is 0 history_setup good
check 'history setup uses the measured viewer and one explicit template before loading and counting' jq -se '
 (map(.mode//.phase)==["ask","withdraw","state","template","seed","analyze","counts"]) and
 (.[0].args|index("--count"))!=null and
 (.[1].args==.[2].args) and
 (.[3].args|index("approver=viewer@example.com"))!=null and
 (.[3].args|index("template="+("0"*63)+"1"))!=null and
 .[4].args==["history"]' "$work/history-good-commands.jsonl"
for defect in withdraw pending template seed analyze counts viewer grants enrollments distribution; do
	check "history setup propagates $defect failure" exit_is 1 history_setup "$defect"
done
scenario_history_once() (
	local kind="$1" measured=0
	EVIDENCE="$work/scenario-$kind"; mkdir -p "$EVIDENCE"
	AGENT_SECRETS_APPROVER=viewer@example.com
	: >"$work/scenario-$kind-order"
	stack_start() { printf 'boot\n' >>"$work/scenario-$kind-order"; }
	seed() {
		printf 'seed-%s\n' "$2" >>"$work/scenario-$kind-order"
		[[ "$2" == other ]] || measured=$((measured+$1))
	}
	offline_fixture() { printf 'offline-%s\n' "$1" >>"$work/scenario-$kind-order"; }
	broker_sql() {
		if [[ "$1" == -At ]]; then cat >/dev/null; printf '7\n'
		else printf 'sql\n' >>"$work/scenario-$kind-order"; cat >/dev/null; fi
	}
	seed_history() { printf 'history\n' >>"$work/scenario-$kind-order"; }
	history_corpus() { printf 'history-end\n' >>"$work/scenario-$kind-order"; }
	expected() {
		jq -cn --argjson n "$measured" '[range($n)|tostring]' >"$2"
		jq -cn --argjson n "$measured" --arg who "$AGENT_SECRETS_APPROVER" '
		 [range($n)|{approver:$who,state:(if .<7 then "expired" else "pending" end)}]' >"$WORK/corpus.json"
	}
	tie_boundary() { :; }
	verify_signed_fixture() { :; }
	unmarked() { printf 'read-%s\n' "$2" >>"$work/scenario-$kind-order"; }
	traverse() { :; }
	relays() { :; }
	hidden_scenario() { printf 'hidden\n' >>"$work/scenario-$kind-order"; }
	generation_scenario() { printf 'generation-%s\n' "$1" >>"$work/scenario-$kind-order"; }
	approval_page() { :; }
	script_readers() { :; }
	scenario "$kind" unused unused || return
	jq -Rse 'split("\n")|map(select(length>0))|
	 (map(select(.=="history"))|length)==1 and
	 index("history")<index("read-rows-0-none") and
	 index("read-rows-0-none")<index("seed-1") and
	 index("hidden")!=null and index("generation-false")!=null and .[-1]=="history-end" and
	 map(select(startswith("seed-")))==["seed-other","seed-1","seed-99","seed-100","seed-101","seed-251"] and
	 map(select(startswith("read-rows-")))==[([0,1,99,100,101,251][]|tostring) as $n|
	   "read-rows-"+$n+"-none","read-rows-"+$n+"-states"]' "$work/scenario-$kind-order" >/dev/null
)
check 'run seeds history once before n0 and then reaches every boundary, hidden and generation' scenario_history_once all
check 'capture seeds history once before n0 and then reaches every boundary, hidden and generation' scenario_history_once capture
history_control_selection() (
	EVIDENCE="$work/history-controls"; BINARIES="$work/history-controls-bin"; SOURCE_ROOT="$root"
	mkdir -p "$EVIDENCE" "$BINARIES"
	mutant_declarations | jq -s '{mutants:.}' >"$BINARIES/manifest.json"
	runtime_inputs() { :; }
	scenario() { printf '%s %s\n' "${EVIDENCE##*/}" "$4" >>"$work/history-controls-selection"; return 3; }
	positive_controls() { :; }
	budget_controls() { :; }
	controls_mode
)
check 'plan controls remain unknown until their history-backed scenarios complete' exit_is 3 history_control_selection
check 'every control that runs statement assertions requires the full corpus' bash -c '
 [[ "$(<"$1")" == *"count-before-refuse true"* && "$(<"$1")" == *"legacy-truncate true"* &&
    "$(<"$1")" == *"second-selection-batch true"* && "$(<"$1")" == *"per-candidate-loading true"* &&
    "$(<"$1")" == *"newest-marker-keying true"* && "$(<"$1")" == *"readiness-cached-at-start true"* ]] &&
 [[ "$(wc -l <"$1")" == "$2" && "$(grep -c " true$" "$1")" == "$(( $2 - 1 ))" && "$(<"$1")" == *"cap-complete-method false"* ]]' _ "$work/history-controls-selection" "$mutant_count"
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
printf '{"version":1,"judgments":[{"status":"FAIL","reason":"second selector"}]}\n' >"$work/judged.json"
EVIDENCE="$work"; : >"$EVIDENCE/properties.jsonl"
check 'valid structural evidence is a failed assertion, not an adapter error' judged structural "$work/judged.json"
check 'valid structural failure remains FAIL' jq -se '.[-1].status=="FAIL"' "$EVIDENCE/properties.jsonl"
printf '{"version":1,"judgments":[{"status":"UNKNOWN","reason":"replay changed"}]}\n' >"$work/judged.json"
check 'unknown replay never becomes a failed assertion' exit_is 1 judged replay "$work/judged.json"
printf '{"version":1,"judgments":[]}\n' >"$work/judged.json"
check 'missing judgments remain unknown' exit_is 1 judged missing "$work/judged.json"
printf 'not json\n' >"$work/judged.json"
check 'malformed judgments remain unknown' exit_is 1 judged malformed "$work/judged.json"
# Adapter reports here are deliberately synthetic verdict inputs, not SQL
# measurements. The traversal, judgment and declared-control verdict are real.
second_selection_traversal_control() (
	local defect="$1" served=0 traverse_code=0 declaration verdict expected_verdict
	EVIDENCE="$work/second-selection-$defect"; WORK="$EVIDENCE/work"
	mkdir -p "$WORK" || return 1
	begin_run || return 1
	property stack-boot true
	property corpus-seeded true
	jq -cn '[range(101)|tostring]' >"$WORK/expected.json" || return 1
	broker_get() {
		served=$((served+1)); HTTP=200
		[[ "$served" != 1 || -z "$4" ]] || return 1
		[[ "$served" != 2 || "$4" == second-selection-cursor ]] || return 1
		jq -cn --argjson page "$served" --arg defect "$defect" '
		 {pending:([range(101)|tostring]|if $page==1 then .[:100] else .[100:] end|map({record_id:.})),
		  next_after:(if $page==1 then "second-selection-cursor" else "" end)} |
		 if $defect=="wrong-ids" and $page==2 then .pending[0].record_id="wrong" else . end' >"$1" || return 1
		[[ "$defect" != route ]] || HTTP=500
	}
	trace_begin() { :; }
	trace_end() {
		case "$defect:$served" in
			malformed:2) printf 'not JSON\n' >"$EVIDENCE/$1-call.json" ;;
			empty-judgments:2) printf '{"version":1,"judgments":[]}\n' >"$EVIDENCE/$1-call.json" ;;
			*)
				local status=FAIL reason="structural violation: two completed selectors in one page transaction"
				if [[ "$defect" == all-pass ]]; then
					status=PASS; reason="one completed selector and at most one set-oriented loader"
				elif [[ "$defect" == unknown && "$served" == 2 ]]; then
					status=UNKNOWN; reason="semantic replay mismatch"
				fi
				jq -cn --arg status "$status" --arg reason "$reason" \
					'{version:1,judgments:[{property:"one-selection",status:$status,reason:$reason}]}' >"$EVIDENCE/$1-call.json"
				;;
		esac
	}
	traverse states 100 second-selection "$WORK/expected.json" || traverse_code=$?
	if [[ "$traverse_code" == 0 && "$defect" != unfinished ]]; then property scenario-complete true; fi
	declaration="$(patch_headers "$script_dir/testdata/pending-cap-mutants/second-selection-batch.patch")" || return 1
	verdict="$(control_verdict "$EVIDENCE/properties.jsonl" "$declaration")" || return 1
	printf 'second-selection verdict: case=%s traverse_exit=%s pages=%s verdict=%s\n' "$defect" "$traverse_code" "$served" "$verdict"
	case "$defect" in
		structural)
			expected_verdict=CAUGHT
			[[ "$traverse_code" == 0 && "$served" == 2 ]] || return 1
			jq -se 'any(.[];.property=="explicit-statements" and .status=="FAIL") and
			 all(.[]|select(.property=="explicit-ids" or .property=="explicit-page-bound");.status=="PASS")' "$EVIDENCE/properties.jsonl" >/dev/null || return 1
			;;
		all-pass)
			expected_verdict=MISSED
			[[ "$traverse_code" == 0 && "$served" == 2 ]] || return 1
			jq -se 'all(.[];.status=="PASS")' "$EVIDENCE/properties.jsonl" >/dev/null || return 1
			;;
		unknown|empty-judgments|malformed)
			expected_verdict=UNKNOWN
			[[ "$traverse_code" != 0 && "$served" == 2 ]] || return 1
			jq -se 'any(.[];.property=="explicit-statements" and .status=="UNKNOWN") and
			 all(.[];.property!="scenario-complete")' "$EVIDENCE/properties.jsonl" >/dev/null || return 1
			;;
		wrong-ids)
			expected_verdict=MISSED
			[[ "$traverse_code" == 0 && "$served" == 2 ]] || return 1
			jq -se 'any(.[];.property=="explicit-ids" and .status=="FAIL") and
			 any(.[];.property=="explicit-page-bound" and .status=="PASS")' "$EVIDENCE/properties.jsonl" >/dev/null || return 1
			;;
		route)
			expected_verdict=MISSED
			[[ "$traverse_code" == 0 && "$served" == 1 ]] || return 1
			jq -se 'any(.[];.property=="explicit-page-bound" and .status=="FAIL")' "$EVIDENCE/properties.jsonl" >/dev/null || return 1
			;;
		unfinished)
			expected_verdict=UNKNOWN
			[[ "$traverse_code" == 0 && "$served" == 2 ]] || return 1
			jq -se 'all(.[];.property!="scenario-complete")' "$EVIDENCE/properties.jsonl" >/dev/null || return 1
			;;
		*) return 1 ;;
	esac
	[[ "$verdict" == "$expected_verdict" ]]
)
check 'a structural second selection catches only a correct completed traversal' second_selection_traversal_control structural
for defect in all-pass unknown empty-judgments malformed wrong-ids route unfinished; do
	check "second-selection traversal cannot catch $defect" second_selection_traversal_control "$defect"
done
# A stand-in dev-stack runs as the driver's real child and fails before readiness. Its credentials
# are random for each run, so no fixed string can pass the checks that none of them survives.
boot_stack="$work/boot-stack"; mkdir -p "$boot_stack"
cat >"$boot_stack/dev-stack.sh" <<'EOF'
#!/usr/bin/env bash
echo 'dev-stack: starting broker...' >&2
if [[ "$BOOT_FIXTURE" == hang ]]; then exec sleep 60; fi
echo 'dev-stack: broker exited during startup' >&2
printf '{"level":"ERROR","msg":"open store: fixture startup reason","url":"postgres://broker:%s@127.0.0.1:1/fixture","issued":"%s","key":"%s"}\n' "$BOOT_PASSWORD" "$BOOT_JWT" "$BOOT_KEY" >&2
printf '  export DISPATCH_TOKEN=%s\n' "$BOOT_TOKEN"
printf 'Authorization: Bearer %s\n' "$BOOT_JWT" >&2
printf 'dev-stack: holding %s\n' "$BOOT_TOKEN" >&2
exit 7
EOF
BOOT_TOKEN="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
BOOT_KEY="Kq$(head -c 24 /dev/urandom | base64 | tr '+/' '-_')9"
BOOT_JWT="eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJmaXh0dXJlIn0.$(head -c 32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=')"
BOOT_PASSWORD="pw${RANDOM}x${RANDOM}"
boot_failure_controls() (
	EVIDENCE="$work/boot-controls"; BINARIES="$work/boot-binaries"; SOURCE_ROOT="$root"; SCRIPT_DIR="$boot_stack"
	mkdir -p "$EVIDENCE" "$BINARIES"
	mutant_declarations | jq -s '{mutants:.}' >"$BINARIES/manifest.json"
	runtime_inputs() { :; }
	budget_controls() { :; }
	export BOOT_FIXTURE=exit BOOT_TOKEN BOOT_KEY BOOT_JWT BOOT_PASSWORD
	controls_mode
)
check 'a stack that exits before readiness leaves every control unknown' exit_is 3 boot_failure_controls
check 'the printed startup failure names the observed status and the safe reason' bash -c '
 [[ "$(<"$1")" == *"dev-stack exited with status 7"* && "$(<"$1")" == *"open store: fixture startup reason"* ]]' _ "$work/stderr"
check 'no credential of the failed stack is printed or retained' bash -c '! grep -rqF -e "$1" -e "$2" -e "$3" -e "$4" -- "$5" "$6" "$7"' _ \
	"$BOOT_TOKEN" "$BOOT_KEY" "$BOOT_JWT" "$BOOT_PASSWORD" "$work/boot-controls" "$work/stdout" "$work/stderr"
check 'a startup failure never catches a mutant' jq -se --argjson count "$mutant_count" 'length==$count and all(.[];.verdict=="UNKNOWN" and .exit==3)' "$work/boot-controls/controls/"*/control.json
check 'each failed boot retains its observed status and safe startup lines after cleanup' jq -se --argjson count "$((mutant_count+1))" '
 length==$count and all(.[];.outcome=="exited" and .exit_status==7 and .removed_lines==2 and .redacted_values==4 and
  (.output|index("dev-stack: broker exited during startup"))!=null and any(.output[];contains("open store: fixture startup reason")) and
  all(.output[];test("authorization|^\\s*export\\s";"i")|not))' "$work/boot-controls/controls/"*/stack-startup.json "$work/boot-controls/positive/stack-startup.json"
# shellcheck disable=SC2034 # Read by make_broker_wrapper and stack_start from the sourced harness.
boot_timeout() (
	WORK="$work/boot-timeout"; EVIDENCE="$WORK/evidence"; BINARIES="$work/boot-binaries"; SCRIPT_DIR="$boot_stack"
	mkdir -p "$EVIDENCE"
	export BOOT_FIXTURE=hang
	# The nap the readiness loop takes moves the deadline past, instead of waiting 180 s.
	sleep() { SECONDS=$((SECONDS+180)); }
	STACK_PID=""
	if stack_start unused unused; then return 1; fi
	[[ -z "$STACK_PID" ]] && jq -e '.outcome=="readiness-timeout" and .exit_status==143 and .seconds>=180' "$EVIDENCE/stack-startup.json" >/dev/null
)
check 'a stack that stays unready is stopped, reaped and recorded as a timeout, not an exit' exit_is 0 boot_timeout
# dev-stack.sh runs `broker migrate` with only PATH and the database URL before it
# serves. The wrapper must run the supplied broker's own migrate there, and start
# the capture adapter only when dev-stack starts the serving broker.
wrapper_migrate() (
	WORK="$work/wrapper-migrate"; BINARIES="$WORK/bin"
	mkdir -p "$BINARIES"
	printf '#!/usr/bin/env bash\nprintf "broker %%s\\n" "$*" >>%q\n' "$WORK/calls" >"$WORK/broker"
	printf '#!/usr/bin/env bash\nprintf "adapter %%s\\n" "$*" >>%q\n' "$WORK/calls" >"$BINARIES/pending-cap-driver"
	chmod 700 "$WORK/broker" "$BINARIES/pending-cap-driver"
	make_broker_wrapper "$WORK/broker" || return 1
	env -i PATH="$PATH" BROKER_DATABASE_URL='postgres://127.0.0.1/x' "$WORK/broker-wrapper" migrate || return 1
	[[ "$(cat "$WORK/calls")" == 'broker migrate' ]] || return 1
	: >"$WORK/calls"
	env -i PATH="$PATH" BROKER_DATABASE_URL='postgres://127.0.0.1/x' "$WORK/broker-wrapper" || return 1
	[[ "$(cat "$WORK/calls")" == "adapter -test.run ^TestPendingCapService\$ -test.timeout=0 -broker $WORK/broker "* ]]
)
check "the broker wrapper runs dev-stack's migrate on the supplied broker and serves through the adapter" exit_is 0 wrapper_migrate
# shellcheck disable=SC2034 # Read by ancestry from the sourced harness.
SOURCE_ROOT="$root"
check 'identical commit ancestry uses real git' test "$(ancestry "$sha" "$sha")" = compatible
bun "$PARSER" inventory "$root/packages/envoy/internal/textcheck/pending_readers_test.go" >"$work/inventory.jsonl" || exit 1
check 'inventory expands recordings and behavioral contracts' jq -se 'length>100 and any(.[];.role=="dispatch" and (.tests|length>0)) and any(.[];.member|endswith(".har"))' "$work/inventory.jsonl"
check 'operator procedures retain their actual reader reason and traversal test' jq -se '
 any(.[];.member=="packages/envoy/scripts/judge-check.sh" and .role=="operator-procedure" and
 .required_behavior=="reader: actual listed shell function follows every explicit page before concluding absence" and
 .tests==[{"where":"packages/envoy/scripts/judge-check.test.sh","name":"listed finds a request on page three"}]) and
 all(.[]|select(.member|endswith("approve-a-request.md") or endswith("run-locally.md"));.role=="operator-procedure")' "$work/inventory.jsonl"
window_waits_for_route() (
	local log="$work/route.log" offset child code=0
	printf '%70003s' '' >"$log"
	offset="$(stat -c %s "$log")"
	printf 'msg="dispatch: request" method=GET route=/api/v1/unrelated status=200\n' >>"$log"
	(sleep 0.1; printf 'msg="dispatch: request" method=GET route=/api/v2/credential-requests status=200\n' >>"$log") &
	child=$!
	wait_window "$log" "$offset" "$work/route-window.txt" 'msg="dispatch: request" method=GET route=/api/v2/credential-requests([[:space:]]|$)' || code=$?
	wait "$child" || return 1
	[[ "$code" == 0 ]] && [[ "$(<"$work/route-window.txt")" == 'msg="dispatch: request"'* ]] &&
		grep -q 'route=/api/v2/credential-requests' "$work/route-window.txt"
)
check 'buffered windows keep the exact byte offset and wait for the actual relay route' window_waits_for_route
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
# The tracked capture keeps the raw manifest as opaque .txt bytes, so no JSON formatter can change
# its digest. A receipt directory names it image-manifest.json, as registry-capture writes it.
registry_capture_dir="$script_dir/testdata/pending-cap-check/registry"
registry_fixture="$work/registry-fixture"; mkdir -p "$registry_fixture"
cp "$registry_capture_dir/receipt.json" "$registry_capture_dir/media-type.json" "$registry_capture_dir/platforms.json" "$registry_fixture/"
cp "$registry_capture_dir/image-manifest.txt" "$registry_fixture/image-manifest.json"
pin="$(jq -er .image "$registry_fixture/receipt.json")"
digest="${pin##*@}"
check 'the tracked raw manifest bytes hash to the captured pin digest' test "sha256:$(sha256sum <"$registry_capture_dir/image-manifest.txt" | cut -d' ' -f1)" = "$digest"
check 'the external multi-platform registry capture is bound to its raw manifest and pin' exit_is 0 bun "$PARSER" image "$registry_fixture" "$pin"
check 'both real platforms and only real platform digests are retained' jq -e '
 .platforms==["linux/amd64","linux/arm64"] and (.serving_digests|length)==3 and
 .revision=="60bb598af71ecac915c7eefcfc01cb997814a031" and
 .source=="https://github.com/cybermonklabs/legion"' "$work/stdout"
capture_registry_commands() (
	IMAGE="$pin"; EVIDENCE="$work/registry-command"; export IMAGE EVIDENCE
	local single="${1:-false}" manifest="$registry_fixture/image-manifest.json" hash commands="$work/registry-commands.txt"
	if [[ "$single" == true ]]; then
		EVIDENCE="$work/registry-one-platform"; commands="$work/registry-one-platform-commands.txt"
		manifest="$work/one-platform-manifest.json"
		jq '.manifests|=.[0:2]' "$registry_fixture/image-manifest.json" >"$manifest" || return 1
		hash="$(sha256sum "$manifest")" || return 1
		IMAGE="${pin%@*}@sha256:${hash%% *}"
	fi
	docker() {
		[[ "$1 $2 $3 $4" == "buildx imagetools inspect $IMAGE" ]] || return 1
		printf '%s\n' "$*" >>"$commands"
		case "${5:-} ${6:-}" in
			"--raw ") cat "$manifest" ;;
			'--format {{json .Manifest.MediaType}}') cat "$registry_fixture/media-type.json" ;;
			'--format {{range .Manifest.Manifests}}{{.Platform.OS}}/{{.Platform.Architecture}}{{if .Platform.Variant}}/{{.Platform.Variant}}{{end}} {{end}}')
				if [[ "$single" == true ]]; then printf 'linux/amd64 unknown/unknown \n'
				else printf 'linux/amd64 unknown/unknown linux/arm64 unknown/unknown \n'; fi ;;
			'--format {{json .Image.Config.Labels}}') [[ "$single" == true ]] && jq '.[0].labels' "$registry_fixture/platforms.json" ;;
			'--format {{json (index .Image "linux/amd64").Config.Labels}}') [[ "$single" == false ]] && jq '.[0].labels' "$registry_fixture/platforms.json" ;;
			'--format {{json (index .Image "linux/arm64").Config.Labels}}') [[ "$single" == false ]] && jq '.[1].labels' "$registry_fixture/platforms.json" ;;
			*) return 1 ;;
		esac
	}
	registry_capture
)
check 'registry capture uses the release gate inspection commands without container execution' exit_is 0 capture_registry_commands
check 'registry capture inspects exactly the index, raw bytes, platform list and both real platforms' test "$(wc -l <"$work/registry-commands.txt")" = 5
check 'registry capture preserves the digest-bound raw manifest' cmp "$registry_fixture/image-manifest.json" "$work/registry-command/image-manifest.json"
check 'registry capture handles an index with one real platform and an attestation' exit_is 0 capture_registry_commands true
check 'one-platform registry capture records the real platform and its labels' jq -e --slurpfile platforms "$registry_fixture/platforms.json" '.platforms==[$platforms[0][0]]' "$work/registry-one-platform/receipt.json"
check 'one-platform registry capture inspects labels as one image config' test "$(wc -l <"$work/registry-one-platform-commands.txt")" = 4
check 'registry capture requires an absolute evidence directory' exit_is 2 bash "$script_dir/pending-cap-check.sh" registry-capture --image "$pin" --evidence relative
registry_bad() (
	local defect="$1"
	local dir="$work/registry-$defect"; mkdir -p "$dir"
	cp "$registry_fixture/receipt.json" "$registry_fixture/image-manifest.json" "$registry_fixture/media-type.json" "$registry_fixture/platforms.json" "$dir/"
	case "$defect" in
		missing-platform) jq '.[0:1]' "$dir/platforms.json" >"$dir/next.json" ;;
		missing-label) jq '.[1].labels|=del(.["org.opencontainers.image.revision"])' "$dir/platforms.json" >"$dir/next.json" ;;
		missing-source) jq '.[1].labels|=del(.["org.opencontainers.image.source"])' "$dir/platforms.json" >"$dir/next.json" ;;
		wrong-source) jq '.[1].labels["org.opencontainers.image.source"]="https://github.com/example/foreign"' "$dir/platforms.json" >"$dir/next.json" ;;
		disagree) jq --arg sha "$sha" '.[1].labels["org.opencontainers.image.revision"]=$sha' "$dir/platforms.json" >"$dir/next.json" ;;
		wrong-digest) printf '\n' >>"$dir/image-manifest.json" ;;
		unrelated-image) jq --arg image "registry.example/other@$digest" '.image=$image' "$dir/receipt.json" >"$dir/new-receipt.json" && mv "$dir/new-receipt.json" "$dir/receipt.json" ;;
	esac
	if [[ -f "$dir/next.json" ]]; then
		mv "$dir/next.json" "$dir/platforms.json"
		jq --slurpfile platforms "$dir/platforms.json" '.platforms=$platforms[0]' "$dir/receipt.json" >"$dir/next.json" &&
			mv "$dir/next.json" "$dir/receipt.json" || return 2
	fi
	bun "$PARSER" image "$dir" "$pin"
)
for defect in missing-platform missing-label missing-source wrong-source disagree wrong-digest unrelated-image; do
	check "registry refuses $defect" exit_is 1 registry_bad "$defect"
done
# The rollout below is synthetic. Reuse the captured descriptor bytes but name this test's source
# in each platform's labels; no mutation of the committed capture is presented as a live read.
mkdir -p "$captured/registry"
cp "$registry_fixture/image-manifest.json" "$registry_fixture/media-type.json" "$captured/registry/"
jq --arg sha "$sha" 'map(.labels["org.opencontainers.image.revision"]=$sha)' "$registry_fixture/platforms.json" >"$captured/registry/platforms.json"
jq --slurpfile platforms "$captured/registry/platforms.json" '.platforms=$platforms[0]' "$registry_fixture/receipt.json" >"$captured/registry/receipt.json"
printf '%s\n' "$pin" >"$captured/pin.txt"
printf 'applied: production carries the merge. Its appliedCommit is %s. Its apply completed at 2026-12-08T10:00:00Z.\n' "$sha" >"$captured/apply-record.txt"
jq -n --arg sha "$sha" '{commit:$sha,fleet_commit:$sha}' >"$captured/health.json"
jq -n --arg pin "$pin" '{metadata:{generation:2},spec:{replicas:2,template:{spec:{containers:[{name:"broker",image:$pin}]}}},status:{observedGeneration:2,replicas:2,updatedReplicas:2,readyReplicas:2}}' >"$captured/deployment.json"
jq -n --arg image "registry.example/envoy@$digest" '{items:[{metadata:{},status:{phase:"Running",containerStatuses:[{name:"broker",imageID:$image,ready:true}]}},{metadata:{deletionTimestamp:"2026-12-08T10:30:00Z"},status:{phase:"Running",containerStatuses:[{name:"broker",imageID:$image,ready:true}]}},{status:{phase:"Failed"}},{status:{phase:"Succeeded"}}]}' >"$captured/pods.json"
printf '{"read_at":"2026-12-08T11:00:00Z","fleet_observed_at":"2026-12-08T10:30:00Z"}\n' >"$captured/window.json"
fixtures="$root/scripts/e2e/lib/testdata/pending-relay-predicate"
cp "$fixtures/captured-json.jsonl" "$captured/dispatch-lines.jsonl"
check 'captured healthy rollout and relay pass' exit_is 0 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/good"
check 'deleting Running pods remain in the rollout evidence' jq -e 'length==2 and any(.[];.deleting)' "$work/good/pods.json"
check 'production keeps the immutable registry receipt' cmp "$captured/registry/receipt.json" "$work/good/registry/receipt.json"
jq '.metadata.continue="next-page"' "$captured/pods.json" >"$work/next.json" && mv "$work/next.json" "$captured/pods.json"
check 'a paginated pod list cannot prove the rollout' exit_is 3 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/paginated"
jq 'del(.metadata.continue)' "$captured/pods.json" >"$work/next.json" && mv "$work/next.json" "$captured/pods.json"
jq '.status.replicas=3' "$captured/deployment.json" >"$work/next.json" && mv "$work/next.json" "$captured/deployment.json"
check 'extra status replicas keep the rollout pending' exit_is 3 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/extra-replicas"
jq '.status.replicas=2' "$captured/deployment.json" >"$work/next.json" && mv "$work/next.json" "$captured/deployment.json"
cp "$captured/pods.json" "$work/original-pods.json"
attestation="$(jq -r '.manifests[]|select(.platform.os=="unknown" and .platform.architecture=="unknown")|.digest' "$registry_fixture/image-manifest.json")"; attestation="${attestation%%$'\n'*}"
jq --arg image "registry.example/envoy@$attestation" '.items[0].status.containerStatuses[0].imageID=$image' "$captured/pods.json" >"$work/next.json" && mv "$work/next.json" "$captured/pods.json"
check 'an attestation digest can never be a serving pod image' exit_is 1 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/attestation"
cp "$work/original-pods.json" "$captured/pods.json"
reader_commit="$(
	unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
	git clone -q --shared --no-checkout "$root" "$work/reader-src" || exit 1
	GIT_AUTHOR_NAME=reader GIT_AUTHOR_EMAIL=reader@example.com GIT_AUTHOR_DATE=2000-01-01T00:00:00Z \
		GIT_COMMITTER_NAME=reader GIT_COMMITTER_EMAIL=reader@example.com GIT_COMMITTER_DATE=2000-01-01T00:00:00Z \
		git -C "$work/reader-src" commit-tree 'HEAD^{tree}' -p HEAD -m reader
)" || exit 1
git -C "$work/reader-src" ls-tree -r --name-only "$reader_commit" >"$work/reader-members.txt" || exit 1
check 'the supplied reader source contains every inventoried member' jq -se --rawfile members "$work/reader-members.txt" '
 ($members|split("\n")) as $members | all(.[];.member as $member|$members|index($member)!=null)' "$work/inventory.jsonl"
cp -R "$captured" "$work/reader-captured" || exit 1
jq -n --arg sha "$reader_commit" '{commit:$sha,fleet_commit:$sha}' >"$work/reader-captured/health.json"
jq --arg sha "$reader_commit" 'map(.labels["org.opencontainers.image.revision"]=$sha)' "$registry_fixture/platforms.json" >"$work/reader-captured/registry/platforms.json"
jq --slurpfile platforms "$work/reader-captured/registry/platforms.json" '.platforms=$platforms[0]' "$registry_fixture/receipt.json" >"$work/reader-captured/registry/receipt.json"
check 'the reader environment input supplies an explicit source receipt' exit_is 0 env PENDING_READER_COMMIT="$reader_commit" bash "$script_dir/pending-cap-check.sh" readers --source-root "$work/reader-src" --inventory-source "$root/packages/envoy/internal/textcheck/pending_readers_test.go" --from-captured "$work/reader-captured" --evidence "$work/environment-reader"
check 'the source receipt names the supplied compatible-reader merge rather than cap HEAD' jq -e --arg required "$reader_commit" --arg head "$sha" '.required_commit==$required and .required_commit!=$head and .source=="explicit compatible-reader merge on main"' "$work/environment-reader/reader-source.json"
check 'operator procedures retain released source and actual traversal test in evidence' jq -se --arg sha "$reader_commit" '
 any(.[];.member=="packages/envoy/scripts/judge-check.sh" and .verdict=="operator-procedure" and .source_commit==$sha and
 .tests[0].name=="listed finds a request on page three" and .identity_source=="released source and inventory traversal tests")' "$work/environment-reader/readers.jsonl"
check 'an external receipt can be supplied separately from deployment documents' exit_is 0 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --registry-evidence "$captured/registry" --evidence "$work/separate-registry"
check 'an unrelated registry receipt cannot prove the serving build' exit_is 3 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --registry-evidence "$work/registry-unrelated-image" --evidence "$work/unrelated-registry"
# shellcheck disable=SC2034 # Read by production_mode and registry_proof from the sourced harness.
live_window() (
	CAPTURED=""; EVIDENCE="$work/live-window"; MERGE="$sha"; INFRA_MERGE="$sha"; REGISTRY_EVIDENCE="$captured/registry"
	mkdir -p "$EVIDENCE"
	deployment_documents() {
		cp "$captured/health.json" "$WORK/health.json"
		cp "$captured/pin.txt" "$WORK/pin.txt"
		HEALTH_OBSERVED_AT="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
		printf 'applied: production carries the merge. Its appliedCommit is %s. Its apply completed at %s.\n' "$sha" "$HEALTH_OBSERVED_AT" >"$WORK/apply-record.txt"
	}
	rollout_proof() { sleep 0.02; }
	kubectl() { return 1; }
	gcloud() { printf '[]\n'; }
	production_mode
)
check 'the first live look with no traffic remains pending' exit_is 3 live_window
check 'the first live window ends after the health observation and rollout read' jq -e '.start==.fleet_observed_at and .end>.start' "$work/live-window/window.json"
first_fleet="$(jq -er .fleet_observed_at "$work/live-window/window.json")"
check 'another live look can reuse the first fleet observation directory' exit_is 3 live_window
check 'the first compatible fleet timestamp survives repeated production looks' jq -e --arg first "$first_fleet" '.fleet_observed_at==$first' "$work/live-window/window.json"
cp "$fixtures/refused.jsonl" "$captured/dispatch-lines.jsonl"
check 'refused-only production traffic is pending' exit_is 3 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/refused"
cp "$fixtures/legacy-409.jsonl" "$captured/dispatch-lines.jsonl"
jq '.fleet_commit=null' "$captured/health.json" >"$work/next.json" && mv "$work/next.json" "$captured/health.json"
check 'a 409 line fails even beside a pending fleet' exit_is 1 bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/conflict"
# Only this git ancestry query is adapted: the captured old commit is not in every
# shallow CI clone. Everything else, including identical-commit ancestry above, uses real git.
real_git="$(command -v git)"
{
	printf '#!/usr/bin/env bash\n'
	printf 'old=5f38fc74b966fd82f7a4f125c4661574a24e112e\n'
	cat <<'EOF'
case "${3:-}" in
merge-base) [[ "${6:-}" != "$old" ]] || exit 1 ;;
esac
EOF
	printf 'exec %q "$@"\n' "$real_git"
} >"$work/git-bin/git"
chmod 700 "$work/git-bin/git"
cp "$script_dir/testdata/pending-cap-check/pre-paging-health.json" "$captured/health.json"
cp "$fixtures/captured-json.jsonl" "$captured/dispatch-lines.jsonl"
check 'an old Dispatch commit stays pending despite HTTP success' exit_is 3 env PATH="$work/git-bin:$PATH" bash "$script_dir/pending-cap-check.sh" production --merge "$sha" --infra-merge "$sha" --from-captured "$captured" --evidence "$work/old-production"
mv "$captured/registry" "$work/unavailable-registry"
check 'readers writes every member and remains open on an unread image' exit_is 3 env PATH="$work/git-bin:$PATH" bash "$script_dir/pending-cap-check.sh" readers --inventory-source "$root/packages/envoy/internal/textcheck/pending_readers_test.go" --required-commit "$sha" --from-captured "$captured" --evidence "$work/readers"
check 'captured pre-paging Dispatch is incompatible although its health route answered' jq -se 'any(.[];.role=="dispatch") and all(.[]|select(.role=="dispatch");.verdict=="incompatible")' "$work/readers/readers.jsonl"
check 'readers rows equal the single inventory exactly once' jq -se --slurpfile inventory "$work/inventory.jsonl" '([.[].member]|sort)==([$inventory[].member]|sort)' "$work/readers/readers.jsonl"
check 'proof-control matches the committed predicate captures' exit_is 0 bash "$script_dir/pending-cap-check.sh" proof-control --evidence "$work/proof"
if [[ "$failed" != 0 ]]; then printf 'pending-cap-check.test: %s failed\n' "$failed"; exit 1; fi
echo 'pending-cap-check.test: passed'
