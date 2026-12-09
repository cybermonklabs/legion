#!/usr/bin/env bash
# No broker, database or builds: run the shared parsers against real test2json captures, and the
# release-inventory, image-label and capture-slot helpers against git repositories and an image
# label of the test's own.
# Captured in audit-fixture on 2026-12-06 with go test -json -count=1
# -run '^TestPasses$|^TestSkips$|^TestFails$' . (exit 1), and
# -run '^TestMissingName$' . (exit 0). Tests log/pass, skip, and fail respectively.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/audit-check-test.XXXXXX")"
trap 'rm -rf "$work"' EXIT
for name in test_verdict property_status head_property_status aggregate_status declaration_valid control_verdict patch_headers failure_sites \
	image_revision inventory_unknown inventory_file inventory_entry main_history release_inventory fill_capture_slot capture_exit \
	binary_matches capacity_required capacity_broker control_capacity_broker control_properties; do
	definition="$(sed -n "/^$name() {/,/^}/p" "$script_dir/audit-check.sh")"
	[[ -n "$definition" ]] || { printf 'FAIL: missing function %s\n' "$name"; exit 1; }
	eval "$definition"
done
failed=0
check() {
	local label="$1"; shift
	if "$@"; then printf 'PASS: %s\n' "$label"; else printf 'FAIL: %s\n' "$label"; failed=$((failed+1)); fi
}
fixtures="$script_dir/testdata/audit-check"
for row in 'TestPasses pass' 'TestSkips skip' 'TestFails fail' 'TestMissingName unknown'; do
	read -r name want <<<"$row"
	check "named event $name is $want" test "$(test_verdict "$fixtures/test2json-pass-skip-fail.jsonl" audit-fixture "$name")" = "$want"
