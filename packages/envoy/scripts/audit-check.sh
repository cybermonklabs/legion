#!/usr/bin/env bash
# Build immutable runtime-proof inputs, then run the unchanged driver against head and controls.
# A control is caught only by its declared causal properties, never by an arbitrary nonzero exit.
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

usage() {
	cat <<'EOF'
usage: audit-check.sh build --source-root DIR --head SHA --out DIR [--broker-only]
                           [--integration-base SHA] [--checks CHECK[,CHECK...]]
                           [--part PART, with --checks c-reader-resources alone]
       audit-check.sh maintenance|locks|schema|judged|writer|redaction|facts|backfill|generation-lock|partitions|export|export-large|reader-resources
                      --binaries DIR --driver FILE --out DIR
                      [--control-manifest FILE] [--previous-broker FILE]
                      [--writer-catalog FILE] [--compat-base FILE] [--compat-previous FILE]
                      [--capture-baseline DIR] [--part PART, reader-resources alone]
       audit-check.sh architecture --binaries DIR --out DIR
                      [--driver FILE] [--control-manifest FILE] [--previous-broker FILE]

All paths must be absolute. build emits AUDIT_BINARIES, AUDIT_DRIVER,
AUDIT_PREVIOUS_BROKER and AUDIT_CONTROLS. BASELINE_SHA independently names the
merge-base lock/schema baseline; it never replaces the pinned previous image. Where
BASELINE_SHA is unset, a scenario takes LEGION_BASE_SHA, the change base a CI leg exports.
DEV_BROKER_POSTGRES_URL overrides BROKER_TEST_DATABASE_URL. --previous-broker names
the broker extracted from the pinned production image with crane, or else docker. A property that needs a
missing previous serving broker is UNKNOWN.
writer and backfill capture the integration base and pinned previous image when
captures are not supplied, once per build into the build's captures directory, and
reuse a capture there only when it holds this run's release, inventory, catalog and
driver provenance; only they take --writer-catalog, --compat-base and
--compat-previous. build --integration-base selects the integration-base source
explicitly. build records with git each release's producer inventory files
(everyAuditRow): the integration base's at its commit and the pinned image's at the
commit its org.opencontainers.image.revision label names, then each file of main's
first-parent line and the head's; the driver holds the capture to the first that
declares everyAuditRow. A release whose files git cannot read is UNKNOWN. --capture-baseline is
writer's alone: capture-only writer runs the real producers without head-only
assertions or controls, held to the inventory its binary manifest records.
build --checks builds and declares only the controls whose `# check:` header the list
names, and every control without it; a scenario but schema whose check has no control in
the manifest is UNKNOWN. A --checks list of export, export-large and reader-resources checks
alone also skips what only other modes read: the source-invariant test, the architecture
inputs, the previous serving broker's extraction and the release captures.
backfill runs psql, pg_dump and pg_restore of the server's PostgreSQL major version: in a
container of the image of the container AUDIT_PG_SERVICE_CONTAINER names, or else from PATH.
architecture needs no database, BASELINE_SHA or previous broker. It runs the unchanged
architecture-check binary and its test binary's coverage helper, which a full build
makes from the head with the go list package inventory, and takes the driver and the
control manifest that the head manifest names when they are not given.
export, export-large and reader-resources run real brokers, and the reader processes they
measure, in Docker containers; their contained rigs reach PostgreSQL directly at the service
container AUDIT_PG_SERVICE_CONTAINER names. Their children's hang guard is longer than the
other modes' 15 minutes: 30 minutes for export and each reader-resources run, 60 for
export-large.
reader-resources runs its head as five groups (fixtures, source-failures, orphans,
connections, judged), each one head run of the unchanged driver with its own properties,
terminal event and scenario-complete. A property is FAIL when any group that lists it
failed it, PASS only when every such group passed it, and UNKNOWN otherwise; its controls
run only after every head property passed.
--part PART, one of fixtures-a, fixtures-b, fixtures-c and lifecycle, runs reader-resources
in parts on runners of their own: build --checks c-reader-resources --part PART makes only
that part's controls and names the part in its head manifest, and reader-resources --part
PART runs that part's whole head groups, then its controls, and takes only a build of that
part. Without --part, build and reader-resources make and run every group and every control
in one run, and reader-resources takes only a full build. Each c-reader-resources control is
in exactly one part, whose head groups list every property it declares but
seed-fault-observed; a build that makes those controls refuses any other allocation.
Exit 0: head properties and causal controls passed; 1: failure; 2: usage; 3: unjudged.
Full builds, real-process scenarios and controls run in CI, not an issue pod.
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

# The status of a property in one head run: property_status, with PASS dropped to UNKNOWN
# unless that run's named test passed and the run recorded its own scenario-complete PASS.
head_property_status() { # <evidence file> <test verdict> <property>
	local status
	status="$(property_status "$1" head "$3")" || status=UNKNOWN
	if [[ "$status" == PASS ]] && { [[ "$2" != pass ]] || ! jq -se 'any(.[]; .case == "scenario-complete" and .status == "PASS")' "$1" >/dev/null 2>&1; }; then status=UNKNOWN; fi
	printf '%s\n' "$status"
}

# A property several head groups list: FAIL when any group says FAIL, PASS only when every
# group says PASS, UNKNOWN otherwise, and UNKNOWN when no group judged it.
aggregate_status() { # <status>...
	local status result=PASS
	[[ $# -gt 0 ]] || { echo UNKNOWN; return; }
	for status in "$@"; do
		case "$status" in FAIL) echo FAIL; return ;; PASS) ;; *) result=UNKNOWN ;; esac
	done
	echo "$result"
}

# group_properties prints the union of the groups' property lists, comma-separated: each property
# once, in the order it first appears.
group_properties() { # <name>=<properties>...
	local group property joined=""
	local -a listed
	local -A seen=()
	for group in "$@"; do
		IFS=, read -r -a listed <<<"${group#*=}"
		for property in "${listed[@]}"; do
			[[ -z "${seen[$property]:-}" ]] || continue
			seen[$property]=1
			joined="${joined:+$joined,}$property"
		done
	done
	printf '%s\n' "$joined"
}

# reader_groups prints the reader-resources head groups, `<name>=<properties>` one per line, in the
# order a run runs them. The 19 full 60-second export rounds of the head do not fit one child, so
# each family runs as a head group of its own (TestAuditResourceGroupsRunOneFamilyEach).
reader_groups() {
	printf '%s\n' \
		fixtures=container-isolation,native-piece-bound,rss-delta,replay-reference-bytes,rewind-same-portal,one-selection-per-row,continuity-check,no-source-during-output,deep-malformed-refused,backend-resource-observations,source-xact-within-premise,source-xact-no-xid,archive-v1-immutable,verifier-process-bound,ordinary-releases-continue,native-source-contract \
		source-failures=source-error-no-progress,uncertain-connection-discarded,native-cancellation-observed,source-xact-within-premise,source-xact-no-xid \
		orphans=idle-orphan-bounded,orphan-cleanup,orphan-no-eligibility-delay,backend-resource-observations,source-xact-within-premise,source-xact-no-xid \
		connections=work-connection-release,work-pool-no-fallback,admitted-burst,source-xact-within-premise,source-xact-no-xid \
		judged=judged-large-reference,source-xact-within-premise,source-xact-no-xid
}

# reader_parts prints the reader-resources parts, `<part> <head groups> <control labels>` one per
# line, the groups and the labels comma-separated: the one allocation that build --part and
# reader-resources --part both read. A part runs each of its head groups whole and then each of its
# controls, on a runner of its own, and the parts together run every group and every
# c-reader-resources control (reader_parts_refusal). The allocation evens out the serial seconds
# each head group and control took in CI (packages/envoy/scripts/README.md).
reader_parts() {
	printf '%s\n' \
		'fixtures-a fixtures resources-absolute-off-by-one,resources-bounded-accumulation,resources-whole-native,resources-header-count' \
		'fixtures-b fixtures resources-backfill-join,resources-close-each-window,resources-held-source-output,resources-no-scroll,resources-reselect-on-replay,resources-replay-bytes' \
		'fixtures-c fixtures resources-run-replay-reselect,resources-run-stored-size,resources-text-hex-row,resources-deep-malformed' \
		'lifecycle source-failures,orphans,connections,judged resources-advance-source-error,resources-cancel-without-rollback,resources-return-uncertain,resources-omit-idle-bound'
}

# reader_part_groups prints the head groups a part runs, as reader_groups prints them and in its
# order, and every group when no part is named. It fails for a name that is no part.
reader_part_groups() { # [part]
	local part="${1:-}" name groups controls group
	if [[ -z "$part" ]]; then reader_groups; return; fi
	while read -r name groups controls; do
		[[ "$name" == "$part" ]] || continue
		while IFS= read -r group; do
			if [[ ",$groups," == *",${group%%=*},"* ]]; then printf '%s\n' "$group"; fi
		done < <(reader_groups)
		return 0
	done < <(reader_parts)
	return 1
}

# reader_part_controls prints the control labels a part runs, one per line, and every part's when
# no part is named. It fails for a name that is no part.
reader_part_controls() { # [part]
	local part="${1:-}" name groups controls found=false
	while read -r name groups controls; do
		[[ -z "$part" || "$name" == "$part" ]] || continue
		found=true
		tr , '\n' <<<"$controls"
	done < <(reader_parts)
	[[ "$found" == true ]]
}

# reader_declarations prints, as one JSON list, the declaration of each c-reader-resources control
# under <scripts directory>/testdata, patch and seed, with its label.
reader_declarations() { # <scripts directory>
	local file label
	for file in "$1"/testdata/audit-mutants/*.patch "$1"/testdata/audit-seeds/*.seed; do
		[[ -f "$file" ]] || continue
		label="${file##*/}"
		patch_headers "$file" | jq -c --arg label "${label%.*}" '. + {label:$label}' || return 1
	done | jq -sc 'map(select(.check == "c-reader-resources"))'
}

