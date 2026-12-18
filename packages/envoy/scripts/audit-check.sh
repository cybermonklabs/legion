#!/usr/bin/env bash
# Build immutable runtime-proof inputs, then run the unchanged driver against head and controls.
# A control is caught only by its declared causal properties, never by an arbitrary nonzero exit.
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

usage() {
	cat <<'EOF'
usage: audit-check.sh build --source-root DIR --head SHA --out DIR [--broker-only]
       audit-check.sh maintenance|locks|schema --binaries DIR --driver FILE --control-manifest FILE --out DIR
                      [--previous-broker FILE]

All paths must be absolute. build emits AUDIT_BINARIES, AUDIT_DRIVER,
AUDIT_PREVIOUS_BROKER and AUDIT_CONTROLS. BASELINE_SHA independently names the
merge-base lock/schema baseline; it never replaces the pinned previous image. Where
BASELINE_SHA is unset, a scenario takes LEGION_BASE_SHA, the change base a CI leg exports.
DEV_BROKER_POSTGRES_URL overrides BROKER_TEST_DATABASE_URL. --previous-broker is the binary
build extracted from the pinned production image with crane, or else docker
(AUDIT_PREVIOUS_BROKER); without it, a property that needs the previous serving broker is
UNKNOWN.
Exit 0: head properties and causal controls passed; 1: failure; 2: usage; 3: unjudged.
Full builds, two-runner scenarios, controls and >300-second proof run in CI, not an issue pod.
EOF
}

# Require the named test's own terminal event; a package pass proves no test ran.
test_verdict() { # <test2json file> <package> <test>
	jq -sr --arg package "$2" --arg test "$3" '
		[.[] | select(.Package == $package and .Test == $test)
		 | select(.Action == "pass" or .Action == "fail" or .Action == "skip") | .Action]
		| if length == 1 then .[0] else "unknown" end' "$1"
}

# Match the native terminal event to the driver's actual exit, not test2json's
# collapsed failure status. A failed converter or filter leaves no judged run.
child_verdict() { # <test verdict> <driver exit> <converter exit> <filter exit>
	case "$1:$2:$3:$4" in
	pass:0:0:0) echo pass ;;
	fail:1:0:0) echo fail ;;
	*) echo unknown ;;
	esac
}

property_status() { # <evidence file> <label> <property>
	[[ -s "$1" ]] || { echo UNKNOWN; return; }
	jq -sr --arg label "$2" --arg property "$3" '
		[.[] | select(.label == $label and .property == $property)] |
		if length == 0 then "UNKNOWN"
		elif any(.[]; .status == "FAIL") then "FAIL"
		elif all(.[]; .status == "PASS") then "PASS" else "UNKNOWN" end' "$1"
}

# A later panic, skip or unrelated failure is UNKNOWN, even after a causal assertion failed.
control_verdict() { # <evidence> <label> <test verdict> <declaration JSON>
	[[ -s "$1" && ( "$3" == fail || "$3" == pass ) ]] || { echo UNKNOWN; return; }
	jq -sr --arg label "$2" --arg test "$3" --argjson declaration "$4" '
		[.[] | select(.label == $label)] as $rows |
		def status($id):
			[$rows[] | select(.property == $id) | .status] |
			if length == 0 or any(. == "UNKNOWN") then "UNKNOWN"
			elif any(. == "FAIL") then "FAIL" else "PASS" end;
		if ($declaration.must_fail | length) == 0 or
		   ([$rows[] | select(.case == "scenario-complete" and .status == "PASS")] | length) != 1 or
		   any($rows[]; .status == "FAIL" and (.property as $id | $declaration.must_fail | index($id) | not))
		then "UNKNOWN"
		else ([$declaration.must_fail[] | status(.) == "UNKNOWN"] +
		      [$declaration.must_pass[] | status(.) == "UNKNOWN"]) as $missing |
		     if any($missing[]) then "UNKNOWN"
		     elif all($declaration.must_fail[]; status(.) == "FAIL") and
		          all($declaration.must_pass[]; status(.) == "PASS") and $test == "fail"
		     then "PASS" else "FAIL" end
		end' "$1"
}