done
check 'a package pass with no matching name is UNKNOWN' test "$(test_verdict "$fixtures/test2json-no-match.jsonl" audit-fixture TestMissingName)" = unknown
check 'the package must match as well as the test' test "$(test_verdict "$fixtures/test2json-pass-skip-fail.jsonl" another-package TestPasses)" = unknown
patch_declaration() { jq -cn --argjson fail "$1" --argjson pass "$2" '{check:"c-fixture",kind:"patch",seed:"",must_fail:$fail,must_pass:$pass}'; }
seed_declaration() { jq -cn --argjson fail "$1" --argjson pass "$2" '{check:"c-fixture",kind:"seed",seed:"fixture-fault",must_fail:$fail,must_pass:$pass}'; }
cat >"$work/evidence.jsonl" <<'EOF'
{"label":"control:fixture","property":"causal","case":"a","status":"FAIL"}
{"label":"control:fixture","property":"independent","case":"a","status":"PASS"}
{"label":"control:fixture","property":"","case":"scenario-complete","status":"PASS"}
EOF
declaration="$(patch_declaration '["causal"]' '["independent"]')"
check 'zero properties is UNKNOWN' test "$(property_status "$work/evidence.jsonl" control:fixture missing)" = UNKNOWN
check 'a control failure stays under its label' test "$(property_status "$work/evidence.jsonl" head causal)" = UNKNOWN
check 'a declared causal failure and independent pass catches the control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$declaration")" = PASS
check 'a skipped child is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture skip "$declaration")" = UNKNOWN
check 'a must-pass property that fails does not catch the control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["causal"]' '["causal"]')")" = FAIL
check 'a missing observation is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["missing"]' '[]')")" = UNKNOWN
check 'an unrelated failure is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["independent"]' '[]')")" = UNKNOWN
jq -c 'select(.property != "causal")' "$work/evidence.jsonl" >"$work/uncaused.jsonl"
check 'a patch with no must-fail property is not a catch' test "$(control_verdict "$work/uncaused.jsonl" control:fixture pass "$(patch_declaration '[]' '["independent"]')")" = UNKNOWN
jq -c 'select(.case != "scenario-complete")' "$work/evidence.jsonl" >"$work/unfinished.jsonl"
check 'a later fatal error cannot turn an earlier assertion into a catch' test "$(control_verdict "$work/unfinished.jsonl" control:fixture fail "$declaration")" = UNKNOWN
jq -c 'if .property == "independent" then .property="second-cause" | .status="FAIL" else . end' "$work/evidence.jsonl" >"$work/two-causes.jsonl"
check 'both declared causal failures are required' test "$(control_verdict "$work/two-causes.jsonl" control:fixture fail "$(patch_declaration '["causal","second-cause"]' '[]')")" = PASS
check 'one missing causal failure cannot catch a two-property control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["causal","second-cause"]' '[]')")" = UNKNOWN
cat >"$work/handled.jsonl" <<'EOF'
{"label":"control:seed","property":"seed-fault-observed","case":"altered-input","status":"PASS"}
{"label":"control:seed","property":"handled","case":"altered-input","status":"PASS"}
{"label":"control:seed","property":"","case":"scenario-complete","status":"PASS"}
EOF
handled="$(seed_declaration '[]' '["seed-fault-observed","handled"]')"
check 'a handled seed whose observed fault was handled by a passing child is caught' test "$(control_verdict "$work/handled.jsonl" control:seed pass "$handled")" = PASS
check 'a handled seed whose child failed outside its properties is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed fail "$handled")" = UNKNOWN
check 'a skipped handled seed is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed skip "$handled")" = UNKNOWN
jq -c 'if .property == "handled" then .status="FAIL" else . end' "$work/handled.jsonl" >"$work/mishandled.jsonl"
check 'a handling property that fails after its fault was observed fails the check' test "$(control_verdict "$work/mishandled.jsonl" control:seed fail "$handled")" = FAIL
jq -c 'select(.property != "seed-fault-observed")' "$work/handled.jsonl" >"$work/uninjected.jsonl"
check 'a handled seed with no injection observation is UNKNOWN' test "$(control_verdict "$work/uninjected.jsonl" control:seed pass "$handled")" = UNKNOWN
jq -c 'select(.property != "seed-fault-observed")' "$work/mishandled.jsonl" >"$work/uninjected-failure.jsonl"
check 'a failed handling property with no injection observation is UNKNOWN' test "$(control_verdict "$work/uninjected-failure.jsonl" control:seed fail "$handled")" = UNKNOWN
jq -c 'if .property == "seed-fault-observed" then .status="FAIL" else . end' "$work/handled.jsonl" >"$work/unreached.jsonl"
check 'a seed whose fault failed to reach the code is UNKNOWN' test "$(control_verdict "$work/unreached.jsonl" control:seed fail "$handled")" = UNKNOWN
{ cat "$work/handled.jsonl"; echo '{"label":"control:seed","property":"unrelated","case":"altered-input","status":"FAIL"}'; } >"$work/unrelated.jsonl"
check 'an unrelated failure beside a handled seed is UNKNOWN' test "$(control_verdict "$work/unrelated.jsonl" control:seed fail "$handled")" = UNKNOWN
jq -c 'select(.case != "scenario-complete")' "$work/handled.jsonl" >"$work/handled-unfinished.jsonl"
check 'a handled seed with an incomplete scenario is UNKNOWN' test "$(control_verdict "$work/handled-unfinished.jsonl" control:seed pass "$handled")" = UNKNOWN
jq -c 'if .property == "handled" then .status="SKIP" else . end' "$work/handled.jsonl" >"$work/unparsed.jsonl"
check 'a property row with no PASS or FAIL status is UNKNOWN' test "$(control_verdict "$work/unparsed.jsonl" control:seed pass "$handled")" = UNKNOWN
check 'a seed that declares no injection observation is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed pass "$(seed_declaration '[]' '["handled"]')")" = UNKNOWN
check 'a seed that judges only its injection is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed pass "$(seed_declaration '[]' '["seed-fault-observed"]')")" = UNKNOWN
jq -c 'if .property == "handled" then .property="falsified" | .status="FAIL" else . end' "$work/handled.jsonl" >"$work/falsified.jsonl"
asserted="$(seed_declaration '["falsified"]' '["seed-fault-observed"]')"
check 'an assertion-fail seed whose observed fault fails its property is caught' test "$(control_verdict "$work/falsified.jsonl" control:seed fail "$asserted")" = PASS
jq -c 'select(.property != "seed-fault-observed")' "$work/falsified.jsonl" >"$work/falsified-uninjected.jsonl"
check 'an assertion-fail seed with no injection observation is UNKNOWN' test "$(control_verdict "$work/falsified-uninjected.jsonl" control:seed fail "$asserted")" = UNKNOWN
cat >"$work/control.seed" <<'EOF'
# check: c-fixture
# must fail: first
# must fail: second
# must pass: independent
# seed: fixture-fault
EOF
check 'seed headers preserve multiple fail and pass declarations' jq -e '.check == "c-fixture" and .seed == "fixture-fault" and .must_fail == ["first","second"] and .must_pass == ["independent"]' <<<"$(patch_headers "$work/control.seed")"
cat >"$work/handled.seed" <<'EOF'
# check: c-fixture
# must pass: seed-fault-observed
# must pass: handled
# seed: fixture-fault
EOF
refused() { ! "$@"; }
check 'a handled-fault seed header with no must-fail line is a valid declaration' declaration_valid "$(patch_headers "$work/handled.seed" | jq -c '. + {kind:"seed"}')"
check 'a seed header without its injection observation is refused' refused declaration_valid "$(patch_headers "$work/control.seed" | jq -c '. + {kind:"seed"}')"
# reader-resources judges a property several head groups list across all of them.
cat >"$work/group-pass.jsonl" <<'EOF'
{"label":"head","property":"shared","case":"a","status":"PASS"}
{"label":"head","property":"","case":"scenario-complete","status":"PASS"}
EOF
jq -c 'if .property == "shared" then .status="FAIL" else . end' "$work/group-pass.jsonl" >"$work/group-fail.jsonl"
jq -c 'select(.case != "scenario-complete")' "$work/group-pass.jsonl" >"$work/group-unfinished.jsonl"
check 'a group property that passed in a passing, complete group run is PASS' test "$(head_property_status "$work/group-pass.jsonl" pass shared)" = PASS
check 'a group pass without its own scenario-complete is UNKNOWN' test "$(head_property_status "$work/group-unfinished.jsonl" pass shared)" = UNKNOWN
check 'a group pass whose named test failed is UNKNOWN' test "$(head_property_status "$work/group-pass.jsonl" fail shared)" = UNKNOWN
check 'a group that never ran is UNKNOWN' test "$(head_property_status "$work/group-missing.jsonl" unknown shared)" = UNKNOWN
check 'a property every listing group passed is PASS' test "$(aggregate_status PASS PASS)" = PASS
check 'FAIL in any listing group wins over PASS' test "$(aggregate_status PASS "$(head_property_status "$work/group-fail.jsonl" fail shared)")" = FAIL
check 'FAIL in any listing group wins over UNKNOWN' test "$(aggregate_status UNKNOWN FAIL PASS)" = FAIL
check 'a missing listing group leaves the property UNKNOWN' test "$(aggregate_status PASS "$(head_property_status "$work/group-missing.jsonl" unknown shared)")" = UNKNOWN
check 'a listing group pass without its scenario-complete leaves the property UNKNOWN' test "$(aggregate_status PASS "$(head_property_status "$work/group-unfinished.jsonl" pass shared)")" = UNKNOWN
check 'a property no group judged is UNKNOWN' test "$(aggregate_status)" = UNKNOWN
# reader-resources' head properties are the union of its groups' (scenario_mode), so a renamed
# property is renamed in both.
mode_block() { sed -n "/^\t$1) check=/,/;;\$/p" "$script_dir/audit-check.sh"; }
listed="$(mode_block reader-resources | sed -n 's/^\t\tproperties=\([a-z0-9,-]*\) ;;$/\1/p' | tr ',' '\n' | sort)"
grouped="$(mode_block reader-resources | sed -n 's/^\t\t\t[a-z-]*=\([a-z0-9,-]*\)$/\1/p' | tr ',' '\n' | sort -u)"
check "reader-resources' properties are the union of its groups'" test "${listed:-none listed}" = "$grouped"
# A writer control runs the head's whole writer scenario, a seed with its seed-fault-observed too;
# a control of any other mode requests only its declared properties (control_properties). Each is
# compared as a sorted list, so order does not count and a duplicate, which the driver refuses,
# does. The head lists and the writer controls are the script's and testdata's own.
mode_properties() { sed -n "s/^\t$1) check=[^;]*; test=[^;]*; properties=\([a-z0-9,-]*\) ;;\$/\1/p" "$script_dir/audit-check.sh"; }
property_list() { tr ',' '\n' <<<"$1" | sort; }
selects() { # <mode> <head properties> <control declaration JSON> <expected properties>
	test "$(property_list "$(control_properties "$1" "$2" "$3")")" = "$(property_list "$4")"
}
writer_head="$(mode_properties writer)"
check 'the writer head lists its properties' test -n "$writer_head"
for patch_file in "$script_dir"/testdata/audit-mutants/writer-*.patch; do
	writer_control="$(patch_headers "$patch_file" | jq -c '. + {kind:"patch"}')"
	check "writer patch control $(basename "$patch_file" .patch) selects exactly the head's writer properties" \
		selects writer "$writer_head" "$writer_control" "$writer_head"