# reader_parts_refusal prints each reason, one per line, that the parts cannot judge the controls
# <declarations> (reader_declarations) declare, and fails when it prints one: a part named twice, a
# part's head group that is no head group, a head group no part runs, a control in more than one
# part, a c-reader-resources control in none, a part's control that no c-reader-resources control
# declares, and a property a control declares, but seed-fault-observed, that no head group of its
# part lists. So no control and no head property drops out of every part.
reader_parts_refusal() { # <declarations JSON>
	local name groups controls group label property properties reasons=""
	local -a listed
	local -A known=() run=() part_of=() judged=() declared=()
	while IFS= read -r group; do known[${group%%=*}]="${group#*=}"; done < <(reader_groups)
	while read -r name groups controls; do
		[[ -z "${judged[$name]:-}" ]] || reasons+="part $name is named twice"$'\n'
		listed=()
		for group in ${groups//,/ }; do
			if [[ -z "${known[$group]:-}" ]]; then reasons+="part $name runs $group, which is no head group"$'\n'; continue; fi
			run[$group]=1
			listed+=("$group=${known[$group]}")
		done
		judged[$name]=",$(group_properties "${listed[@]}"),"
		for label in ${controls//,/ }; do
			if [[ -n "${part_of[$label]:-}" ]]; then reasons+="control $label is in part ${part_of[$label]} and in part $name"$'\n'; continue; fi
			part_of[$label]=$name
		done
	done < <(reader_parts)
	while IFS= read -r group; do
		[[ -n "${run[${group%%=*}]:-}" ]] || reasons+="no part runs head group ${group%%=*}"$'\n'
	done < <(reader_groups)
	while IFS=$'\t' read -r label properties; do
		declared[$label]=1
		name="${part_of[$label]:-}"
		if [[ -z "$name" ]]; then reasons+="no part runs control $label"$'\n'; continue; fi
		for property in ${properties//,/ }; do
			[[ "${judged[$name]}" == *",$property,"* ]] || reasons+="control $label declares $property, which no head group of part $name lists"$'\n'
		done
	done < <(jq -r '.[] | select(.check == "c-reader-resources") | [.label, ((.must_fail + .must_pass) - ["seed-fault-observed"] | join(","))] | @tsv' <<<"$1")
	while read -r name groups controls; do
		for label in ${controls//,/ }; do
			[[ -n "${declared[$label]:-}" ]] || reasons+="part $name runs control $label, which no c-reader-resources control declares"$'\n'
		done
	done < <(reader_parts)
	[[ -z "$reasons" ]] || { printf '%s' "$reasons"; return 1; }
}

# reader_build_refusal prints why a build cannot stand for a reader-resources run of [part], or of
# no part, and fails, or prints nothing: the head manifest names the part its build made (build
# --part), and a full build names none; the control manifest holds exactly that part's
# c-reader-resources controls, and a full build's every part's. So neither a part's build and a
# full run nor two parts can take each other's build, and no control drops out of a run unseen. A
# full run given no control manifest is judged with scenario_mode finding the manifest missing.
reader_build_refusal() { # <head manifest JSON> <control manifest> [part]
	local part="${3:-}" built want
	built="$(jq -r '.reader_part // ""' <<<"$1" 2>/dev/null)" || { echo 'its head manifest cannot be read'; return 1; }
	if [[ "$built" != "$part" ]]; then echo "its head manifest is of ${built:-no part}, and the run is of ${part:-no part}"; return 1; fi
	[[ -n "$2" || -n "$part" ]] || return 0
	want="$(reader_part_controls "$part" | jq -Rsc 'split("\n") | map(select(length > 0)) | sort')" || { echo "no part is named $part"; return 1; }
	if ! jq -e --argjson want "$want" 'type == "array" and ([.[] | select(.check == "c-reader-resources") | .label] | sort) == $want' "$2" >/dev/null 2>&1; then
		echo "its control manifest does not hold exactly the c-reader-resources controls of ${part:-every part}"; return 1
	fi
}

# A declaration names the verdict each of its properties must show. A patch names at least
# one must-fail property. A seed names seed-fault-observed, the run's own observation that
# its fault was injected and reached the code under test, as must-pass, and at least one
# other property: with must-fail properties it is an assertion-fail seed, with none a
# handled fault whose other must-pass properties are the head's declared handling. A
# declaration's scenario, where it has one, is "" or head (control_properties).
declaration_valid() { # <declaration JSON>
	jq -e '(.check | type == "string" and length > 0) and
		(.must_fail | type == "array") and (.must_pass | type == "array") and
		all(.must_fail[], .must_pass[]; type == "string" and length > 0) and
		(any(.must_fail[]; . == "seed-fault-observed") | not) and
		((has("scenario") | not) or .scenario == "" or .scenario == "head") and
		if .kind == "patch" then .seed == "" and (.must_fail | length > 0) and (any(.must_pass[]; . == "seed-fault-observed") | not)
		elif .kind == "seed" then (.seed | type == "string" and test("^[a-z0-9][a-z0-9._-]*$")) and
			any(.must_pass[]; . == "seed-fault-observed") and any(.must_fail[], .must_pass[]; . != "seed-fault-observed")
		else false end' <<<"$1" >/dev/null 2>&1
}

# A patch, and a seed with must-fail properties, is caught when each must-fail property
# failed, each must-pass property passed and the test failed. A handled-fault seed is
# caught when each must-pass property passed and the test passed; a handling property that
# failed after its fault was observed fails the check. A seed whose seed-fault-observed did
# not pass, a skip, a missing observation, an incomplete scenario or a failure of any other
# property is UNKNOWN, even after a causal assertion failed.
control_verdict() { # <evidence> <label> <test verdict> <declaration JSON>
	[[ -s "$1" && ( "$3" == fail || "$3" == pass ) ]] && declaration_valid "$4" || { echo UNKNOWN; return; }
	jq -sr --arg label "$2" --arg test "$3" --argjson declaration "$4" '
		[.[] | select(.label == $label)] as $rows |
		def status($id):
			[$rows[] | select(.property == $id) | .status] |
			if length == 0 or any(.[]; . != "PASS" and . != "FAIL") then "UNKNOWN"
			elif any(.[]; . == "FAIL") then "FAIL" else "PASS" end;
		($declaration.kind == "seed" and ($declaration.must_fail | length) == 0) as $handled |
		(if $handled then $declaration.must_pass else $declaration.must_fail end) as $may_fail |
		if ([$rows[] | select(.case == "scenario-complete" and .status == "PASS")] | length) != 1 or
		   any($rows[]; .status == "FAIL" and (.property as $id | any($may_fail[]; . == $id) | not)) or
		   any($declaration.must_fail[], $declaration.must_pass[]; status(.) == "UNKNOWN") or
		   ($declaration.kind == "seed" and status("seed-fault-observed") != "PASS")
		then "UNKNOWN"
		elif $handled then
			if all($declaration.must_pass[]; status(.) == "PASS") then (if $test == "pass" then "PASS" else "UNKNOWN" end)
			else "FAIL" end
		elif all($declaration.must_fail[]; status(.) == "FAIL") and
		     all($declaration.must_pass[]; status(.) == "PASS") and $test == "fail"
		then "PASS" else "FAIL" end' "$1"
}

# The properties a control's child requests: its declared ones, and every property the head runs
# too when its header says `# scenario: head`. Such a control runs the head's whole scenario,
# because its check runs the same scenario for each build it judges; its declared properties
# judge the outcome through control_verdict.
control_properties() { # <head properties> <control declaration JSON>
	jq -r --arg head "$1" 'if .scenario == "head" then (($head | split(",")) + .must_fail + .must_pass | unique) | join(",")
		else (.must_fail + .must_pass | unique) | join(",") end' <<<"$2"
}

absolute() { [[ "$2" == /* ]] || { printf 'audit-check: %s must be absolute\n' "$1" >&2; return 2; }; }
need() { command -v "$1" >/dev/null 2>&1 || { printf 'audit-check: needs %s on PATH\n' "$1" >&2; return 2; }; }

binary_record() { # <path> <source root> <source commit or image digest> <flags JSON>
	local hash build_info
	hash="$(sha256sum "$1")" && build_info="$(go version -m "$1")" || return 1
	jq -n --arg path "$1" --arg hash "${hash%% *}" --arg root "$2" --arg head "$3" --argjson flags "$4" --arg build_info "$build_info" \
		'{path:$path,sha256:$hash,flags:$flags,source_root:$root,head:$head,build_info:$build_info}'
}

binary_matches() { # <binary record JSON>
	local path hash actual
	path="$(jq -er .path <<<"$1")" && hash="$(jq -er .sha256 <<<"$1")" || return 1
	[[ "$path" == /* && -x "$path" ]] || return 1
	actual="$(sha256sum "$path")" || return 1
	[[ "${actual%% *}" == "$hash" ]]
}

# Code controls need their own tagged variant for these must-fail properties, even when another
# concrete scenario of the same property stays ordinary. Seeds use the same head variant.
capacity_required() { # <control declaration JSON>
	jq -e '(.must_fail + (if .kind == "seed" then .must_pass else [] end)) |
		any(. == "replay-reconciles" or . == "no-source-during-output" or
		    . == "page-bound-before-connection" or . == "work-pool-capacity-auth" or
		    . == "test-page-bound-ordinary-refused" or . == "test-page-bound-cluster-refused" or
		    . == "test-page-bound-store-refused")' <<<"$1" >/dev/null
}

# Select only a verified exact-source pair. A clean head record cannot stand in for a mutant's
# variant: source root, head, patch identity and every ordinary flag must agree.
capacity_broker() { # <ordinary binary record> <tagged binary record>
	binary_matches "$1" && binary_matches "$2" || return 1
	jq -e --argjson ordinary "$1" '
		.path != $ordinary.path and .head == $ordinary.head and .source_root == $ordinary.source_root and
		(.patch_sha256 // "") == ($ordinary.patch_sha256 // "") and
		.flags == ($ordinary.flags + ["-tags","cipher_test_time_unit"]) and
		($ordinary.flags | index("cipher_test_time_unit") | not)' <<<"$2" >/dev/null || return 1
	jq -er .path <<<"$2"
}

control_capacity_broker() { # <control JSON> <head manifest JSON>
	local control="$1" head="$2" hash ordinary tagged
	ordinary="$(jq -c .binary <<<"$control")" && tagged="$(jq -c '.capacity_binary // null' <<<"$control")" || return 1
	if ! capacity_required "$control"; then [[ "$tagged" == null ]]; return; fi
	[[ "$(jq -r .head <<<"$ordinary")" == "$(jq -r .head <<<"$head")" ]] || return 1
	case "$(jq -r .kind <<<"$control")" in
	patch)
		hash="$(sha256sum "$(jq -er .patch <<<"$control")")" || return 1
		[[ "$(jq -r .patch_sha256 <<<"$ordinary")" == "${hash%% *}" ]] || return 1 ;;
	seed)
		[[ "$ordinary" == "$(jq -c .broker <<<"$head")" && "$tagged" == "$(jq -c .capacity_broker <<<"$head")" ]] || return 1 ;;
	*) return 1 ;;
	esac
	capacity_broker "$ordinary" "$tagged"
}

# The declaration a control file's header lines make. A file with no `# scenario:` line reads as
# scenario "", and one with exactly one such line of a non-empty value as that value. An empty
# value or more than one such line reads as null, a value declaration_valid refuses.
patch_headers() {
	jq -Rn '[inputs | select(startswith("# check: ") or startswith("# must fail: ") or startswith("# must pass: ") or startswith("# seed: ") or startswith("# scenario: "))] |
		{check: ([.[] | select(startswith("# check: ")) | ltrimstr("# check: ")] | if length == 1 then .[0] else "" end),
		 must_fail: [.[] | select(startswith("# must fail: ")) | ltrimstr("# must fail: ")],
		 must_pass: [.[] | select(startswith("# must pass: ")) | ltrimstr("# must pass: ")],
		 seed: ([.[] | select(startswith("# seed: ")) | ltrimstr("# seed: ")] | if length == 1 then .[0] else "" end),
		 scenario: ([.[] | select(startswith("# scenario: ")) | ltrimstr("# scenario: ")] | if length == 0 then "" elif length == 1 and .[0] != "" then .[0] else null end)}' <"$1"
}

# image_revision prints the commit the pulled image's org.opencontainers.image.revision label
# names. A missing or empty label, or one that is no full commit id, fails.
image_revision() { # <image>
	local revision
	revision="$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$1")" || return 1
	[[ "$revision" =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]] || return 1
	printf '%s\n' "$revision"
}

# inventory_unknown records that the producer inventory of a release could not be read, and why.
inventory_unknown() { # <output directory> <release commit> <reason>
	mkdir -p "$1" && jq -n --arg release "$2" --arg reason "$3" '{state:"unknown",release_commit:$release,reason:$reason}' >"$1/inventory.json"
}

# inventory_file copies the producer inventory's file at a commit to <file> and prints "present",
# or prints "absent" when the commit's tree holds no such file. Whether a copy declares
# everyAuditRow is the driver's to read (writerReleaseInventory). It fails when git cannot read the
# commit's tree or the file, so an unreadable commit never reads as one without the file.
inventory_file() { # <repository> <commit> <file>
	local listing path=packages/envoy/internal/cipher/store/audit_writer_test.go
	listing="$(git -C "$1" ls-tree -r --full-tree "$2" -- "$path")" || return 1
	if [[ -z "$listing" ]]; then echo absent; return 0; fi
	git -C "$1" cat-file blob "$2:$path" >"$3" || return 1
	echo present
}

# inventory_entry prints the JSON list <entries> with one more inventory file: its origin, its
# commit, its path and its SHA-256.
inventory_entry() { # <entries JSON> <origin> <commit> <file>
	local hash
	hash="$(sha256sum "$4")" || return 1
	jq -c --arg origin "$2" --arg commit "$3" --arg file "$4" --arg sha256 "${hash%% *}" \
		'. + [{origin:$origin,commit:$commit,sha256:$sha256,file:$file}]' <<<"$1"
}

# main_history makes origin's main readable with every commit of its first-parent line. In a
# shallow repository, such as CI's checkout, it fetches main's whole history without file contents,
# which git fetches as it reads each file; in a whole one, a plain fetch, which keeps the clone
# whole and full. It fails while a commit of that line is still a shallow commit, whose parents git
# does not hold, so no earlier commit's inventory file goes unread.
main_history() { # <repository>
	local shallow shallow_file all uncut
	local -a cut_off=()
	shallow="$(git -C "$1" rev-parse --is-shallow-repository)" || return 1
	case "$shallow" in
	true) git -C "$1" fetch --filter=blob:none --unshallow --no-tags origin '+refs/heads/main:refs/remotes/origin/main' >&2 || return 1 ;;
	false) git -C "$1" fetch --no-tags origin '+refs/heads/main:refs/remotes/origin/main' >&2 || return 1 ;;
	*) return 1 ;;
	esac
	shallow_file="$(git -C "$1" rev-parse --path-format=absolute --git-path shallow)" || return 1
	[[ -s "$shallow_file" ]] || return 0
	mapfile -t cut_off <"$shallow_file" || return 1
	all="$(git -C "$1" rev-list --count --first-parent refs/remotes/origin/main)" &&
		uncut="$(git -C "$1" rev-list --count --first-parent refs/remotes/origin/main --not "${cut_off[@]}")" || return 1
	[[ "$all" == "$uncut" ]]
}

# fetch_commit fetches one commit the repository lacks from origin: one commit deep in a shallow
# repository, and with no depth in a whole one, since a depth would make a whole clone shallow (git
# records the commits at the depth's edge in its shallow file, and every later read treats them as
# having no parents).
fetch_commit() { # <repository> <commit>
	local shallow
	shallow="$(git -C "$1" rev-parse --is-shallow-repository)" || return 1
	case "$shallow" in
	true) git -C "$1" fetch --depth=1 --no-tags origin "$2" ;;
	false) git -C "$1" fetch --no-tags origin "$2" ;;
	*) return 1 ;;
	esac
}

# release_inventory writes <output>/inventory.json, the record of the producer inventory files that
# one release's writer capture may be held to, each copied under <output>/files, in the order the
# driver reads them (writerReleaseInventory): the release's own file at the release commit (origin
# own), the file at each commit of main's first-parent line that changed it, oldest first
# (earliest-main), and the head's (head). The driver holds the capture to the first that declares
# everyAuditRow, as its Go parser reads it: the release's own, or for a source that predates it, the
# earliest such commit of main's, or the head's while no commit of main declares it. So main's
# history is read for a release with its own file too. Each entry names its origin, its commit,
# its file and the file's SHA-256. A release commit that git can neither read nor fetch, a file it
# cannot read and an incomplete history of main are state "unknown" with the reason, never a
# stand-in.
release_inventory() { # <repository> <release commit> <head catalog file> <head commit> <output directory>
	local repo="$1" release="$2" catalog="$3" head="$4" out="$5" entries='[]' state listing commit n=0
	local path=packages/envoy/internal/cipher/store/audit_writer_test.go
	rm -rf -- "$out" && mkdir -p "$out/files" || return 1
	if [[ ! "$release" =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]]; then
		inventory_unknown "$out" "$release" 'the release names no full commit id'
		return
	fi
	# A release commit the checkout lacks, such as one off a shallow checkout's history, is fetched.
	if ! git -C "$repo" rev-parse --verify -q "$release^{commit}" >/dev/null; then
		if ! fetch_commit "$repo" "$release" >&2 ||
			! git -C "$repo" rev-parse --verify -q "$release^{commit}" >/dev/null; then
			inventory_unknown "$out" "$release" "git can neither read nor fetch release commit $release"
			return
		fi
	fi
	if ! state="$(inventory_file "$repo" "$release" "$out/files/own.go")"; then
		inventory_unknown "$out" "$release" "git cannot read the inventory file of release commit $release"
		return
	fi
	if [[ "$state" == present ]]; then entries="$(inventory_entry "$entries" own "$release" "$out/files/own.go")" || return 1; fi
	if ! main_history "$repo" || ! listing="$(git -C "$repo" log --reverse --first-parent --format=%H refs/remotes/origin/main -- "$path")"; then
		inventory_unknown "$out" "$release" "the whole first-parent history of origin's main cannot be read"
		return
	fi
	for commit in $listing; do
		n=$((n + 1))
		if ! state="$(inventory_file "$repo" "$commit" "$out/files/main-$n.go")"; then
			inventory_unknown "$out" "$release" "git cannot read the inventory file of main commit $commit"
			return
		fi
		if [[ "$state" == present ]]; then entries="$(inventory_entry "$entries" earliest-main "$commit" "$out/files/main-$n.go")" || return 1; fi
	done
	cp -- "$catalog" "$out/files/head.go" && entries="$(inventory_entry "$entries" head "$head" "$out/files/head.go")" || return 1
	jq -n --arg release "$release" --argjson candidates "$entries" '{state:"resolved",release_commit:$release,candidates:$candidates}' >"$out/inventory.json"
}

# manifest_inventory adds a release's inventory record to its binary manifest, where its capture
# slot's provenance reads it (build_capture).
manifest_inventory() { # <manifest> <inventory record>
	local merged
	merged="$(jq --slurpfile inventory "$2" '. + {inventory:$inventory[0]}' "$1")" && printf '%s\n' "$merged" >"$1"
}

build_mode() (
	local source_root="" head="" out="" integration_base="" checks="" part="" broker_only=false
	while [[ $# -gt 0 ]]; do
		case "$1" in
		--source-root | --head | --out | --integration-base | --checks | --part)
			[[ $# -ge 2 ]] || return 2
			case "$1" in --source-root) source_root="$2" ;; --head) head="$2" ;; --out) out="$2" ;; --integration-base) integration_base="$2" ;; --checks) checks="$2" ;; --part) [[ -n "$2" ]] || { usage >&2; return 2; }; part="$2" ;; esac
			shift 2 ;;
		--broker-only) broker_only=true; shift ;;
		*) usage >&2; return 2 ;;
		esac
	done
	[[ -n "$source_root" && -n "$head" && -n "$out" && "$head" != *[!a-zA-Z0-9._-]* ]] || { usage >&2; return 2; }
	[[ "$broker_only" == false || ( -z "$integration_base" && -z "$checks" ) ]] || { usage >&2; return 2; }
	# --checks builds only the controls whose `# check:` header it names; without it, every control.
	[[ -z "$checks" || "$checks" =~ ^c-[a-z0-9-]+(,c-[a-z0-9-]+)*$ ]] || { usage >&2; return 2; }
	# --part builds the controls of one reader-resources part (reader_parts) and no other check's.
	[[ -z "$part" || "$checks" == c-reader-resources ]] || { usage >&2; return 2; }
	[[ -z "$part" ]] || reader_part_controls "$part" >/dev/null || { usage >&2; return 2; }
	absolute --source-root "$source_root" && absolute --out "$out" || return 2
	need go && need jq && need sha256sum && need tar && need patch || return 2
	local module="$source_root/packages/envoy" start=$SECONDS work flags capacity_flags
	[[ -f "$module/go.mod" ]] || { echo 'audit-check: source root has no packages/envoy/go.mod' >&2; return 2; }
	# A build that makes the c-reader-resources controls holds them to the parts before it builds
	# anything, so no control of the tree drops out of every part's build.
	if [[ "$broker_only" == false && ( -z "$checks" || ",$checks," == *",c-reader-resources,"* ) ]]; then
		local declarations refusal
		declarations="$(reader_declarations "$module/scripts")" || { echo 'audit-check: the c-reader-resources control headers cannot be read' >&2; return 1; }
		if ! refusal="$(reader_parts_refusal "$declarations")"; then
			printf 'audit-check: reader-resources parts: %s\n' "${refusal//$'\n'/; }" >&2; return 1
		fi
	fi
	mkdir -p "$out/head" "$out/driver" "$out/previous" "$out/controls" || return 1
	out="$(cd "$out" && pwd -P)"
	source_root="$(cd "$source_root" && pwd -P)"
	module="$source_root/packages/envoy"
	work="$(mktemp -d "${TMPDIR:-/tmp}/audit-build.XXXXXX")" || return 1
	trap 'rm -rf "$work"' EXIT
	export CGO_ENABLED=0 GOWORK=off GOMAXPROCS=1
	flags="$(jq -cn --arg stamp "-X main.buildCommit=$head" '["CGO_ENABLED=0","GOWORK=off","GOMAXPROCS=1","-p=1","-trimpath","-ldflags",$stamp]')"
	capacity_flags="$(jq -c '. + ["-tags","cipher_test_time_unit"]' <<<"$flags")" || return 1
	if ! (cd "$module" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/head/broker" ./cmd/cipherd &&
		go build -p=1 -trimpath -o "$out/head/agent-secrets" ./cmd/cipher); then return 1; fi
	binary_record "$out/head/broker" "$source_root" "$head" "$flags" >"$work/broker.json" || return 1
	binary_record "$out/head/agent-secrets" "$source_root" "$head" '["CGO_ENABLED=0","GOWORK=off","GOMAXPROCS=1","-p=1","-trimpath"]' >"$work/client.json" || return 1
	jq -n --arg head "$head" --arg part "$part" --slurpfile broker "$work/broker.json" --slurpfile client "$work/client.json" \
		'{head:$head,broker:$broker[0],agent_secrets:$client[0]} + (if $part == "" then {} else {reader_part:$part} end)' >"$out/head/manifest.json" || return 1
	local driver="" previous="" controls="" patch_file label tree declaration record platform image container patch_hash
	# The modes of these checks read none of the inputs the other modes share: the source-invariant
	# test (writer), the architecture checker, its helper and inventory (architecture), the pinned
	# previous serving broker (maintenance, redaction, facts, writer, backfill) and the release
	# captures (writer, backfill). A build whose --checks names only them builds none of those.
	local own_inputs_checks=",c-export-fence,c-export-large,c-reader-resources," check shared_inputs=true
	if [[ -n "$checks" ]]; then
		shared_inputs=false
		for check in ${checks//,/ }; do [[ "$own_inputs_checks" == *",$check,"* ]] || shared_inputs=true; done
	fi
	if [[ "$broker_only" == false ]]; then
		if [[ -z "$checks" || ",$checks," == *",c-maintenance-prerequisite,"* ||
			",$checks," == *",c-export-fence,"* || ",$checks," == *",c-reader-resources,"* ]]; then
			if ! (cd "$module" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -tags cipher_test_time_unit -o "$out/head/broker-capacity" ./cmd/cipherd); then return 1; fi
			binary_record "$out/head/broker-capacity" "$source_root" "$head" "$capacity_flags" >"$work/capacity-broker.json" || return 1
			jq --slurpfile capacity "$work/capacity-broker.json" '. + {capacity_broker:$capacity[0]}' "$out/head/manifest.json" >"$work/head.json" &&
				mv "$work/head.json" "$out/head/manifest.json" || return 1
		fi
		driver="$out/driver/cipherd.test"
		if ! (cd "$module" && go test -p=1 -c -tags multiprocess -o "$driver" ./cmd/cipherd); then return 1; fi
		binary_record "$driver" "$source_root" "$head" '["CGO_ENABLED=0","GOWORK=off","GOMAXPROCS=1","go test -p=1 -c","-tags","multiprocess"]' >"$out/driver/manifest.json" || return 1
		if [[ "$shared_inputs" == true ]]; then
			if ! (cd "$module" && go test -p=1 -c -o "$out/driver/audit-source.test" ./internal/cipher/store); then return 1; fi
			binary_record "$out/driver/audit-source.test" "$source_root" "$head" '["CGO_ENABLED=0","GOWORK=off","GOMAXPROCS=1","go test -p=1 -c","./internal/cipher/store"]' >"$out/driver/source-check.json" || return 1
			# The architecture scenario's inputs, made once from the head: the unchanged checker, its
			# package's test binary, which holds the coverage helper TestNotesCoverPackagesChild, and the
			# go list inventory of the packages this change delivers, added ones included, as
			# directories relative to the source root.
			local -a architecture_patterns=(./internal/cipher/... ./cmd/cipher... ./cmd/architecture-check ./internal/gcstest/... ./internal/metrics ./internal/dispatch/files/... ./internal/pgmigrate/... ./internal/cmdtest ./internal/testpg/... ./migrationid)
			if ! (cd "$module" && go build -p=1 -trimpath -o "$out/head/architecture-check" ./cmd/architecture-check &&
				go test -p=1 -c -trimpath -o "$out/head/architecture-check.test" ./cmd/architecture-check); then return 1; fi
			binary_record "$out/head/architecture-check" "$source_root" "$head" '["CGO_ENABLED=0","GOWORK=off","GOMAXPROCS=1","-p=1","-trimpath"]' >"$work/architecture-check.json" || return 1
			binary_record "$out/head/architecture-check.test" "$source_root" "$head" '["CGO_ENABLED=0","GOWORK=off","GOMAXPROCS=1","go test -p=1 -c","-trimpath"]' >"$work/architecture-helper.json" || return 1
			printf '%s\n' "${architecture_patterns[@]}" | jq -Rn '[inputs]' >"$work/architecture-patterns.json" || return 1
			(cd "$module" && go list -f '{{.Dir}}' "${architecture_patterns[@]}") >"$work/architecture-dirs" || return 1
			jq -Rn --arg root "$source_root/" '[inputs | if startswith($root) then ltrimstr($root) else error("go list named a directory outside the source root: \(.)") end] | sort | unique' \
				<"$work/architecture-dirs" >"$work/architecture-packages.json" || return 1
			if ! jq -e '(map(select(. == "packages/envoy/internal/cipher/audit" or . == "packages/envoy/internal/cipher/auditexport")) | length) == 2' "$work/architecture-packages.json" >/dev/null; then
				echo 'audit-check: the architecture inventory lacks internal/cipher/audit or internal/cipher/auditexport' >&2; return 1
			fi
		fi
		controls="$out/controls/manifest.json"
		printf '[]\n' >"$controls"
		# A part's build makes its own controls alone (reader_part_controls).
		local part_controls=""
		[[ -z "$part" ]] || part_controls=",$(reader_part_controls "$part" | tr '\n' ,)"
		shopt -s nullglob
		for patch_file in "$module"/scripts/testdata/audit-mutants/*.patch; do
			label="$(basename "$patch_file" .patch)"
			if [[ ! "$label" =~ ^[a-zA-Z0-9._-]+$ || "$label" == . || "$label" == .. ]]; then printf 'audit-check: invalid control label: %s\n' "$patch_file" >&2; return 1; fi
			declaration="$(patch_headers "$patch_file" | jq -c '. + {kind:"patch"}')" || return 1
			if ! declaration_valid "$declaration"; then printf 'audit-check: invalid control header: %s\n' "$patch_file" >&2; return 1; fi
			[[ -z "$checks" || ",$checks," == *",$(jq -r .check <<<"$declaration"),"* ]] || continue
			[[ -z "$part" || "$part_controls" == *",$label,"* ]] || continue
			# A reused --out must not nest this build's tree inside a stale source or keep a stale binary.
			rm -rf -- "$out/controls/$label" && mkdir -p "$out/controls/$label" || return 1
			tree="$work/$label"
			mkdir -p "$tree/packages/envoy" || return 1
			if ! tar -C "$module" --exclude='./internal/cipher/proxyrules/lean/.lake' -cf - . | tar -C "$tree/packages/envoy" -xf -; then return 1; fi
			# --fuzz=0 builds exactly what the -F0 dry run proves applies. A hunk that applies at an
			# offset leaves no .orig beside its file: a migration directory holding one is refused whole
			# by the broker it builds, which then never reaches the control's property.
			if ! patch -p1 --batch --forward --fuzz=0 --no-backup-if-mismatch -r - -d "$tree" -i "$patch_file" >"$out/controls/$label/build.log" 2>&1 ||
				! (cd "$tree/packages/envoy" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/controls/$label/broker" ./cmd/cipherd) >>"$out/controls/$label/build.log" 2>&1; then
				printf 'audit-check: control %s did not build (not a caught control)\n' "$label" >&2; return 1
			fi
			if capacity_required "$declaration"; then
				if ! (cd "$tree/packages/envoy" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -tags cipher_test_time_unit -o "$out/controls/$label/broker-capacity" ./cmd/cipherd) >>"$out/controls/$label/build.log" 2>&1; then
					printf 'audit-check: control %s tagged variant did not build (not a caught control)\n' "$label" >&2; return 1
				fi
			fi
			mv "$tree" "$out/controls/$label/source" || return 1
			record="$(binary_record "$out/controls/$label/broker" "$out/controls/$label/source" "$head" "$flags")" || return 1
			patch_hash="$(sha256sum "$patch_file")" || return 1
			record="$(jq --arg patch_sha256 "${patch_hash%% *}" '. + {patch_sha256:$patch_sha256}' <<<"$record")" || return 1
			local capacity_record=null
			if capacity_required "$declaration"; then
				capacity_record="$(binary_record "$out/controls/$label/broker-capacity" "$out/controls/$label/source" "$head" "$capacity_flags")" || return 1
				capacity_record="$(jq --arg patch_sha256 "${patch_hash%% *}" '. + {patch_sha256:$patch_sha256}' <<<"$capacity_record")" || return 1
			fi
			jq --argjson binary "$record" --argjson capacity "$capacity_record" --argjson declaration "$declaration" --arg label "$label" --arg patch "$patch_file" \
				'. + [($declaration + {label:$label,patch:$patch,binary:$binary} + (if $capacity == null then {} else {capacity_binary:$capacity} end))]' "$controls" >"$work/controls.json" || return 1
			mv "$work/controls.json" "$controls" || return 1
		done
		local seed_file
		for seed_file in "$module"/scripts/testdata/audit-seeds/*.seed; do
			label="$(basename "$seed_file" .seed)"
			declaration="$(patch_headers "$seed_file" | jq -c '. + {kind:"seed"}')" || return 1
			if ! declaration_valid "$declaration"; then printf 'audit-check: invalid seed header: %s\n' "$seed_file" >&2; return 1; fi
			[[ -z "$checks" || ",$checks," == *",$(jq -r .check <<<"$declaration"),"* ]] || continue
			[[ -z "$part" || "$part_controls" == *",$label,"* ]] || continue
			local seed_capacity=null
			if capacity_required "$declaration"; then seed_capacity="$(cat "$work/capacity-broker.json")" || return 1; fi
			jq --slurpfile binary "$work/broker.json" --argjson capacity "$seed_capacity" --argjson declaration "$declaration" --arg label "$label" --arg declaration_file "$seed_file" \
				'. + [($declaration + {label:$label,declaration_file:$declaration_file,binary:$binary[0]} + (if $capacity == null then {} else {capacity_binary:$capacity} end))]' "$controls" >"$work/controls.json" || return 1
			mv "$work/controls.json" "$controls" || return 1
		done
		jq -e 'group_by(.label) | all(.[]; length == 1)' "$controls" >/dev/null || { echo 'audit-check: duplicate control label' >&2; return 1; }
		image="$(<"$module/scripts/testdata/audit-previous-broker-image")"
		platform="$(go env GOOS)/$(go env GOARCH)"
		local unavailable='neither crane nor docker on PATH'
		if [[ "$shared_inputs" == false ]]; then
			unavailable='not extracted: --checks names only modes that read no previous serving broker'
		elif command -v crane >/dev/null 2>&1; then
			# crane reads the image from its registry, so a run with no Docker daemon extracts it too.
			unavailable='crane could not export the image'
			mkdir -p "$work/previous-root" || return 1
			if crane export --platform "$platform" "$image" - 2>"$out/previous/extract.log" |
				tar -xf - -C "$work/previous-root" usr/local/bin/envoy-broker usr/local/bin/agent-secrets >>"$out/previous/extract.log" 2>&1 &&
				mv "$work/previous-root/usr/local/bin/envoy-broker" "$out/previous/broker" &&
				mv "$work/previous-root/usr/local/bin/agent-secrets" "$out/previous/agent-secrets"; then previous="$out/previous/broker"; fi
		elif command -v docker >/dev/null 2>&1; then
			unavailable='container runtime or image extraction failed'
			if docker pull --platform "$platform" "$image" >"$out/previous/extract.log" 2>&1 && container="$(docker create --platform "$platform" "$image")"; then
				if docker cp "$container:/usr/local/bin/envoy-broker" "$out/previous/broker" >>"$out/previous/extract.log" 2>&1 &&
					docker cp "$container:/usr/local/bin/agent-secrets" "$out/previous/agent-secrets" >>"$out/previous/extract.log" 2>&1; then previous="$out/previous/broker"; fi
				docker rm -v "$container" >>"$out/previous/extract.log" 2>&1 || return 1
			fi
		fi
		if [[ -n "$previous" ]]; then
			chmod u+x "$previous" "$out/previous/agent-secrets" || return 1
			record="$(binary_record "$previous" "$out/previous" "$image" '[]')" || return 1
			binary_record "$out/previous/agent-secrets" "$out/previous" "$image" '[]' >"$work/previous-client.json" || return 1
			jq -n --argjson binary "$record" --slurpfile client "$work/previous-client.json" --arg image "$image" --arg platform "$platform" \
				'{available:true,head:$image,image:$image,platform:$platform,binary:$binary,broker:$binary,agent_secrets:$client[0]}' >"$out/previous/manifest.json"
		else
			jq -n --arg reason "$unavailable" --arg image "$image" --arg platform "$platform" '{available:false,reason:$reason,image:$image,platform:$platform}' >"$out/previous/manifest.json"
		fi || return 1
		local base_binaries=""
		if [[ -n "$integration_base" ]]; then
			need git || return 2
			integration_base="$(git -C "$source_root" rev-parse --verify "$integration_base^{commit}")" || return 1
			# A reused --out must not compile another integration base's files into this one.
			rm -rf -- "$out/base" && mkdir -p "$out/base/source" || return 1
			if ! git -C "$source_root" archive "$integration_base" packages/envoy | tar -x -C "$out/base/source"; then return 1; fi
			if ! build_mode --source-root "$out/base/source" --head "$integration_base" --broker-only --out "$out/base" >"$out/base/build.env"; then return 1; fi
			base_binaries="$out/base/head"
		fi
		if [[ "$shared_inputs" == true ]]; then
			# Each release capture is held to the first of its recorded inventory files that declares
			# everyAuditRow (release_inventory): the release's own, the integration base's at the base
			# commit and the pinned image's at the commit that the pulled image's revision label names,
			# or the stand-in after it.
			local head_catalog="$module/internal/cipher/store/audit_writer_test.go" revision
			if [[ -n "$base_binaries" ]]; then
				release_inventory "$source_root" "$integration_base" "$head_catalog" "$head" "$out/base/inventory" &&
					manifest_inventory "$base_binaries/manifest.json" "$out/base/inventory/inventory.json" || return 1
			fi
			if [[ -n "$previous" ]]; then
				if revision="$(image_revision "$image")"; then
					release_inventory "$source_root" "$revision" "$head_catalog" "$head" "$out/previous/inventory" || return 1
				else
					rm -rf -- "$out/previous/inventory" &&
						inventory_unknown "$out/previous/inventory" "" "the pinned image $image has no org.opencontainers.image.revision label that names a full commit" || return 1
				fi
				manifest_inventory "$out/previous/manifest.json" "$out/previous/inventory/inventory.json" || return 1
			fi
			# The build owns its release captures (build_capture). A reused --out must not keep another
			# build's captures.
			rm -rf -- "$out/captures" && mkdir -p "$out/captures" || return 1
			# architecture names the driver and the control manifest beside its own inputs, so the
			# architecture scenario needs only --binaries and --out.
			jq --slurpfile source_check "$out/driver/source-check.json" --arg catalog "$module/internal/cipher/store/audit_writer_test.go" \
				--arg base "$base_binaries" --arg previous "$out/previous" --arg captures "$out/captures" \
				--slurpfile checker "$work/architecture-check.json" --slurpfile helper "$work/architecture-helper.json" \
				--slurpfile patterns "$work/architecture-patterns.json" --slurpfile packages "$work/architecture-packages.json" \
				--slurpfile driver "$out/driver/manifest.json" --arg controls "$controls" \
				'. + {source_check:$source_check[0],writer:{catalog:$catalog,base_binaries:$base,previous_binaries:$previous,captures:$captures},
				 architecture:{checker:$checker[0],helper:$helper[0],patterns:$patterns[0],packages:$packages[0],driver:$driver[0],control_manifest:$controls}}' \
				"$out/head/manifest.json" >"$work/head.json" || return 1
			mv "$work/head.json" "$out/head/manifest.json" || return 1
		fi
	fi
	jq -n --arg head "$head" --arg root "$source_root" --argjson seconds "$((SECONDS-start))" '{head:$head,source_root:$root,seconds:$seconds}' >"$out/build.json" || return 1
	printf 'AUDIT_BINARIES=%s\nAUDIT_DRIVER=%s\nAUDIT_PREVIOUS_BROKER=%s\nAUDIT_CONTROLS=%s\n' "$out/head" "$driver" "$previous" "$controls"
)

# failure_sites names, for each test that failed in a child's test2json events, the file:line that
# each of its own output lines begins with, and nothing of their text: the evidence keeps no
# output, so this is where a failed setup step is found in the source.
failure_sites() { # <test2json events>
	jq -s -c '[.[] | select(.Action == "fail" and .Test != null) | .Test] as $failed |
		[.[] | select(.Action == "output" and .Test != null) | .Test as $test | select(any($failed[]; . == $test)) |
			(.Output | capture("^ +(?<at>[A-Za-z0-9_]+\\.go:[0-9]+): ")? // empty) | {test: $test, at: .at}] | unique | .[:200]' "$1"
}

# All scenario and control runs use this same event/property runner. Head must judge every
# property of its mode. A control requests its declared must-fail and must-pass properties, and
# one whose header says `# scenario: head` every property the head runs too (control_properties).
# What a requested property runs is the mode driver's own: the maintenance driver runs its
# old-boot flow, the writer driver its source-invariant and producer flows and the redaction
# driver its export phase only when a requested property needs them, while the judged driver
# runs all of its cases whatever is requested.
# Each child's hang guard is its mode's child_timeout (scenario_mode), 15 minutes unless
# the mode's own work needs longer.
run_child() { # <broker> <client> <driver> <label> <out> <source> <test> <properties> <previous> <source identity> [seed] [capacity broker]
	local broker="$1" client="$2" driver="$3" label="$4" out="$5" source="$6" test="$7" properties="$8" previous="$9" source_id="${10}" seed="${11:-}" capacity="${12:-}" work status=0 start=$SECONDS
	mkdir -p "$out" || return 1
	work="$(mktemp -d "${TMPDIR:-/tmp}/audit-child.XXXXXX")" || return 1
	(cd "$SCRIPT_DIR/../cmd/cipherd" && AUDIT_CHILD=1 AUDIT_BROKER="$broker" AUDIT_AGENT_SECRETS="$client" \
		AUDIT_CAPACITY_BROKER="$capacity" BROKER_AUDIT_TEST_GRANT_LOG_PAGE_BOUND= \
		AUDIT_EVIDENCE_FILE="$out/evidence.jsonl" AUDIT_LABEL="$label" AUDIT_SCRIPTS="$SCRIPT_DIR" \
		AUDIT_SOURCE_ROOT="$source" AUDIT_PROPERTIES="$properties" AUDIT_PREVIOUS_BROKER="$previous" \
		AUDIT_SEED="$seed" AUDIT_ARCHITECTURE_MANIFEST="${architecture_manifest:-}" AUDIT_RELEASE_INVENTORY="${inventory_record:-}" \
		AUDIT_WRITER_CATALOG="${catalog:-}" AUDIT_COMPAT_BASE="${compat_base:-}" AUDIT_COMPAT_PREVIOUS="${compat_previous:-}" \
		AUDIT_SOURCE_CHECK="${source_check:-}" AUDIT_SOURCE_ID="$source_id" AUDIT_CAPTURE_BASELINE="${capture:-}" \
		AUDIT_CAPTURE_COMMAND="audit-check.sh writer --binaries $(dirname "$broker") --driver $driver --writer-catalog ${catalog:-} --capture-baseline ${capture:-}" \
		go tool test2json -t -p github.com/sjawhar/envoy/cmd/cipherd "$driver" \
		-test.v=test2json -test.run "^$test\$" -test.timeout "${child_timeout:-15m}") >"$work/events.jsonl" 2>"$work/stderr" || status=$?
	jq -c 'select(.Action != "output")' "$work/events.jsonl" >"$out/events.jsonl" || status=3
	failure_sites "$work/events.jsonl" >"$out/failure-sites.json" || printf '[]\n' >"$out/failure-sites.json"
	CHILD_VERDICT="$(test_verdict "$out/events.jsonl" github.com/sjawhar/envoy/cmd/cipherd "$test")" || CHILD_VERDICT=unknown
	jq -n --arg test "$CHILD_VERDICT" --argjson exit "$status" --argjson seconds "$((SECONDS-start))" '{test:$test,exit:$exit,seconds:$seconds}' >"$out/run.json" || { rm -rf "$work"; return 1; }
	rm -rf "$work"
}

# The same unchanged writer child captures both real releases, each held to the inventory record
# its binary manifest holds (release_inventory): the corpus must name the release commit and one
# of the record's files, which the driver chose. A capture passes only when every flow ran to its
# end or stopped at a step its release's own route refused with a 4xx answer, failing no
# expectation, and its rows claim every variant both that inventory and the head's catalog name.
# Any other flow (a failed expectation, a transport error, a 5xx answer or a crash) fails
# writer-compatibility: the function returns 1 then, and 3 for any other capture that did not pass.
capture_writer() { # <binary directory> <driver> <capture output>
	local binaries="$1" driver="$2" capture="$3" manifest broker client source identity inventory_record
	manifest="$binaries/manifest.json"
	[[ "$binaries" == /* && -s "$manifest" ]] || { echo 'UNKNOWN: real capture build manifest missing'; return 3; }
	broker="$(jq -er .broker.path "$manifest")" && client="$(jq -er .agent_secrets.path "$manifest")" &&
		source="$(jq -er .broker.source_root "$manifest")" && identity="$(jq -er .head "$manifest")" || return 3
	inventory_record="$(jq -ce '.inventory | select(.state == "resolved")' "$manifest")" || return 3
	binary_matches "$(jq -c .broker "$manifest")" && binary_matches "$(jq -c .agent_secrets "$manifest")" || return 3
	run_child "$broker" "$client" "$driver" capture "$capture/run" "$source" TestAuditRuntimeWriter writer-catalog,writer-compatibility "" "$identity" || return 3
	[[ "$(property_status "$capture/run/evidence.jsonl" capture writer-compatibility)" != FAIL ]] || return 1
	[[ "$CHILD_VERDICT" == pass ]] && jq -e --argjson record "$inventory_record" '.version == 2 and .complete == true and (.cases | length > 0) and
		(.inventory as $held | $held.release_commit == $record.release_commit and
			any($record.candidates[]; {origin,commit,sha256} == {origin:$held.origin,commit:$held.source_commit,sha256:$held.sha256}))' "$capture/corpus.json" >/dev/null || return 3
	[[ "$(property_status "$capture/run/evidence.jsonl" capture writer-catalog)" == PASS &&
		"$(property_status "$capture/run/evidence.jsonl" capture writer-compatibility)" == PASS ]] || return 3
	jq -se 'any(.[]; .case == "scenario-complete" and .status == "PASS")' "$capture/run/evidence.jsonl" >/dev/null || return 3
}

# A build captures each real release once, for every writer and backfill run of it. The slot's
# name is the digest of the provenance it must hold: the release's source and binary hashes and its
# inventory's release commit and recorded files (origin, commit and SHA-256 of each) from its
# manifest, and this run's catalog and driver hashes, so no other head, inventory, catalog or driver
# can reuse it. A release whose inventory the build could not read is UNKNOWN before any capture. A
# run takes the slot's lock (flock) before it looks at the slot, so of runs beside each other one
# captures and the others wait, then find the slot published. The lock is this shell's open
# descriptor, which no child of the capture inherits, so it ends when this run releases it or exits.
build_capture() { # <base|previous> <release binary directory> <driver> <attempt directory> <build capture directory>
	local release="$1" binaries="$2" driver="$3" attempt="$4" slots="$5" manifest expected slot hash lock status=0
	BUILD_CAPTURE=""
	manifest="$binaries/manifest.json"
	if [[ "$binaries" != /* || ! -s "$manifest" || "$slots" != /* || ! -d "$slots" ]]; then echo "UNKNOWN: real $release capture build manifest or build capture directory missing"; return 3; fi
	binary_matches "$(jq -c .broker "$manifest")" && binary_matches "$(jq -c .agent_secrets "$manifest")" || { echo "UNKNOWN: real $release binaries missing or different from their manifest"; return 3; }
	if ! jq -e '.inventory.state == "resolved"' "$manifest" >/dev/null 2>&1; then
		echo "UNKNOWN: the real $release capture has no producer inventory: $(jq -r '.inventory.reason // "the build recorded none"' "$manifest" 2>/dev/null)"; return 3
	fi
	expected="$(jq -cn --arg release "$release" --arg catalog "$(sha256sum <"$catalog")" --arg driver "$(sha256sum <"$driver")" --slurpfile built "$manifest" '
		{release:$release,source:$built[0].head,broker_sha256:$built[0].broker.sha256,agent_secrets_sha256:$built[0].agent_secrets.sha256,
		 catalog_sha256:($catalog | split(" ")[0]),driver_sha256:($driver | split(" ")[0]),
		 inventory:($built[0].inventory | {release_commit,candidates:[.candidates[] | {origin,commit,sha256}]})}')" || return 3
	hash="$(sha256sum <<<"$expected")" || return 3
	slot="$slots/$release-${hash%% *}"
	exec {lock}>"$slot.lock" || { echo "UNKNOWN: build capture lock $slot.lock cannot be opened"; return 3; }
	if flock "$lock"; then
		fill_capture_slot "$release" "$binaries" "$driver" "$attempt" "$slots" "$slot" "$expected" {lock}>&- || status=$?
	else
		echo "UNKNOWN: build capture lock $slot.lock cannot be taken"; status=3
	fi
	exec {lock}>&-
	return "$status"
}

# fill_capture_slot runs under the slot's lock. With no slot published, it captures the release in
# this run's own evidence with capture_writer and publishes the passed corpus by one atomic rename
# of a staged directory. It uses a slot only when its record equals the expected provenance and
# its corpus still hashes as recorded, is a complete corpus of the current version and names the
# same source, broker and catalog, the release commit and one of the recorded inventory files. A
# failed or incomplete capture is never published and stays in its run's evidence; one that failed
# writer-compatibility returns 1.
fill_capture_slot() { # <release> <release binary directory> <driver> <attempt directory> <build capture directory> <slot> <expected provenance JSON>
	local release="$1" binaries="$2" driver="$3" attempt="$4" slots="$5" slot="$6" expected="$7" staged hash captured=false status
	if [[ ! -e "$slot" ]]; then
		capture_writer "$binaries" "$driver" "$attempt" || {
			status=$?
			if [[ "$status" == 1 ]]; then
				echo "FAIL: the real $release capture failed writer-compatibility: a flow failed, or stopped other than at the release's own 4xx refusal; its evidence is $attempt"
				return 1
			fi
			echo "UNKNOWN: the real $release capture did not pass; its evidence is $attempt"
			return 3
		}
		captured=true
		staged="$(mktemp -d "$slots/.$release.XXXXXX")" || return 3
		if ! hash="$(sha256sum "$attempt/corpus.json")" || ! cp "$attempt/corpus.json" "$staged/corpus.json" ||
			! jq --arg corpus "${hash%% *}" '. + {corpus_sha256:$corpus}' <<<"$expected" >"$staged/capture.json"; then rm -rf -- "$staged"; return 3; fi
		mv -T -- "$staged" "$slot" 2>/dev/null || rm -rf -- "$staged"
	fi
	hash="$(sha256sum "$slot/corpus.json" 2>/dev/null)" || hash=""
	if ! jq -e --argjson expected "$expected" --arg corpus "${hash%% *}" '. == ($expected + {corpus_sha256:$corpus})' "$slot/capture.json" >/dev/null 2>&1 ||
		! jq -e --argjson expected "$expected" '.version == 2 and .complete == true and (.cases | length > 0) and .source == $expected.source and
			.broker_sha256 == $expected.broker_sha256 and .catalog_sha256 == $expected.catalog_sha256 and
			(.inventory as $held | $held.release_commit == $expected.inventory.release_commit and
				any($expected.inventory.candidates[]; . == {origin:$held.origin,commit:$held.source_commit,sha256:$held.sha256}))' "$slot/corpus.json" >/dev/null 2>&1; then
		echo "UNKNOWN: build capture $slot does not hold the expected $release provenance"; return 3
	fi
	if [[ "$captured" == false ]]; then
		mkdir -p "$attempt" && jq --arg slot "$slot" '{reused:$slot,capture:.}' "$slot/capture.json" >"$attempt/reused.json" || return 3
	fi
	BUILD_CAPTURE="$slot/corpus.json"
}

# capture_exit is a scenario's status after a release capture that did not pass, given
# build_capture's status: writer fails when the capture failed writer-compatibility, and is
# otherwise UNKNOWN, as backfill always is.
capture_exit() { # <mode> <build_capture status>
	if [[ "$1" == writer && "$2" == 1 ]]; then
		echo 'FAIL: head writer-compatibility (a real release capture failed it)'
		return 1
	fi
	return 3
}

scenario_mode() {
	local mode="$1"; shift
	local binaries="" driver="" controls="" out="" previous="" part="" check test properties child_timeout=15m
	local catalog="" compat_base="" compat_previous="" capture="" source_check="" architecture_manifest="" inventory_record=""
	# groups, where a mode names them, splits its head into runs of the unchanged driver, each
	# `<name>=<properties>`; properties is then their union (group_properties).
	local -a groups=()
	case "$mode" in
	maintenance) check=c-maintenance-prerequisite; test=TestAuditRuntimeMaintenancePrerequisite; properties=migration-history,serving-boot-skips-concurrent,failed-concurrent-unrecorded,old-boot-during-index,old-boot-lock-observations,invalid-index-retry,work-pool-capacity-auth,work-pool-token-redial,migration-runner-exclusion,migration-runner-idle,migration-runner-backend-disposal,closed-set-boot-lock,closed-set-boot-release,closed-set-recheck,closed-set-builder-exclusion,closed-set-idle-retry,old-boot-progress-unrelated-build,runner-lock-order,test-page-bound-ordinary-refused,test-page-bound-cluster-refused,test-page-bound-store-refused ;;
	locks) check=c-ci-multiprocess; test=TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass; properties=cross-release-lock-exclusion,advisory-try-hold-bounded ;;
	schema) check=c-ci-multiprocess-schema; test=TestTheMergeBaseBrokerServesOnTheHeadSchema; properties=merge-base-serves-head-schema ;;
	judged) check=c-judged-type; test=TestAuditRuntimeJudged; properties=judged-consumers,judged-applied-types ;;
	writer) check=c-one-writer; test=TestAuditRuntimeWriter; properties=writer-catalog,writer-compatibility,writer-comparison-controls,source-one-writer,decision-atomic,release-no-value-session,release-no-value-airlock,airlock-call-line,airlock-call-no-row ;;
	redaction) check=c-caller-text; test=TestAuditRuntimeRedaction; properties=redaction-request-reason,redaction-legacy-raw,authority-unchanged,redaction-new-rows,redaction-release-values,redaction-caller-fields,redaction-log-lines,redaction-export,sentinel-across-cuts ;;
	facts) check=c-frozen-facts; test=TestAuditRuntimeFacts; properties=facts-at-append,facts-unchanged,facts-legacy-null,facts-factless-empty,facts-atomic,facts-expansion-identity,facts-previous-writer,xid-before-clock,facts-reader-contract ;;
	# The head's 2,000,000-row copied corpus is built, logically copied, expanded and backfilled
	# four times in one child (TestAuditRuntimeBackfill's logical-copy-two-million-row-timing),
	# which outlasts 15 minutes in CI; its phases are recorded as they end.
	backfill) check=c-legacy-backfill; test=TestAuditRuntimeBackfill; child_timeout=60m; properties=backfill-projection,backfill-redaction,backfill-winner,backfill-null-eligibility,backfill-rollout-row,backfill-completion,backfill-authority,backfill-cancel,backfill-batch-atomicity,backfill-byte-cut-single-walk,backfill-generation-tie-single-walk,backfill-original-bytes,backfill-archive-v1,backfill-reader-contract,backfill-database-only,backfill-partitioned,backfill-copied-timing ;;
	generation-lock) check=c-generation-lock; test=TestAuditRuntimeGenerationLock; properties=rc-rotation-race,rr-stale-snapshot,generation-lock-order,generation-rotation-retry,generation-timeout,generation-release-no-value ;;
	partitions) check=c-keep-rows; test=TestAuditRuntimePartitions; properties=partition-keeps-rows,partition-parent-key,partition-secondary-index,partition-privileges,sequence-progress,every-partition-refuses,partition-runtime-paths,partition-backfill-immutable ;;
	architecture) check=c-component-file; test=TestAuditRuntimeArchitecture; properties=validity,parse,coverage ;;
	export) check=c-export-fence; test=TestAuditRuntimeExport; child_timeout=30m; properties=once-across-histories,sealed-drain,held-xid-not-skipped,replay-reconciles,adopt-validates-identity,coverage-validation,skipped-rotation-diagnostic,lag-includes-held,rc-rotation-race,source-xact-within-premise,source-xact-no-xid,batch-bounds,backlog-drain,actual-winner-fresh-snapshot,rotation-fence,no-source-during-output,work-pool-release,release-availability,metrics-enabled,two-minute-delivery,drain-operations,open-fill-horizon,archive-only-rows,run-bytes-identical,page-bound-holds,page-bound-refusal,page-bound-before-connection ;;
	export-large) check=c-export-large; test=TestAuditRuntimeExportLarge; child_timeout=60m; properties=no-partial-progress,manifest-last,complete-content,one-logical-row,witness-refused,sentinel-across-cuts,positional-conflict,source-error-not-eof,confirmed-match-no-rewind,verifier-error-not-eof,judged-over-8m,legacy-over-128m,large-object-bounds,large-two-minute-delivery,projection-version,no-source-during-output,concurrent-large-row,drain-operations,source-xact-within-premise,source-xact-no-xid,page-bound-holds,page-bound-refusal,fill-cap,ordinary-delivery-during-legacy,stop-control,premise-exceeded-reported ;;
	# reader-resources' head groups are reader_groups, all of them or a --part's.
	reader-resources) check=c-reader-resources; test=TestAuditRuntimeReaderResources; child_timeout=30m ;;
	*) return 2 ;;
	esac
	while [[ $# -gt 0 ]]; do
		[[ $# -ge 2 ]] || { usage >&2; return 2; }
		case "$1" in
		--binaries) binaries="$2" ;; --driver) driver="$2" ;; --control-manifest) controls="$2" ;; --out) out="$2" ;; --previous-broker) previous="$2" ;;
		--writer-catalog) catalog="$2" ;; --compat-base) compat_base="$2" ;; --compat-previous) compat_previous="$2" ;; --capture-baseline) capture="$2" ;;
		--part) [[ -n "$2" ]] || { usage >&2; return 2; }; part="$2" ;;
		*) usage >&2; return 2 ;;
		esac
		shift 2
	done
	# --part is reader-resources' alone and names one of reader_parts' parts, whose head groups the
	# run then runs; with no part, every group.
	if [[ -n "$part" ]]; then
		[[ "$mode" == reader-resources ]] && reader_part_controls "$part" >/dev/null || { usage >&2; return 2; }
	fi
	if [[ "$mode" == reader-resources ]]; then
		local selected_groups
		selected_groups="$(reader_part_groups "$part")" || { usage >&2; return 2; }
		mapfile -t groups <<<"$selected_groups"
		properties="$(group_properties "${groups[@]}")"
	fi
	# architecture's driver reads the checker, the helper and the inventory from the head manifest,
	# which also names the driver and the control manifest of the same build.
	if [[ "$mode" == architecture ]]; then
		need jq && absolute --binaries "$binaries" || return 2
		architecture_manifest="$binaries/manifest.json"
		[[ -s "$architecture_manifest" ]] || { echo 'UNKNOWN: head manifest missing'; return 3; }
		if [[ -z "$driver" ]]; then driver="$(jq -er .architecture.driver.path "$architecture_manifest")" || { echo 'UNKNOWN: the head manifest names no architecture driver'; return 3; }; fi
		if [[ -z "$controls" ]]; then controls="$(jq -er .architecture.control_manifest "$architecture_manifest")" || { echo 'UNKNOWN: the head manifest names no control manifest'; return 3; }; fi
	fi
	absolute --binaries "$binaries" && absolute --driver "$driver" && absolute --out "$out" || return 2
	[[ -z "$controls" ]] || absolute --control-manifest "$controls" || return 2
	[[ -z "$previous" ]] || absolute --previous-broker "$previous" || return 2
	local input
	for input in "$catalog" "$compat_base" "$compat_previous" "$capture"; do
		[[ -z "$input" ]] || absolute writer-input "$input" || return 2
	done
	if [[ "$mode" != writer && "$mode" != backfill && -n "$catalog$compat_base$compat_previous" ]]; then usage >&2; return 2; fi
	if [[ "$mode" != writer && -n "$capture" ]]; then usage >&2; return 2; fi
	need go && need jq && need sha256sum || return 2
	if [[ "$mode" == writer || "$mode" == backfill ]]; then need flock || return 2; fi
	mkdir -p "$out" || return 1
	out="$(cd "$out" && pwd -P)"
	if [[ -n "${DEV_BROKER_POSTGRES_URL:-}" ]]; then export BROKER_TEST_DATABASE_URL="$DEV_BROKER_POSTGRES_URL"; fi
	# The children's merge-base builds (internal/testbaseline) read BASELINE_SHA alone.
	if [[ -z "${BASELINE_SHA:-}" && -n "${LEGION_BASE_SHA:-}" ]]; then export BASELINE_SHA="$LEGION_BASE_SHA"; fi
	local property head broker client source verdict status failure=0 unknown=0 head_ok=true capacity="" head_manifest
	if [[ ! -s "$binaries/manifest.json" || ! -x "$driver" ]]; then echo 'UNKNOWN: manifest or driver missing'; return 3; fi
	# architecture runs the checker and its coverage helper over note files alone.
	if [[ "$mode" != architecture && -z "${BROKER_TEST_DATABASE_URL:-}" ]]; then echo 'UNKNOWN: database missing'; return 3; fi
	if [[ "$mode" == locks || "$mode" == schema ]] && [[ -z "${BASELINE_SHA:-}" ]]; then echo 'UNKNOWN: BASELINE_SHA is required for lock/schema comparisons'; return 3; fi
	head="$(jq -er .head "$binaries/manifest.json")" && broker="$(jq -er .broker.path "$binaries/manifest.json")" && client="$(jq -er .agent_secrets.path "$binaries/manifest.json")" && source="$(jq -er .broker.source_root "$binaries/manifest.json")" || return 3
	if ! binary_matches "$(jq -c .broker "$binaries/manifest.json")" || ! binary_matches "$(jq -c .agent_secrets "$binaries/manifest.json")" ||
		! binary_matches "$(cat "$(dirname "$driver")/manifest.json")"; then echo 'UNKNOWN: tested binary differs from its manifest'; return 3; fi
	if [[ "$(jq -er .path "$(dirname "$driver")/manifest.json")" != "$driver" ]]; then echo 'UNKNOWN: driver path differs from its manifest'; return 3; fi
	head_manifest="$(cat "$binaries/manifest.json")" || return 3
	# A run of a reader-resources part takes only that part's build, and a run of no part only a
	# full build, before any head group runs (reader_build_refusal).
	if [[ "$mode" == reader-resources ]]; then
		local build_refusal
		if ! build_refusal="$(reader_build_refusal "$head_manifest" "$controls" "$part")"; then
			printf 'UNKNOWN: the build cannot stand for reader-resources %s: %s\n' "${part:-with no part}" "$build_refusal"; return 3
		fi
	fi
	if [[ "$mode" == maintenance || "$mode" == export || "$mode" == reader-resources ]]; then
		capacity="$(capacity_broker "$(jq -c .broker <<<"$head_manifest")" "$(jq -c .capacity_broker <<<"$head_manifest")")" ||
			{ echo 'UNKNOWN: exact-source head capacity binary missing or mismatched'; return 3; }
	fi
	if [[ -z "$capture" && ! -d "$source/packages/envoy" ]]; then echo 'UNKNOWN: tested source missing'; return 3; fi
	# backfill's copied corpus expands the same real producer captures writer judges, from the
	# same build's integration base and pinned previous image (TestAuditRuntimeBackfill).
	if [[ "$mode" == writer || "$mode" == backfill ]]; then
		[[ "$mode" != writer ]] || source_check="$(jq -r '.source_check.path // ""' "$binaries/manifest.json")"
		if [[ -z "$catalog" ]]; then
			catalog="$(jq -r '.writer.catalog // ""' "$binaries/manifest.json")"
			if [[ -z "$catalog" ]]; then catalog="$(jq -r '.source_root + "/packages/envoy/internal/cipher/store/audit_writer_test.go"' "$(dirname "$driver")/manifest.json")"; fi
		fi
		[[ "$catalog" == /* && -f "$catalog" ]] || { echo 'UNKNOWN: head producer catalog missing'; return 3; }
		if [[ -n "$capture" ]]; then
			# A capture-only run holds its release to the inventory record of its binary manifest.
			properties=writer-catalog,writer-compatibility
			inventory_record="$(jq -c '.inventory // {}' "$binaries/manifest.json")" || return 3
		else
			[[ "$mode" != writer ]] || binary_matches "$(jq -c .source_check "$binaries/manifest.json")" || { echo 'UNKNOWN: prebuilt source invariant missing or changed'; return 3; }
			if [[ -z "$compat_base" ]]; then
				build_capture base "$(jq -r '.writer.base_binaries // ""' "$binaries/manifest.json")" "$driver" "$out/captures/base" \
					"$(jq -r '.writer.captures // ""' "$binaries/manifest.json")" || { capture_exit "$mode" "$?"; return; }
				compat_base="$BUILD_CAPTURE"
			fi
			if [[ -z "$compat_previous" ]]; then
				build_capture previous "$(jq -r '.writer.previous_binaries // ""' "$binaries/manifest.json")" "$driver" "$out/captures/previous" \
					"$(jq -r '.writer.captures // ""' "$binaries/manifest.json")" || { capture_exit "$mode" "$?"; return; }
				compat_previous="$BUILD_CAPTURE"
			fi
		fi
	fi
	local -a required
	IFS=, read -r -a required <<<"$properties"
	if [[ ${#groups[@]} -eq 0 ]]; then
		run_child "$broker" "$client" "$driver" head "$out/head" "$source" "$test" "$properties" "$previous" "$head" "" "$capacity" || return 3
		verdict="$CHILD_VERDICT"
		for property in "${required[@]}"; do
			status="$(head_property_status "$out/head/evidence.jsonl" "$verdict" "$property")"
			printf '%s: head %s (test=%s)\n' "$status" "$property" "$verdict"
			case "$status" in FAIL) failure=1; head_ok=false ;; UNKNOWN) unknown=1; head_ok=false ;; esac
		done
	else
		# Every group runs before any property is judged; each is labelled head and keeps its own
		# evidence, terminal event and scenario-complete under head/<group>.
		local group name listed
		local -A group_verdict=()
		local -a statuses
		verdict=""
		for group in "${groups[@]}"; do
			name="${group%%=*}"
			run_child "$broker" "$client" "$driver" head "$out/head/$name" "$source" "$test" "${group#*=}" "$previous" "$head" "" "$capacity" || return 3
			group_verdict[$name]="$CHILD_VERDICT"
			verdict="${verdict:+$verdict,}$name=$CHILD_VERDICT"
		done
		for property in "${required[@]}"; do
			statuses=()
			listed=""
			for group in "${groups[@]}"; do
				name="${group%%=*}"
				[[ ",${group#*=}," == *",$property,"* ]] || continue
				statuses+=("$(head_property_status "$out/head/$name/evidence.jsonl" "${group_verdict[$name]}" "$property")")
				listed="${listed:+$listed,}$name=${statuses[-1]}"
			done
			status="$(aggregate_status "${statuses[@]}")"
			printf '%s: head %s (groups %s)\n' "$status" "$property" "$listed"
			case "$status" in FAIL) failure=1; head_ok=false ;; UNKNOWN) unknown=1; head_ok=false ;; esac
		done
	fi
	# architecture also requires the coverage helper's own exact test to pass: a skip, a package
	# pass or a missing event is no pass.
	if [[ "$mode" == architecture ]]; then
		status="$(test_verdict "$out/head/architecture-helper-events.jsonl" github.com/sjawhar/envoy/cmd/architecture-check TestNotesCoverPackagesChild 2>/dev/null)" || status=unknown
		if [[ "$status" == pass ]]; then echo 'PASS: head architecture-check TestNotesCoverPackagesChild (test=pass)'
		else printf 'UNKNOWN: head architecture-check TestNotesCoverPackagesChild (test=%s)\n' "$status"; unknown=1; head_ok=false; fi
	fi
	if [[ -n "$capture" ]]; then
		[[ "$failure" == 0 ]] || return 1
		[[ "$unknown" == 0 ]] || return 3
		return 0
	fi
	if [[ -z "$controls" ]] || ! jq -e 'type == "array"' "$controls" >/dev/null 2>&1; then echo 'UNKNOWN: required control manifest missing'; unknown=1
	else
		local control label control_broker control_capacity caught expectation control_status selected count=0
		while IFS= read -r control; do
			count=$((count+1))
			label="$(jq -r .label <<<"$control")"
			control_broker="$(jq -r .binary.path <<<"$control")"
			source="$(jq -r .binary.source_root <<<"$control")"
			selected="$(control_properties "$properties" "$control")"
			if [[ ! "$label" =~ ^[a-zA-Z0-9._-]+$ || ! -d "$source/packages/envoy" || "$head_ok" != true ]] || ! binary_matches "$(jq -c .binary <<<"$control")"; then printf 'UNKNOWN: control %s (head unjudged or target missing)\n' "$label"; unknown=1; continue; fi
			control_capacity="$(control_capacity_broker "$control" "$head_manifest")" ||
				{ printf 'UNKNOWN: control %s capacity variant missing, inapplicable or mismatched\n' "$label"; unknown=1; continue; }
			local source_id="$head" seed=""
			case "$(jq -r .kind <<<"$control")" in
			patch) source_id="$head+patch:$label" ;;
			seed)
				seed="$(jq -er .seed <<<"$control")" || { unknown=1; continue; }
				# A seed runs the head build, whose unseeded run judged and passed each property the seed names.
				if ! jq -e --argjson broker "$(jq -c .broker "$binaries/manifest.json")" --arg head_properties "$properties" '
					($head_properties | split(",")) as $judged |
					.binary.path == $broker.path and .binary.sha256 == $broker.sha256 and
					all(.must_fail[], .must_pass[]; . as $property | $property == "seed-fault-observed" or any($judged[]; . == $property))' <<<"$control" >/dev/null; then
					printf 'UNKNOWN: control %s (seed has no passing unseeded head at its build)\n' "$label"; unknown=1; continue
				fi ;;
			*) printf 'UNKNOWN: control %s has no supported kind\n' "$label"; unknown=1; continue ;;
			esac
			run_child "$control_broker" "$client" "$driver" "control:$label" "$out/controls/$label" "$source" "$test" "$selected" "$previous" "$source_id" "$seed" "$control_capacity" || { unknown=1; continue; }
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
	local evidence="$out/head/evidence.jsonl"
	[[ ${#groups[@]} -eq 0 ]] || evidence="$out/head/<group>/evidence.jsonl"
	printf '\nresult %s\nexpected: every head property PASS; causal controls caught\nobserved: head test=%s; evidence=%s\ncontrol: %s\nhead: %s\nBASELINE_SHA: %s\n' "$check${part:+ part $part}" "$verdict" "$evidence" "$controls" "$head" "${BASELINE_SHA:-}"
	jq -n --arg head "$head" --arg baseline "${BASELINE_SHA:-}" --argjson failure "$failure" --argjson unknown "$unknown" '{head:$head,baseline:$baseline,failure:$failure,unknown:$unknown}' >"$out/result.json"
	[[ "$failure" == 0 ]] || return 1
	[[ "$unknown" == 0 ]] || return 3
}

main() {
	[[ $# -gt 0 ]] || { usage >&2; return 2; }
	local mode="$1"; shift
	case "$mode" in build) build_mode "$@" ;; maintenance|locks|schema|judged|writer|redaction|facts|backfill|generation-lock|partitions|architecture|export|export-large|reader-resources) scenario_mode "$mode" "$@" ;; --help|-h) usage ;; *) usage >&2; return 2 ;; esac
}
main "$@"
