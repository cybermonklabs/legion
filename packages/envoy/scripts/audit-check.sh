#!/usr/bin/env bash
# Build immutable runtime-proof inputs, then run the unchanged driver against head and controls.
# A control is caught only by its declared causal properties, never by an arbitrary nonzero exit.
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

usage() {
	cat <<'EOF'
usage: audit-check.sh build --source-root DIR --head SHA --out DIR [--broker-only]
       audit-check.sh maintenance|locks|schema|previous-release|startup --binaries DIR --driver FILE --control-manifest FILE --out DIR
                      [--previous-broker FILE]

All paths must be absolute. build emits AUDIT_BINARIES, AUDIT_DRIVER,
AUDIT_PREVIOUS_BROKER and AUDIT_CONTROLS. BASELINE_SHA independently names the
merge-base lock/schema baseline; it never replaces the pinned previous image.
DEV_BROKER_POSTGRES_URL overrides BROKER_TEST_DATABASE_URL. --previous-broker is the binary
build extracted from the pinned production image (AUDIT_PREVIOUS_BROKER); without it, a
property that needs the previous serving broker is UNKNOWN. In startup mode it is the
unmodified broker extracted from the rollback image under test, run on head's migrated schema.
Its adjacent manifest and verified source archive are required before startup classification.
Historical administrator authority proves retained routes/schema only, not released no-DDL old-login compatibility.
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

# Keep the image's OCI revision and its git archive together; candidate head is not provenance.
extract_previous_image() { # <checkout> <immutable image> <platform> <out>
	local root="$1" image="$2" platform="$3" out="$4" config revision source tree archive_hash main_hash record container copied=false
	need docker && need git || return 1
	[[ "$image" =~ ^[^[:space:]@]+@sha256:[0-9a-f]{64}$ ]] || { echo 'previous image is not immutable'; return 1; }
	docker pull --platform "$platform" "$image" || return 1
	docker image inspect "$image" >"$out/image.json" || return 1
	if ! jq -e --arg image "$image" --arg platform "$platform" '
		length == 1 and (.[0] |
			(.RepoDigests | index($image)) != null and
			(.Os + "/" + .Architecture) == $platform and
			(.Id | test("^sha256:[0-9a-f]{64}$")) and
			.Config.Labels["org.opencontainers.image.source"] == "https://github.com/cybermonklabs/legion" and
			(.Config.Labels["org.opencontainers.image.revision"] | test("^([0-9a-f]{40}|[0-9a-f]{64})$")))
		' "$out/image.json" >/dev/null; then
		echo 'previous image has no matching platform, immutable identity or source provenance'; return 1
	fi
	config="$(jq -er '.[0].Id' "$out/image.json")" &&
		revision="$(jq -er '.[0].Config.Labels["org.opencontainers.image.revision"]' "$out/image.json")" &&
		source="$(jq -er '.[0].Config.Labels["org.opencontainers.image.source"]' "$out/image.json")" || return 1
	[[ "$(git -C "$root" rev-parse --verify "$revision^{commit}")" == "$revision" ]] || { echo 'previous source revision is not a local commit'; return 1; }
	# Match archiveRelease: retain this release's module, without a checkout or a fetch.
	git -C "$root" archive --format=tar --output="$out/source.tar" "$revision" packages/envoy || return 1
	[[ "$(git get-tar-commit-id <"$out/source.tar")" == "$revision" ]] || { echo 'previous source archive names another revision'; return 1; }
	tree="$(mktemp -d "$out/source.XXXXXX")" || return 1
	tar -xf "$out/source.tar" -C "$tree" || return 1
	archive_hash="$(sha256sum "$out/source.tar")" &&
		main_hash="$(sha256sum "$tree/packages/envoy/cmd/cipherd/main.go")" || return 1
	# Extract from the exact inspected config, not a tag or another platform.
	container="$(docker create --platform "$platform" "$config")" || return 1
	if docker cp "$container:/usr/local/bin/envoy-broker" "$out/broker"; then copied=true; fi
	docker rm -v "$container" || return 1
	[[ "$copied" == true ]] || return 1
	record="$(binary_record "$out/broker" "$tree" "$revision" '[]')" || return 1
	jq -n --argjson binary "$record" --arg image "$image" --arg platform "$platform" --arg config "$config" \
		--arg source "$source" --arg revision "$revision" --arg archive "$out/source.tar" \
		--arg archive_hash "${archive_hash%% *}" --arg main_hash "${main_hash%% *}" \
		'{available:true,image:$image,platform:$platform,image_config:$config,binary:$binary,
		  source:{repository:$source,revision:$revision,archive:{path:$archive,sha256:$archive_hash},main_sha256:$main_hash}}' >"$out/manifest.json"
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
	local driver="" previous="" controls="" patch_file label tree declaration record platform image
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
		if extract_previous_image "$source_root" "$image" "$platform" "$out/previous" >"$out/previous/extract.log" 2>&1; then
			previous="$out/previous/broker"
		else
			jq -n --arg image "$image" --arg platform "$platform" \
				'{available:false,reason:"image extraction or verified source provenance unavailable; see extract.log",image:$image,platform:$platform}' >"$out/previous/manifest.json" || return 1
		fi
	fi
	jq -n --arg head "$head" --arg root "$source_root" --argjson seconds "$((SECONDS-start))" '{head:$head,source_root:$root,seconds:$seconds}' >"$out/build.json" || return 1
	printf 'AUDIT_BINARIES=%s\nAUDIT_DRIVER=%s\nAUDIT_PREVIOUS_BROKER=%s\nAUDIT_CONTROLS=%s\n' "$out/head" "$driver" "$previous" "$controls"
)