done
writer_seed="$(patch_headers "$script_dir/testdata/audit-seeds/writer-missing-held-case.seed" | jq -c '. + {kind:"seed"}')"
check "the writer seed control selects the head's writer properties and its seed-fault-observed" \
	selects writer "$writer_head" "$writer_seed" "$writer_head,seed-fault-observed"
maintenance_head="$(mode_properties maintenance)"
check 'the maintenance head lists its properties' test -n "$maintenance_head"
check 'a maintenance control selects only its declared properties' selects maintenance "$maintenance_head" \
	"$(patch_declaration '["test-page-bound-cluster-refused"]' '["test-page-bound-store-refused","test-page-bound-ordinary-refused"]')" \
	test-page-bound-ordinary-refused,test-page-bound-cluster-refused,test-page-bound-store-refused
# A failed test's failure sites keep its own output lines' file:line and none of their text.
cat >"$work/failed-setup.jsonl" <<'EOF'
{"Action":"run","Test":"TestParent/setup"}
{"Action":"output","Test":"TestParent/setup","Output":"    driver_test.go:94: the startup drain did not finish: caller-text-sentinel\n"}
{"Action":"output","Test":"TestParent/setup","Output":"    rig_test.go:361: second line\n"}
{"Action":"output","Test":"TestParent/setup","Output":"a line with no site\n"}
{"Action":"fail","Test":"TestParent/setup"}
{"Action":"run","Test":"TestParent/fine"}
{"Action":"output","Test":"TestParent/fine","Output":"    driver_test.go:120: a log of a passing test\n"}
{"Action":"pass","Test":"TestParent/fine"}
EOF
sites="$(failure_sites "$work/failed-setup.jsonl")"
check "a failed test's failure sites are its lines' file:line" test "$sites" = '[{"test":"TestParent/setup","at":"driver_test.go:94"},{"test":"TestParent/setup","at":"rig_test.go:361"}]'
check 'failure sites hold none of the output text' refused grep -q sentinel <<<"$sites"
status=0
bash "$script_dir/audit-check.sh" nonexistent >"$work/usage" 2>&1 || status=$?
check 'an undelivered mode is a usage error' test "$status" = 2
status=0
bash "$script_dir/audit-check.sh" build --source-root "$work" --head fixture --out "$work/build" --checks 'c-export-fence,export' >"$work/usage" 2>&1 || status=$?
check 'a --checks entry that is no check id is a usage error' test "$status" = 2
check 'the --checks argument check, not a later one, refused that entry' grep -q '^usage: audit-check.sh build' "$work/usage"
status=0
bash "$script_dir/audit-check.sh" build --source-root "$work" --head fixture --out "$work/build" --broker-only --checks c-export-fence >"$work/usage" 2>&1 || status=$?
check 'a broker-only build takes no --checks' test "$status" = 2
check 'the broker-only argument check, not a later one, refused that build' grep -q '^usage: audit-check.sh build' "$work/usage"
check 'a capture that failed writer-compatibility fails the writer scenario' test "$(capture_exit writer 1; echo "status=$?")" = $'FAIL: head writer-compatibility (a real release capture failed it)\nstatus=1'
check 'a capture that failed leaves backfill UNKNOWN' test "$(capture_exit backfill 1; echo "status=$?")" = 'status=3'
check 'a capture that did not pass for another reason leaves writer UNKNOWN' test "$(capture_exit writer 3; echo "status=$?")" = 'status=3'