absolute() { [[ "$2" == /* ]] || { printf 'audit-check: %s must be absolute\n' "$1" >&2; return 2; }; }
need() { command -v "$1" >/dev/null 2>&1 || { printf 'audit-check: needs %s on PATH\n' "$1" >&2; return 2; }; }

binary_record() { # <path> <source root> <head> <flags JSON>
	local hash
	hash="$(sha256sum "$1")" || return 1
	jq -n --arg path "$1" --arg hash "${hash%% *}" --arg root "$2" --arg head "$3" --argjson flags "$4" \
		'{path:$path,sha256:$hash,flags:$flags,source_root:$root,head:$head}'
}
patch_headers() {
	jq -Rn '[inputs | select(startswith("# check: ") or startswith("# must fail: ") or startswith("# must pass: "))] |
		{check: ([.[] | select(startswith("# check: ")) | ltrimstr("# check: ")] | if length == 1 then .[0] else "" end),
		 must_fail: [.[] | select(startswith("# must fail: ")) | ltrimstr("# must fail: ")],
		 must_pass: [.[] | select(startswith("# must pass: ")) | ltrimstr("# must pass: ")]}' <"$1"
}

build_mode() (
	local source_root="" head="" out="" broker_only=false
	while [[ $# -gt 0 ]]; do
		case "$1" in
		--source-root | --head | --out)
			[[ $# -ge 2 ]] || return 2
			case "$1" in --source-root) source_root="$2" ;; --head) head="$2" ;; --out) out="$2" ;; esac
			shift 2 ;;
		--broker-only) broker_only=true; shift ;;
		*) usage >&2; return 2 ;;
		esac
	done
	[[ -n "$source_root" && -n "$head" && -n "$out" && "$head" != *[!a-zA-Z0-9._-]* ]] || { usage >&2; return 2; }
	absolute --source-root "$source_root" && absolute --out "$out" || return 2
	need go && need jq && need sha256sum && need tar && need patch || return 2
	local module="$source_root/packages/envoy" start=$SECONDS work
	[[ -f "$module/go.mod" ]] || { echo 'audit-check: source root has no packages/envoy/go.mod' >&2; return 2; }
	mkdir -p "$out/head" "$out/driver" "$out/previous" "$out/controls" || return 1
	out="$(cd "$out" && pwd -P)"
	source_root="$(cd "$source_root" && pwd -P)"
	module="$source_root/packages/envoy"
	work="$(mktemp -d "${TMPDIR:-/tmp}/audit-build.XXXXXX")" || return 1
	trap 'rm -rf "$work"' EXIT
	export CGO_ENABLED=0 GOWORK=off
	local cache="${GOCACHE:-$(go env GOCACHE)}"
	export GOCACHE="$cache"
	local flags
	flags="$(jq -cn --arg stamp "-X main.buildCommit=$head" '["CGO_ENABLED=0","GOWORK=off","-trimpath","-ldflags",$stamp]')"
	if ! (cd "$module" && go build -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/head/broker" ./cmd/cipherd &&
		go build -trimpath -o "$out/head/agent-secrets" ./cmd/cipher); then return 1; fi
	binary_record "$out/head/broker" "$source_root" "$head" "$flags" >"$work/broker.json" || return 1
	binary_record "$out/head/agent-secrets" "$source_root" "$head" '["CGO_ENABLED=0","GOWORK=off","-trimpath"]' >"$work/client.json" || return 1
	jq -n --arg head "$head" --slurpfile broker "$work/broker.json" --slurpfile client "$work/client.json" \
		'{head:$head,broker:$broker[0],agent_secrets:$client[0]}' >"$out/head/manifest.json" || return 1
	local driver="" previous="" controls="" patch_file label tree declaration record platform image container
	if [[ "$broker_only" == false ]]; then
		driver="$out/driver/cipherd.test"
		if ! (cd "$module" && go test -c -tags multiprocess -o "$driver" ./cmd/cipherd); then return 1; fi
		binary_record "$driver" "$source_root" "$head" '["CGO_ENABLED=0","GOWORK=off","go test -c","-tags","multiprocess"]' >"$out/driver/manifest.json" || return 1
		controls="$out/controls/manifest.json"
		printf '[]\n' >"$controls"
		shopt -s nullglob
		for patch_file in "$module"/scripts/testdata/audit-mutants/*.patch; do
			label="$(basename "$patch_file" .patch)"
			rm -rf -- "$out/controls/$label" && mkdir -p "$out/controls/$label" || return 1
			declaration="$(patch_headers "$patch_file")" || return 1
			if ! jq -e '.check != "" and (.must_fail | length > 0)' <<<"$declaration" >/dev/null; then printf 'audit-check: invalid control header: %s\n' "$patch_file" >&2; return 1; fi
			tree="$work/$label"
			mkdir -p "$tree/packages/envoy" || return 1
			if ! tar -C "$module" --exclude='./internal/cipher/proxyrules/lean/.lake' -cf - . | tar -C "$tree/packages/envoy" -xf -; then return 1; fi
			if ! patch -p1 --batch --forward -d "$tree" -i "$patch_file" >"$out/controls/$label/build.log" 2>&1 ||
				! (cd "$tree/packages/envoy" && go build -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/controls/$label/broker" ./cmd/cipherd) >>"$out/controls/$label/build.log" 2>&1; then
				printf 'audit-check: control %s did not build (not a caught control)\n' "$label" >&2; return 1
			fi
			mv "$tree" "$out/controls/$label/source" || return 1
			record="$(binary_record "$out/controls/$label/broker" "$out/controls/$label/source" "$head" "$flags")" || return 1
			jq --argjson binary "$record" --argjson declaration "$declaration" --arg label "$label" --arg patch "$patch_file" \
				'. + [($declaration + {label:$label,patch:$patch,binary:$binary})]' "$controls" >"$work/controls.json" || return 1
			mv "$work/controls.json" "$controls" || return 1
		done
		image="$(<"$module/scripts/testdata/audit-previous-broker-image")"
		platform="$(go env GOOS)/$(go env GOARCH)"
		local unavailable='neither crane nor docker on PATH'
		if command -v crane >/dev/null 2>&1; then
			# crane reads the image from its registry, so a run with no Docker daemon extracts it too.
			unavailable='crane could not export the image'
			mkdir -p "$work/previous-root" || return 1
			if crane export --platform "$platform" "$image" - 2>"$out/previous/extract.log" |
				tar -xf - -C "$work/previous-root" usr/local/bin/envoy-broker >>"$out/previous/extract.log" 2>&1 &&
				mv "$work/previous-root/usr/local/bin/envoy-broker" "$out/previous/broker"; then previous="$out/previous/broker"; fi
		elif command -v docker >/dev/null 2>&1; then
			unavailable='container runtime or image extraction failed'
			if docker pull --platform "$platform" "$image" >"$out/previous/extract.log" 2>&1 && container="$(docker create --platform "$platform" "$image")"; then
				if docker cp "$container:/usr/local/bin/envoy-broker" "$out/previous/broker" >>"$out/previous/extract.log" 2>&1; then previous="$out/previous/broker"; fi
				docker rm -v "$container" >>"$out/previous/extract.log" 2>&1 || return 1
			fi
		fi
		if [[ -n "$previous" ]]; then
			record="$(binary_record "$previous" "$image" "$head" '[]')" || return 1
			jq -n --argjson binary "$record" --arg image "$image" --arg platform "$platform" '{available:true,image:$image,platform:$platform,binary:$binary}' >"$out/previous/manifest.json"
		else
			jq -n --arg reason "$unavailable" --arg image "$image" --arg platform "$platform" '{available:false,reason:$reason,image:$image,platform:$platform}' >"$out/previous/manifest.json"
		fi || return 1
	fi
	jq -n --arg head "$head" --arg root "$source_root" --argjson seconds "$((SECONDS-start))" '{head:$head,source_root:$root,seconds:$seconds}' >"$out/build.json" || return 1
	printf 'AUDIT_BINARIES=%s\nAUDIT_DRIVER=%s\nAUDIT_PREVIOUS_BROKER=%s\nAUDIT_CONTROLS=%s\n' "$out/head" "$driver" "$previous" "$controls"
)

# A child run whose native verdict is fail or unknown keeps failure.json, read from its full
# test2json stream and its driver's progress rows before the private capture is deleted: the
# first failed test, the file.go:LINE of that test's first Error or Fatal line, and the stage of
# the last progress row. Each is null unless it has its one safe shape, so no Output text,
# stderr, environment, DSN or credential enters the file. The stages are auditStages in
# cmd/cipherd/audit_runtime_maintenance_test.go, and the two lists must stay the same. When jq
# fails, all three are null and filter_exit holds jq's status unless the event filter failed first;
# jq's own message is dropped, since it could quote the stream.
failure_record() { # <full test2json file> <evidence file> <label> <driver exit> <converter exit> <filter exit>
	local rows="$2" record status=0 filter_exit="$6"
	[[ -f "$rows" ]] || rows=/dev/null
	record="$(jq -cn --slurpfile rows "$rows" --arg label "$3" --argjson exit "$4" --argjson converter_exit "$5" --argjson filter_exit "$6" '
		["maintenance-started", "migration-history-target-tests", "serving-boot-target-tests",
		 "failed-concurrent-target-tests", "maintenance-broker-build", "serving-boot-process",
		 "runner-target-build", "two-commands-process", "interrupt-repair-process",
		 "long-build-broker-build", "long-build-process", "disposal-started", "disposal-target-compiled",
		 "disposal-relay-started", "disposal-blocker-held", "disposal-target-started",
		 "disposal-target-blocked", "disposal-relay-armed", "disposal-blocker-released",
		 "disposal-unlock-rows-dropped", "disposal-writer-reached", "disposal-backend-observed",
		 "disposal-outer-cleanup-released", "disposal-runner-exited", "disposal-observed",
		 "work-pool-capacity", "work-pool-redial-target-tests"] as $stages |
		reduce inputs as $event ({test: null, sites: {}};
			if .test != null then .
			elif $event.Action == "fail" and ($event.Test | type) == "string" and $event.Test != "" then .test = $event.Test
			elif $event.Action == "output" and $event.OutputType == "error" and ($event.Test | type) == "string" and
			     ($event.Output | type) == "string" and (.sites | has($event.Test) | not)
			then .sites[$event.Test] = ([$event.Output | capture("^ +(?<token>\\S+?):(\\s|$)") | .token] | first)
			else . end) |
		(.test | if type == "string" and test("^[A-Za-z0-9_]+(/[A-Za-z0-9_.#-]+)*$") then . else null end) as $test |
		{first_failed_test: $test,
		 source_site: (if $test == null then null else .sites[$test] end |
			if type == "string" and test("^[A-Za-z0-9_./-]+\\.go:[0-9]+$") then . else null end),
		 stage: ([$rows[] | select(.label == $label and .property == "" and .case == "progress" and .status == "PASS") |
			.observed | if type == "object" then .stage else null end] | last | if IN($stages[]) then . else null end),
		 exit: $exit, converter_exit: $converter_exit, filter_exit: $filter_exit}' "$1" 2>/dev/null)" || status=$?
	if [[ "$status" == 0 ]]; then printf '%s\n' "$record"; return; fi
	[[ "$filter_exit" != 0 ]] || filter_exit="$status"
	printf '{"first_failed_test":null,"source_site":null,"stage":null,"exit":%d,"converter_exit":%d,"filter_exit":%d}\n' "$4" "$5" "$filter_exit"
}

# All scenario and control runs use this same event/property runner. A control
# requests only its declared causal/must-pass properties, avoiding repeated 305s
# old-boot runs for unrelated mutants. Head must judge every property of its mode.
run_child() { # <broker> <client> <driver> <label> <out> <source> <test> <properties> <previous broker or "">
	local broker="$1" client="$2" driver="$3" label="$4" out="$5" source="$6" test="$7" properties="$8" previous="$9" work filter_status=0 native line cleanup_failed=false start=$SECONDS
	local -a pipeline_status
	mkdir -p "$out" && rm -f -- "$out/failure.json" || return 1
	work="$(mktemp -d "${TMPDIR:-/tmp}/audit-child.XXXXXX")" || return 1
	(cd "$SCRIPT_DIR/../cmd/cipherd" && AUDIT_CHILD=1 AUDIT_BROKER="$broker" AUDIT_AGENT_SECRETS="$client" \
		AUDIT_EVIDENCE_FILE="$out/evidence.jsonl" AUDIT_LABEL="$label" AUDIT_SCRIPTS="$SCRIPT_DIR" \
		AUDIT_SOURCE_ROOT="$source" AUDIT_PROPERTIES="$properties" AUDIT_PREVIOUS_BROKER="$previous" \
		"$driver" -test.v=test2json -test.run "^$test\$" -test.timeout 15m) 2>"$work/stderr" |
		go tool test2json -t -p github.com/sjawhar/envoy/cmd/cipherd >"$work/events.jsonl" 2>"$work/converter-stderr"
	pipeline_status=("${PIPESTATUS[@]}")
	jq -c 'select(.Action != "output")' "$work/events.jsonl" >"$out/events.jsonl" || filter_status=$?
	native="$(test_verdict "$out/events.jsonl" github.com/sjawhar/envoy/cmd/cipherd "$test")" || native=unknown
	CHILD_VERDICT="$(child_verdict "$native" "${pipeline_status[0]}" "${pipeline_status[1]}" "$filter_status")"
	# cmdtest keeps an existing test failure's exit 1 even if its own final
	# cleanup fails. That independent failure cannot catch a causal control.
	while IFS= read -r line; do
		case "$line" in "cmdtest: remove the tests' binaries:"*) cleanup_failed=true ;; esac
	done <"$work/stderr"
	# The native test2json mode can merge stderr into the output event stream.
	local cleanup_output
	cleanup_output="$(jq -nr --arg prefix "cmdtest: remove the tests' binaries:" \
		'any(inputs; .Action == "output" and ((.Output // "") | startswith($prefix)))' "$work/events.jsonl")" || CHILD_VERDICT=unknown
	if [[ "$cleanup_output" == true ]]; then cleanup_failed=true; fi
	if [[ "$cleanup_failed" == true ]]; then CHILD_VERDICT=unknown; fi
	case "$native" in
	fail | unknown)
		failure_record "$work/events.jsonl" "$out/evidence.jsonl" "$label" "${pipeline_status[0]}" "${pipeline_status[1]}" "$filter_status" >"$out/failure.json" ||
			echo 'audit-check: failure.json was not written' >&2 ;;
	esac
	jq -n --arg test "$CHILD_VERDICT" --arg native "$native" --argjson exit "${pipeline_status[0]}" \
		--argjson converter_exit "${pipeline_status[1]}" --argjson filter_exit "$filter_status" --argjson cleanup_failed "$cleanup_failed" --argjson seconds "$((SECONDS-start))" \
		'{test:$test,native_test:$native,exit:$exit,converter_exit:$converter_exit,filter_exit:$filter_exit,cleanup_failed:$cleanup_failed,seconds:$seconds}' >"$out/run.json" || { rm -rf "$work"; return 1; }
	rm -rf "$work"
}

scenario_mode() {
	local mode="$1"; shift
	local binaries="" driver="" controls="" out="" previous="" check test properties
	case "$mode" in
	maintenance) check=c-maintenance-prerequisite; test=TestAuditRuntimeMaintenancePrerequisite; properties=migration-history,serving-boot-skips-concurrent,failed-concurrent-unrecorded,old-boot-during-index,old-boot-lock-observations,invalid-index-retry,work-pool-capacity-auth,work-pool-token-redial,migration-runner-exclusion,migration-runner-idle,migration-runner-backend-disposal,closed-set-boot-lock,closed-set-boot-release,closed-set-recheck,closed-set-builder-exclusion,closed-set-idle-retry,old-boot-progress-unrelated-build,runner-lock-order ;;
	locks) check=c-ci-multiprocess; test=TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass; properties=cross-release-lock-exclusion,advisory-try-hold-bounded ;;
	schema) check=c-ci-multiprocess-schema; test=TestTheMergeBaseBrokerServesOnTheHeadSchema; properties=merge-base-serves-head-schema ;;
	*) return 2 ;;
	esac
	while [[ $# -gt 0 ]]; do
		[[ $# -ge 2 ]] || { usage >&2; return 2; }
		case "$1" in --binaries) binaries="$2" ;; --driver) driver="$2" ;; --control-manifest) controls="$2" ;; --out) out="$2" ;; --previous-broker) previous="$2" ;; *) usage >&2; return 2 ;; esac
		shift 2
	done
	absolute --binaries "$binaries" && absolute --driver "$driver" && absolute --out "$out" || return 2
	[[ -z "$controls" ]] || absolute --control-manifest "$controls" || return 2
	[[ -z "$previous" ]] || absolute --previous-broker "$previous" || return 2
	need go && need jq || return 2
	mkdir -p "$out" || return 1
	out="$(cd "$out" && pwd -P)"
	if [[ -n "${DEV_BROKER_POSTGRES_URL:-}" ]]; then export BROKER_TEST_DATABASE_URL="$DEV_BROKER_POSTGRES_URL"; fi
	# The children's merge-base builds (internal/testbaseline) read BASELINE_SHA alone.
	if [[ -z "${BASELINE_SHA:-}" && -n "${LEGION_BASE_SHA:-}" ]]; then export BASELINE_SHA="$LEGION_BASE_SHA"; fi
	local property head broker client source verdict status failure=0 unknown=0 head_ok=true
	if [[ ! -s "$binaries/manifest.json" || ! -x "$driver" || -z "${BROKER_TEST_DATABASE_URL:-}" || -z "${BASELINE_SHA:-}" ]]; then echo 'UNKNOWN: manifest, driver, database or BASELINE_SHA missing'; return 3; fi
	head="$(jq -er .head "$binaries/manifest.json")" && broker="$(jq -er .broker.path "$binaries/manifest.json")" && client="$(jq -er .agent_secrets.path "$binaries/manifest.json")" && source="$(jq -er .broker.source_root "$binaries/manifest.json")" || return 3
	if [[ ! -x "$broker" || ! -x "$client" || ! -d "$source/packages/envoy" ]]; then echo 'UNKNOWN: tested binary/source missing'; return 3; fi
	run_child "$broker" "$client" "$driver" head "$out/head" "$source" "$test" "$properties" "$previous" || return 3
	verdict="$CHILD_VERDICT"
	local -a required
	IFS=, read -r -a required <<<"$properties"
	for property in "${required[@]}"; do
		status="$(property_status "$out/head/evidence.jsonl" head "$property")" || status=UNKNOWN
		if [[ "$verdict" == unknown ]]; then status=UNKNOWN
		elif [[ "$status" == PASS ]] && { [[ "$verdict" != pass ]] || ! jq -se 'any(.[]; .case == "scenario-complete" and .status == "PASS")' "$out/head/evidence.jsonl" >/dev/null; }; then status=UNKNOWN; fi
		printf '%s: head %s (test=%s)\n' "$status" "$property" "$verdict"
		case "$status" in FAIL) failure=1; head_ok=false ;; UNKNOWN) unknown=1; head_ok=false ;; esac
	done
	if [[ -z "$controls" ]] || ! jq -e 'type == "array"' "$controls" >/dev/null 2>&1; then echo 'UNKNOWN: required control manifest missing'; unknown=1
	else
		local control label control_broker caught expectation control_status selected count=0
		while IFS= read -r control; do
			count=$((count+1))
			label="$(jq -r .label <<<"$control")"
			control_broker="$(jq -r .binary.path <<<"$control")"
			source="$(jq -r .binary.source_root <<<"$control")"
			selected="$(jq -r '(.must_fail + .must_pass | unique) | join(",")' <<<"$control")"
			if [[ ! "$label" =~ ^[a-zA-Z0-9._-]+$ || "$control_broker" != /* || ! -x "$control_broker" || ! -d "$source/packages/envoy" || "$head_ok" != true ]]; then printf 'UNKNOWN: control %s (head unjudged or target missing)\n' "$label"; unknown=1; continue; fi
			run_child "$control_broker" "$client" "$driver" "control:$label" "$out/controls/$label" "$source" "$test" "$selected" "$previous" || { unknown=1; continue; }
			status="$(control_verdict "$out/controls/$label/evidence.jsonl" "control:$label" "$CHILD_VERDICT" "$control")" || status=UNKNOWN
			caught=false
			case "$status" in PASS) caught=true ;; FAIL) failure=1 ;; *) unknown=1 ;; esac
			for expectation in must_fail must_pass; do
				while IFS= read -r property; do
					control_status="$(property_status "$out/controls/$label/evidence.jsonl" "control:$label" "$property")" || control_status=UNKNOWN
					printf '%s: control:%s %s (required %s; test=%s)\n' "$control_status" "$label" "$property" "$expectation" "$CHILD_VERDICT"
				done < <(jq -r --arg expectation "$expectation" '.[$expectation][]' <<<"$control")
			done
			printf '%s: control %s caught=%s\n' "$status" "$label" "$caught"
			jq -n --argjson declaration "$control" --argjson caught "$caught" '{declaration:$declaration,caught:$caught}' >"$out/controls/$label/control.json"
		done < <(jq -c --arg check "$check" '.[] | select(.check == $check)' "$controls")
		if [[ "$count" == 0 && "$mode" != schema ]]; then printf 'UNKNOWN: no %s control in manifest\n' "$check"; unknown=1; fi
	fi
	printf '\nresult %s\nexpected: every head property PASS; causal controls caught\nobserved: head test=%s; evidence=%s/head/evidence.jsonl\ncontrol: %s\nhead: %s\nBASELINE_SHA: %s\n' "$check" "$verdict" "$out" "$controls" "$head" "$BASELINE_SHA"
	jq -n --arg head "$head" --arg baseline "$BASELINE_SHA" --argjson failure "$failure" --argjson unknown "$unknown" '{head:$head,baseline:$baseline,failure:$failure,unknown:$unknown}' >"$out/result.json"
	[[ "$failure" == 0 ]] || return 1
	[[ "$unknown" == 0 ]] || return 3
}
main() {
	[[ $# -gt 0 ]] || { usage >&2; return 2; }
	local mode="$1"; shift
	case "$mode" in build) build_mode "$@" ;; maintenance|locks|schema) scenario_mode "$mode" "$@" ;; --help|-h) usage ;; *) usage >&2; return 2 ;; esac
}
main "$@"