# All scenario and control runs use this same event/property runner. A control
# requests only its declared causal/must-pass properties, avoiding repeated 305s
# old-boot runs for unrelated mutants. Head must judge every property of its mode.
run_child() { # <broker> <client> <driver> <label> <out> <source> <test> <properties> <previous broker or "">
	local broker="$1" client="$2" driver="$3" label="$4" out="$5" source="$6" test="$7" properties="$8" previous="$9" work status=0 start=$SECONDS
	mkdir -p "$out" || return 1
	work="$(mktemp -d "${TMPDIR:-/tmp}/audit-child.XXXXXX")" || return 1
	(cd "$SCRIPT_DIR/../cmd/cipherd" && AUDIT_CHILD=1 AUDIT_BROKER="$broker" AUDIT_AGENT_SECRETS="$client" \
		AUDIT_EVIDENCE_FILE="$out/evidence.jsonl" AUDIT_LABEL="$label" AUDIT_SCRIPTS="$SCRIPT_DIR" \
		AUDIT_SOURCE_ROOT="$source" AUDIT_PROPERTIES="$properties" AUDIT_PREVIOUS_BROKER="$previous" \
		go tool test2json -t -p github.com/sjawhar/envoy/cmd/cipherd "$driver" \
		-test.v=test2json -test.run "^$test\$" -test.timeout 15m) >"$work/events.jsonl" 2>"$work/stderr" || status=$?
	jq -c 'select(.Action != "output")' "$work/events.jsonl" >"$out/events.jsonl" || status=3
	CHILD_VERDICT="$(test_verdict "$out/events.jsonl" github.com/sjawhar/envoy/cmd/cipherd "$test")" || CHILD_VERDICT=unknown
	jq -n --arg test "$CHILD_VERDICT" --argjson exit "$status" --argjson seconds "$((SECONDS-start))" '{test:$test,exit:$exit,seconds:$seconds}' >"$out/run.json" || { rm -rf "$work"; return 1; }
	rm -rf "$work"
}

scenario_mode() {
	local mode="$1"; shift
	local binaries="" driver="" controls="" out="" previous="" check test properties
	case "$mode" in
	maintenance) check=c-maintenance-prerequisite; test=TestAuditRuntimeMaintenancePrerequisite; properties=migration-history,serving-boot-skips-concurrent,failed-concurrent-unrecorded,old-boot-during-index,old-boot-lock-observations,invalid-index-retry,work-pool-capacity-auth,work-pool-token-redial,migration-runner-exclusion,migration-runner-idle,migration-runner-backend-disposal ;;
	locks) check=c-ci-multiprocess; test=TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass; properties=cross-release-lock-exclusion,advisory-try-hold-bounded ;;
	schema) check=c-ci-multiprocess-schema; test=TestTheMergeBaseBrokerServesOnTheHeadSchema; properties=merge-base-serves-head-schema ;;
	previous-release) check=c-migration-runtime; test=TestThePreviousReleaseServesOnTheExpandedSchema; properties=previous-release-routes,previous-release-legacy-lifetime ;;
	startup) check=c-process-startup; test=TestAuditRuntimeStartup; properties=serve-runs-no-ddl,serve-takes-no-migration-lock,serve-version-gate,previous-release-compat,rollback-image-compat ;;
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
		if [[ "$status" == PASS ]] && { [[ "$verdict" != pass ]] || ! jq -se 'any(.[]; .case == "scenario-complete" and .status == "PASS")' "$out/head/evidence.jsonl" >/dev/null; }; then status=UNKNOWN; fi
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
	case "$mode" in build) build_mode "$@" ;; maintenance|locks|schema|previous-release|startup) scenario_mode "$mode" "$@" ;; --help|-h) usage ;; *) usage >&2; return 2 ;; esac
}
main "$@"