# Variant records must prove the same source/patch before a tagged scenario can select one.
# Distinct executable fixture files provide hashes for validation. No fixture program runs.
mkdir -p "$work/variants"
for variant in head head-capacity mutant mutant-capacity; do
	printf 'fixture binary: %s\n' "$variant" >"$work/variants/$variant"
	chmod +x "$work/variants/$variant"
done
printf 'fixture patch\n' >"$work/variants/control.patch"
variant_record() { # <name> <source root> <patch sha or empty> <flags JSON>
	local hash
	hash="$(sha256sum "$work/variants/$1")"
	jq -cn --arg path "$work/variants/$1" --arg sha "${hash%% *}" --arg source "$2" --arg patch "$3" --argjson flags "$4" \
		'{path:$path,sha256:$sha,source_root:$source,head:"fixture-head",flags:$flags} + (if $patch == "" then {} else {patch_sha256:$patch} end)'
}
ordinary_flags='["-p=1","-trimpath"]'
tagged_flags='["-p=1","-trimpath","-tags","cipher_test_time_unit"]'
patch_sha="$(sha256sum "$work/variants/control.patch")"; patch_sha="${patch_sha%% *}"
head_record="$(variant_record head "$work/head-source" "" "$ordinary_flags")"
head_capacity="$(variant_record head-capacity "$work/head-source" "" "$tagged_flags")"
mutant_record="$(variant_record mutant "$work/mutant-source" "$patch_sha" "$ordinary_flags")"
mutant_capacity="$(variant_record mutant-capacity "$work/mutant-source" "$patch_sha" "$tagged_flags")"
head_manifest="$(jq -cn --argjson broker "$head_record" --argjson capacity "$head_capacity" '{head:"fixture-head",broker:$broker,capacity_broker:$capacity}')"
variant_control="$(jq -cn --argjson binary "$mutant_record" --argjson capacity "$mutant_capacity" --arg patch "$work/variants/control.patch" \
	'{kind:"patch",binary:$binary,capacity_binary:$capacity,patch:$patch,must_fail:["replay-reconciles"],must_pass:[]}')"
check 'a required tagged variant cannot be absent' refused control_capacity_broker "$(jq -c 'del(.capacity_binary)' <<<"$variant_control")" "$head_manifest"
check 'a clean tagged head cannot stand in for the mutant' refused control_capacity_broker "$(jq -c --argjson head "$head_capacity" '.capacity_binary=$head' <<<"$variant_control")" "$head_manifest"
for field in head source_root patch_sha256; do
	changed="$(jq -c --arg field "$field" '.capacity_binary[$field]="different"' <<<"$variant_control")"
	check "a tagged variant with another $field is refused" refused control_capacity_broker "$changed" "$head_manifest"
done
check 'a variant whose recorded flags lack the test tag is refused' refused control_capacity_broker "$(jq -c --argjson flags "$ordinary_flags" '.capacity_binary.flags=$flags' <<<"$variant_control")" "$head_manifest"
check 'a record whose patch does not match the applied patch is refused' refused control_capacity_broker "$(jq -c '.binary.patch_sha256="other" | .capacity_binary.patch_sha256="other"' <<<"$variant_control")" "$head_manifest"
printf '# changed bytes\n' >>"$work/variants/mutant-capacity"
check 'a tagged executable changed after recording is refused' refused control_capacity_broker "$variant_control" "$head_manifest"
check 'an inapplicable tagged control record is refused' refused control_capacity_broker "$(jq -c '.must_fail=["rss-delta"]' <<<"$variant_control")" "$head_manifest"
seed_control="$(jq -cn --argjson binary "$head_record" --argjson capacity "$head_capacity" \
	'{kind:"seed",binary:$binary,capacity_binary:$capacity,must_fail:[],must_pass:["replay-reconciles","seed-fault-observed"]}')"
check 'a replay seed with no tagged variant is refused' refused control_capacity_broker "$(jq -c 'del(.capacity_binary)' <<<"$seed_control")" "$head_manifest"

# The release inventories run git in repositories of the test's own, from the test's own directory,
# under a home of the test's and with no git, jj, Legion, GitHub, SSH or session-store variable of
# the process, and with no directory on PATH whose git is a pod's git wrapper
# (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md). A docker on PATH
# prints the fixture image's revision label, so no container runtime runs.
while IFS= read -r name; do
	case "$name" in GIT_* | JJ_* | LEGION_* | GH_* | GITHUB_* | OMP_SESSION_* | SSH_AUTH_SOCK | SSH_ASKPASS) unset "$name" ;; esac
done < <(compgen -e)
fixture_path=""
IFS=: read -r -a path_dirs <<<"$PATH"
for dir in "${path_dirs[@]}"; do
	[[ "$(readlink -f "$dir/git" 2>/dev/null)" == /opt/legion/bin/git ]] || fixture_path="${fixture_path:+$fixture_path:}$dir"
done
export PATH="$fixture_path"
export HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" XDG_STATE_HOME="$work/home/.state" \
	GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file GIT_TERMINAL_PROMPT=0 \
	GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.com GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.com
mkdir -p "$HOME" "$work/bin"
cd "$work"
inventory_path=packages/envoy/internal/cipher/store/audit_writer_test.go
commit_file() { # <repository> <file> <content> <message>: commits content as file and prints the commit
	mkdir -p "$(dirname "$1/$2")" && printf '%s' "$3" >"$1/$2" && git -C "$1" add -- "$2" && git -C "$1" commit -q -m "$4" && git -C "$1" rev-parse HEAD
}
sha_of() { # <text>: prints the SHA-256 of text
	local hash
	hash="$(printf '%s' "$1" | sha256sum)" && printf '%s\n' "${hash%% *}"
}
inventory_text=$'package store\n\nvar everyAuditRow = []auditRow{\n\t{"grant.moved", "enroll.moveHeld", "{from,to}"},\n}\n'
without_text=$'package store\n\nvar unrelated = 1\n'
# A file that names everyAuditRow only in a comment and a string declares no inventory: the driver
# reads past it to the next recorded file (writerReleaseInventory).
mentioned_text=$'// everyAuditRow arrives in a later commit.\npackage store\n\nvar planned = "everyAuditRow"\n'
git init -q -b main "$work/origin"
git -C "$work/origin" config uploadpack.allowFilter true
git -C "$work/origin" config uploadpack.allowReachableSHA1InWant true
mkdir -p "$work/origin/.github/scripts"
cp -- "$script_dir/../../../.github/scripts/fetch-depth-if-shallow.sh" "$work/origin/.github/scripts/"
git -C "$work/origin" add -- .github/scripts/fetch-depth-if-shallow.sh
predates="$(commit_file "$work/origin" README 'one' 'before any inventory file')"
without="$(commit_file "$work/origin" "$inventory_path" "$without_text" 'the file, naming no inventory')"
mentioned="$(commit_file "$work/origin" "$inventory_path" "$mentioned_text" 'the file, naming the inventory only in a comment and a string')"
earliest="$(commit_file "$work/origin" "$inventory_path" "$inventory_text" 'the inventory')"
commit_file "$work/origin" README 'two' 'a later change' >/dev/null
git -C "$work/origin" checkout -q -b release "$predates"
release="$(commit_file "$work/origin" README 'release' 'a release made before the inventory')"
git -C "$work/origin" checkout -q main
# A clone without file contents holds every commit of the test's repository, and git fetches each
# file from it as it reads one.
git clone -q --filter=blob:none "file://$work/origin" "$work/whole"
printf 'package store\n\nvar everyAuditRow = []auditRow{{"k", "s", "v"}}\n' >"$work/head-catalog.go"
check 'a commit that holds the inventory file has it copied' test "$(inventory_file "$work/whole" "$earliest" "$work/copy.go")" = present
check 'the copy is that commit'"'"'s file' cmp -s "$work/copy.go" <(printf '%s' "$inventory_text")
check 'a file that names everyAuditRow only in a comment and a string is copied for the driver to read' test "$(inventory_file "$work/whole" "$mentioned" "$work/copy.go")" = present
check 'a commit with no such file has none' test "$(inventory_file "$work/whole" "$predates" "$work/copy.go")" = absent
check 'a commit git cannot read is no commit without the file' refused inventory_file "$work/whole" 0000000000000000000000000000000000000001 "$work/copy.go"
head_sha="$(sha256sum "$work/head-catalog.go")"
head_sha="${head_sha%% *}"
# The files of main's first-parent line, oldest first, and the head's: the driver reads them after
# the release's own, and takes the first that declares everyAuditRow. Here that is the earliest
# commit's, after the file that names no inventory and the one that names it only in a comment.
main_files="$(jq -cn --arg without "$without" --arg wsha "$(sha_of "$without_text")" --arg mentioned "$mentioned" --arg msha "$(sha_of "$mentioned_text")" \
	--arg earliest "$earliest" --arg esha "$(sha_of "$inventory_text")" \
	'[{origin:"earliest-main",commit:$without,sha256:$wsha},{origin:"earliest-main",commit:$mentioned,sha256:$msha},{origin:"earliest-main",commit:$earliest,sha256:$esha}]')"
head_file="$(jq -cn --arg sha "$head_sha" '{origin:"head",commit:"head-fixture",sha256:$sha}')"
recorded() { # <inventory.json> <expected entries JSON>: the record lists exactly those files, each copied under its directory
	jq -e --argjson want "$2" --arg files "$(dirname "$1")/files/" \
		'.state == "resolved" and [.candidates[] | {origin,commit,sha256}] == $want and all(.candidates[]; .file | startswith($files))' "$1" >/dev/null &&
		jq -r '.candidates[] | "\(.sha256)  \(.file)"' "$1" | sha256sum --check --status
}
check 'the build records the file of its own release commit' release_inventory "$work/whole" "$earliest" "$work/head-catalog.go" head-fixture "$work/inventory-own"
check 'a release'"'"'s own file comes first, then main'"'"'s files and the head'"'"'s' recorded "$work/inventory-own/inventory.json" \
	"$(jq -cn --arg release "$earliest" --arg sha "$(sha_of "$inventory_text")" --argjson main "$main_files" --argjson head "$head_file" '[{origin:"own",commit:$release,sha256:$sha}] + $main + [$head]')"
check 'the own record names its release commit' jq -e --arg release "$earliest" '.release_commit == $release' "$work/inventory-own/inventory.json"
check 'the build records the file of a release that names the inventory only in a comment' release_inventory "$work/whole" "$mentioned" "$work/head-catalog.go" head-fixture "$work/inventory-mentioned"
check 'that release'"'"'s file comes first, and main'"'"'s declaration is still recorded after it' recorded "$work/inventory-mentioned/inventory.json" \
	"$(jq -cn --arg release "$mentioned" --arg sha "$(sha_of "$mentioned_text")" --argjson main "$main_files" --argjson head "$head_file" '[{origin:"own",commit:$release,sha256:$sha}] + $main + [$head]')"
check 'the build records main'"'"'s files for a release that predates the file' release_inventory "$work/whole" "$predates" "$work/head-catalog.go" head-fixture "$work/inventory-earliest"
check 'a release with no file of its own records main'"'"'s files and the head'"'"'s' recorded "$work/inventory-earliest/inventory.json" \
	"$(jq -cn --argjson main "$main_files" --argjson head "$head_file" '$main + [$head]')"
git init -q -b main "$work/origin-none"
git -C "$work/origin-none" config uploadpack.allowFilter true
none="$(commit_file "$work/origin-none" README 'one' 'a history with no inventory')"
git clone -q --filter=blob:none "file://$work/origin-none" "$work/whole-none"
check 'the build records the head'"'"'s file while main has none' release_inventory "$work/whole-none" "$none" "$work/head-catalog.go" head-fixture "$work/inventory-head"
check 'the head'"'"'s file is then the only one' recorded "$work/inventory-head/inventory.json" "[$head_file]"
git clone -q --depth 1 --single-branch --branch release "file://$work/origin" "$work/shallow"
check 'the shallow fixture lacks main and the release commit'"'"'s parents' test "$(git -C "$work/shallow" rev-parse --is-shallow-repository)" = true
check 'the build records main'"'"'s files from a shallow checkout' release_inventory "$work/shallow" "$release" "$work/head-catalog.go" head-fixture "$work/inventory-shallow"
check 'a shallow checkout fetches main whole before it lists main'"'"'s files' recorded "$work/inventory-shallow/inventory.json" \
	"$(jq -cn --argjson main "$main_files" --argjson head "$head_file" '$main + [$head]')"
git clone -q --depth 1 --single-branch --branch release "file://$work/origin" "$work/shallow-missing"
check 'the missing-release fixture is shallow' test "$(git -C "$work/shallow-missing" rev-parse --is-shallow-repository)" = true
check 'the fixture origin holds the missing release commit' git -C "$work/origin" rev-parse --verify -q "$earliest^{commit}"
check 'the shallow fixture cannot read the release commit before its fetch' refused git -C "$work/shallow-missing" rev-parse --verify -q "$earliest^{commit}"
check 'the build fetches a missing release commit through the repository helper' release_inventory "$work/shallow-missing" "$earliest" "$work/head-catalog.go" head-fixture "$work/inventory-fetched"
check 'the fetched release'"'"'s own inventory file precedes main'"'"'s files and the head'"'"'s' recorded "$work/inventory-fetched/inventory.json" \
	"$(jq -cn --arg release "$earliest" --arg sha "$(sha_of "$inventory_text")" --argjson main "$main_files" --argjson head "$head_file" '[{origin:"own",commit:$release,sha256:$sha}] + $main + [$head]')"
check 'the fetched record names its release commit' jq -e --arg release "$earliest" '.release_commit == $release' "$work/inventory-fetched/inventory.json"
check 'a release commit git can neither read nor fetch records no inventory' release_inventory "$work/whole" 0000000000000000000000000000000000000001 "$work/head-catalog.go" head-fixture "$work/inventory-missing"
check 'an unreadable release commit is UNKNOWN, never a stand-in' jq -e '.state == "unknown" and (.reason | length > 0) and has("candidates") == false' "$work/inventory-missing/inventory.json"
check 'a release that names no full commit records no inventory' release_inventory "$work/whole" "${earliest:0:12}" "$work/head-catalog.go" head-fixture "$work/inventory-short"
check 'a short release id is UNKNOWN' jq -e '.state == "unknown"' "$work/inventory-short/inventory.json"
cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
# The fixture image's metadata: what `docker image inspect --format` prints of its revision label,
# or docker's failure for an image it does not hold.
[[ "$1 $2" == "image inspect" && -f "$AUDIT_FIXTURE_LABEL" ]] || exit 1
cat "$AUDIT_FIXTURE_LABEL"
EOF
chmod +x "$work/bin/docker"
export PATH="$work/bin:$PATH" AUDIT_FIXTURE_LABEL="$work/label"
printf '%s\n' "$earliest" >"$work/label"
check 'the pinned image'"'"'s revision label names its commit' test "$(image_revision fixture-image)" = "$earliest"
for row in 'empty:' 'short:abc1234' 'no commit id:main'; do
	printf '%s\n' "${row#*:}" >"$work/label"
	check "an image revision label that is ${row%%:*} is refused" refused image_revision fixture-image
done
rm -f "$work/label"
check 'an image docker cannot inspect has no revision' refused image_revision fixture-image

# A capture slot is reused only when its record and corpus hold the expected release, catalog,
# driver and inventory provenance and a complete corpus of the current version, held to one of
# the release's recorded inventory files.
expected="$(jq -cn '{release:"previous",source:"fixture-image",broker_sha256:"b",agent_secrets_sha256:"a",catalog_sha256:"c",driver_sha256:"d",
	inventory:{release_commit:"r",candidates:[{origin:"earliest-main",commit:"m",sha256:"n"},{origin:"earliest-main",commit:"s",sha256:"h"},{origin:"head",commit:"hd",sha256:"hh"}]}}')"
publish() { # <slot> <corpus JSON>: publishes the corpus in slot as a capture of the expected provenance
	local hash
	mkdir -p "$1" && printf '%s\n' "$2" >"$1/corpus.json" && hash="$(sha256sum "$1/corpus.json")" &&
		jq --arg corpus "${hash%% *}" '. + {corpus_sha256:$corpus}' <<<"$expected" >"$1/capture.json"
}
corpus='{"version":2,"complete":true,"source":"fixture-image","broker_sha256":"b","catalog_sha256":"c","cases":[{"case":"x"}],"inventory":{"release_commit":"r","source_commit":"s","sha256":"h","origin":"earliest-main","rows":[]}}'
mkdir -p "$work/slots"
publish "$work/slots/kept" "$corpus"
check 'a slot of the expected release, held to one of its recorded inventory files, is reused' fill_capture_slot previous "$work" "$work/driver" "$work/attempt-kept" "$work/slots" "$work/slots/kept" "$expected"
publish "$work/slots/other" "$(jq -c '.inventory.source_commit = "another"' <<<"$corpus")"
check 'a slot whose corpus was held to a file the record does not list is refused' refused fill_capture_slot previous "$work" "$work/driver" "$work/attempt-other" "$work/slots" "$work/slots/other" "$expected"
publish "$work/slots/release" "$(jq -c '.inventory.release_commit = "another"' <<<"$corpus")"
check 'a slot whose corpus names another release commit is refused' refused fill_capture_slot previous "$work" "$work/driver" "$work/attempt-release" "$work/slots" "$work/slots/release" "$expected"
publish "$work/slots/old" "$(jq -c '.version = 1' <<<"$corpus")"
check 'a slot of corpus version 1 is refused' refused fill_capture_slot previous "$work" "$work/driver" "$work/attempt-old" "$work/slots" "$work/slots/old" "$expected"
publish "$work/slots/changed" "$corpus"
jq -c '.cases = [{"case":"y"}]' <<<"$corpus" >"$work/slots/changed/corpus.json"
check 'a slot whose corpus changed after its record was written is refused' refused fill_capture_slot previous "$work" "$work/driver" "$work/attempt-changed" "$work/slots" "$work/slots/changed" "$expected"
if [[ "$failed" != 0 ]]; then printf 'audit-check.test: %s failed\n' "$failed"; exit 1; fi
echo 'audit-check.test: passed'
