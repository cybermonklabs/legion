# shellcheck shell=bash
# packages/envoy/scripts/lib/judge-check-controls.sh
#
# Shared proof helpers for judge-check.sh's checks, a1-a6 and b1-b5 most of all: the one
# disposable control tree of a run, its edits and its broker build, strict Go test classification
# (never treating skips, build errors or missing seams as passes), mutable stand routes, named
# barriers, per-key approval page submission, isolated broker reread, and the classified source
# audit for removed numeric judge-tag symbols and flags.

# test_pg_url returns the isolated Postgres server URL for Go tests run inside a
# selector, never OMP_SESSION_SQL_DSN_FILE: DEV_BROKER_POSTGRES_URL where it is set, else the
# server of the stack's own database (STACK_DB_URL, which start_stack sets).
test_pg_url() {
	if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ]; then
		printf '%s' "$DEV_BROKER_POSTGRES_URL"
	elif [[ "${STACK_DB_URL:-}" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
		printf '%s/postgres%s' "${BASH_REMATCH[1]}" "${BASH_REMATCH[3]:-}"
	else
		echo "judge-check: no Postgres server for a named test: set DEV_BROKER_POSTGRES_URL or start the stack first" >&2
		return 1
	fi
}

# use_control_tree points CONTROL_TREE at the one directory every control of a run makes its
# disposable copy of this module in, $WORK_DIR/control-tree, and names the control <label> for it.
# Go keys its build cache by a package's absolute directory, so one directory lets each control's
# test run and broker build reuse every package the control left unchanged, where a copy at a new
# directory compiles the whole module again. copy_envoy_tree empties the directory first, so each
# control still starts from a fresh copy, and no control reads its copy once the next one starts:
# a control broker is built to a binary under $WORK_DIR, outside the copy. Under --keep-stack the
# copy the previous control left is moved aside first, to control-tree-<its label>, so every
# control's copy is kept for a person to look at.
use_control_tree() { # <label>
	CONTROL_TREE="$WORK_DIR/control-tree"
	if [ "${KEEP_STACK:-false}" = true ] && [ -n "${CONTROL_TREE_LABEL:-}" ] && [ -d "$CONTROL_TREE" ]; then
		mv "$CONTROL_TREE" "$CONTROL_TREE-$CONTROL_TREE_LABEL"
	fi
	CONTROL_TREE_LABEL="$1"
}

# copy_envoy_tree copies packages/envoy into a disposable directory under WORK_DIR, emptied first.
copy_envoy_tree() { # <dest dir>
	local dest="$1"
	rm -rf "$dest"
	mkdir -p "$dest"
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./node_modules .) | tar -xf - -C "$dest"
}

# mutate_file runs a Perl replacement script against one file in a disposable copy.
# The Perl script dies nonzero unless every expected seam matches the exact count.
mutate_file() { # <file> <perl script>
	perl -0777 -pi -e "$2" "$1"
}

# build_control_broker builds ./cmd/cipherd from a disposable tree with -p 1.
build_control_broker() { # <tree> <binary> <log>
	(cd "$1" && GOWORK=off go build -p 1 -o "$2" ./cmd/cipherd) >"$3" 2>&1
}

# run_named_go_test runs one Go test -run pattern verbatim (supporting slash-separated
# subtest patterns such as ^TestFoo$/^subtest$) in a tree against test_pg_url().
run_named_go_test() { # <tree> <pkg> <run pattern> <log>
	local tree="$1" pkg="$2" regex="$3" log="$4" db
	db="$(test_pg_url)"
	(
		cd "$tree" &&
			GOWORK=off \
				BROKER_TEST_DATABASE_URL="$db" \
				DISPATCH_TEST_DATABASE_URL="$db" \
				go test -p 1 -v -count=1 -run "$regex" "./${pkg}"
	) >"$log" 2>&1
}
# GO_TEST_UNPROVEN matches the Go test output that proves nothing either way: a build or setup
# failure, a SKIP at any depth, a package with no test files, or a -run that selected no test.
GO_TEST_UNPROVEN='\[build failed\]|\[setup failed\]|^[[:space:]]*--- SKIP:|\[no test files\]|testing: warning: no tests to run'

# go_test_passed returns 0 only when the Go test exited 0, ran at least one PASS
# and recorded none of GO_TEST_UNPROVEN.
go_test_passed() { # <exit code> <log>
	[ "$1" = 0 ] &&
		grep -qE '^--- PASS:' "$2" &&
		! grep -qE "$GO_TEST_UNPROVEN" "$2"
}

# go_test_failed_assertion returns 0 only when the Go test exited nonzero on an actual test
# assertion (--- FAIL:) whose output holds the expected failure text, the named test's own
# t.Fatalf or t.Errorf words, and never on a build failure, setup failure, skip or empty test
# selection (GO_TEST_UNPROVEN). A control that names no expected text proves nothing and is
# refused: a test that failed for another reason than the one the control is about is no control.
go_test_failed_assertion() { # <exit code> <log> <expected grep -E pattern>
	[ "$1" != 0 ] &&
		[ -n "${3:-}" ] &&
		grep -qE '^--- FAIL:' "$2" &&
		! grep -qE "$GO_TEST_UNPROVEN" "$2" &&
		grep -qE "$3" "$2"
}

# go_test_summary is one line of what a named Go test's run said: each test's PASS, FAIL or SKIP
# line, each assertion's file:line line, and a build or setup failure.
go_test_summary() { # <log>
	grep -E '^[[:space:]]*--- (PASS|FAIL|SKIP):|[[:alnum:]_]+_test\.go:[0-9]+:|FAIL[[:space:]]|\[build failed\]|\[setup failed\]' "$1" 2>/dev/null | cut -c1-300 | tr '\n' ' '
}

# run_control_test_and_assert mutates a disposable copy, runs one named Go test and asserts that
# it fails on its assertion with the expected failure text, rather than compiling, skipping or
# failing for another reason. Leaves CONTROL_TREE and CONTROL_LOG set for callers that also build a
# broker.
run_control_test_and_assert() { # <label> <file-rel> <perl> <pkg> <regex> <pattern> <sentence>
	local label="$1" rel="$2" script="$3" pkg="$4" regex="$5" pat="$6" sentence="$7"
	use_control_tree "$label"
	CONTROL_LOG="$WORK_DIR/ctrl-$label-test.log"
	copy_envoy_tree "$CONTROL_TREE"
	if ! mutate_file "$CONTROL_TREE/$rel" "$script" 2>"$WORK_DIR/ctrl-$label-mutate.err"; then
		control "UNKNOWN ($label): seam did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-$label-mutate.err")"
		fail "$sentence — UNKNOWN, seam did not match"
		return 1
	fi
	local rc=0
	run_named_go_test "$CONTROL_TREE" "$pkg" "$regex" "$CONTROL_LOG" || rc=$?
	local summary
	summary="$(go_test_summary "$CONTROL_LOG")"
	control "$label ($pkg::$regex): exit=$rc, expected failure text /$pat/ — $summary"
	if go_test_failed_assertion "$rc" "$CONTROL_LOG" "$pat"; then
		pass "$sentence, on its failure text /$pat/ — $summary"
		return 0
	fi
	fail "$sentence, on its failure text /$pat/ — exit=$rc, $summary"
	return 1
}

# write_next_gen_profiles copies <src json> to <dst file> with .generation set to
# max(profile_generation)+1 from policy_revisions so Head.Admits accepts the new
# profile file or policy configuration.
write_next_gen_profiles() { # <src json> <dst file>
	local src="$1" dst="$2" next_gen
	next_gen="$(psql_stack -c "select coalesce(max(profile_generation), 0) + 1 from policy_revisions")"
	jq --argjson g "$next_gen" '.generation = $g' "$src" >"$dst"
}

# _broker_gen_args inspects [NAME=value...] overrides and the database's current max
# profile_generation. Whenever BROKER_PROFILES_FILE is passed, a policy-configuration
# setting is overridden, or cur_gen > 0, it writes a disposable profiles copy at
# cur_gen + 1 into $WORK_DIR and puts the rewritten argument list into GEN_BROKER_ARGS.
_broker_gen_args() { # <label> [NAME=value...]
	local label="$1"
	shift
	local cur_gen src_prof="$AIRLOCK_PROFILES_FILE" need_bump=0 arg
	cur_gen="$(psql_stack -c "select coalesce(max(profile_generation), 0) from policy_revisions")"
	if [ "${cur_gen:-0}" -gt 0 ]; then
		need_bump=1
	fi
	GEN_BROKER_ARGS=()
	for arg in "$@"; do
		case "$arg" in
		BROKER_PROFILES_FILE=*)
			src_prof="${arg#BROKER_PROFILES_FILE=}"
			need_bump=1
			;;
		BROKER_PROJECT_ACCESS_URL=* | BROKER_DIRECTORY_URL=* | BROKER_DIRECTORY_ACCOUNT=* | BROKER_SERVICE_ACCOUNT_SECRETS=* | BROKER_AZURE_LOGIN_SECRET=* | BROKER_SERVICES=* | BROKER_SIGNIN=* | BROKER_GITHUB_APP_FIELD* | BROKER_SECRETS_*=*)
			need_bump=1
			GEN_BROKER_ARGS+=("$arg")
			;;
		*)
			GEN_BROKER_ARGS+=("$arg")
			;;
		esac
	done
	if [ "$need_bump" = 1 ]; then
		local gen_file="$WORK_DIR/gen-profiles-$label.json"
		write_next_gen_profiles "$src_prof" "$gen_file"
		GEN_BROKER_ARGS+=("BROKER_PROFILES_FILE=$gen_file")
	fi
}

# start_gen_broker starts an unmodified extra broker, bumping profile generation when
# needed so policyrev.Head.Admits accepts profile or configuration changes, and routes
# both stack fronts to it.
start_gen_broker() { # <label> [NAME=value...]
	local label="$1"
	shift
	_broker_gen_args "$label" "$@"
	start_extra_broker "$label" "${GEN_BROKER_ARGS[@]+"${GEN_BROKER_ARGS[@]}"}"
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
}

# start_control_broker builds and starts a broker from a mutated control tree,
# bumping profile generation when needed and routing both stack fronts to it.
# Returns 1 and logs UNKNOWN if build fails.
start_control_broker() { # <label> <tree> [NAME=value...]
	local label="$1" tree="$2"
	shift 2
	local bin="$WORK_DIR/broker-$label" log="$WORK_DIR/broker-$label-build.log"
	if ! build_control_broker "$tree" "$bin" "$log"; then
		control "UNKNOWN ($label): control broker did not build: $(tail -n 3 "$log" | tr '\n' ' ')"
		return 1
	fi
	_broker_gen_args "$label" "$@"
	EXTRA_BROKER_BIN="$bin"
	start_extra_broker "$label" "${GEN_BROKER_ARGS[@]+"${GEN_BROKER_ARGS[@]}"}"
	EXTRA_BROKER_BIN=""
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
}
# stop_control_brokers returns traffic to the stack's own brokers and stops all
# extra brokers started for a case or control.
stop_control_brokers() {
	front_backends_stack
	kill_extra_brokers
	EXTRA_BROKER_PIDS=()
}

# try_start_broker_expect_exit starts a broker binary with overrides and expects
# it to exit nonzero within 30s logging a matching refusal message.
try_start_broker_expect_exit() { # <name> <expect pattern> [NAME=value...]
	local name="$1" pattern="$2"
	shift 2
	local log="$WORK_DIR/broker-$name.log" pid rc=0 waited=0
	: >"$log"
	broker_env BROKER_LISTEN_ADDR="127.0.0.1:0" BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" "$@"
	(with_broker_env "${EXTRA_BROKER_BIN:-$BROKER_BIN}") >"$log" 2>&1 &
	pid=$!
	while [ "$waited" -lt 60 ]; do
		if ! kill -0 "$pid" 2>/dev/null; then
			wait "$pid" || rc=$?
			BOOT_EXIT="$rc"
			[ "$rc" != 0 ] && grep -qE "$pattern" "$log"
			return $?
		fi
		sleep 0.5
		waited=$((waited + 1))
	done
	kill "$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null || true
	BOOT_EXIT=0
	return 1
}

# create_person_session creates a real keypair-backed kind='session' enrollment
# in the stack's disposable DB acting for <operator>. Sets PERSON_KEY_DIR and
# PERSON_ENROLLMENT so callers can drive AGENT_SECRETS_KEY_DIR="$PERSON_KEY_DIR".
create_person_session() { # <label> <operator>
	local label="$1" operator="$2" dir="$WORK_DIR/person-key-$1" thumb eid
	rm -rf "$dir"
	mkdir -p "$dir"
	chmod 700 "$dir"
	thumb="$(agent-secrets keygen --out "$dir")"
	eid="$(new_uuid)"
	psql_stack -c "insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		select '$eid', 'session', 'box-$label-$eid', '$operator', '$thumb', launcher_credential_id, now() + interval '1 hour'
		from enrollments where id = '$AIRLOCK_ENROLLMENT'" >/dev/null
	printf '%s' "$eid" >"$dir/enrollment"
	chmod 600 "$dir/enrollment"
	PERSON_KEY_DIR="$dir"
	PERSON_ENROLLMENT="$eid"
}
# --- Mutable stand and barrier helpers -------------------------------------------------------

dispatch_answers() { # <json body>
	curl -fsS -o /dev/null -X POST -H 'Content-Type: application/json' --data "$1" "$AIRLOCK_DISPATCH_ANSWER_URL"
}

directory_answers() { # <json body>
	curl -fsS -o /dev/null -X POST -H 'Content-Type: application/json' --data "$1" "$AIRLOCK_DIRECTORY_ANSWER_URL"
}

google_answers() { # <json body>
	curl -fsS -o /dev/null -X POST -H 'Content-Type: application/json' --data "$1" "$AIRLOCK_GOOGLE_ANSWER_URL"
}

barrier_waiting() { # <base url> <name>
	curl -sS "$1/$2" 2>/dev/null | jq -r '.waiting // 0' 2>/dev/null || echo 0
}

await_barrier() { # <base url> <name> <min waiting> <seconds>
	local base="$1" name="$2" want="$3" bound="$4" waited=0 waiting
	while [ "$waited" -lt "$((bound * 5))" ]; do
		waiting="$(barrier_waiting "$base" "$name")"
		if [ "$waiting" -ge "$want" ]; then
			return 0
		fi
		sleep 0.2
		waited=$((waited + 1))
	done
	return 1
}

release_barrier() { # <base url> <name>
	curl -fsS -o /dev/null -X POST "$1/$2/release"
}

reset_barrier() { # <base url> <name>
	curl -fsS -o /dev/null -X POST "$1/$2/reset"
}

await_barrier_drained() { # <base url> <name> <seconds>
	local base="$1" name="$2" bound="$3" waited=0 waiting
	while [ "$waited" -lt "$((bound * 5))" ]; do
		waiting="$(barrier_waiting "$base" "$name")"
		if [ "$waiting" = 0 ]; then
			return 0
		fi
		sleep 0.2
		waited=$((waited + 1))
	done
	return 1
}

# model_key_calls counts recorded model requests whose body names <key name>, 0 where the stand
# recorded none (it answers null). It fails, answering nothing, where the records route did not
# answer 200 with a JSON array or null, so that two counts that could not be read never compare
# equal as "no second call".
model_key_calls() { # <key name>
	(
		set -o pipefail
		records model | jq -e --arg k "$1" 'if type == "array" then [.[] | select((.body // "") | contains($k))] | length
			elif . == null then 0 else error("the records route answered no array") end' 2>/dev/null
	)
}

# await_judge_key_logged waits until any given broker JSON log records
# "broker judge: wrote a verdict" for <request id> and <key name>.
await_judge_key_logged() { # <request id> <key name> <seconds> <log file>...
	local req="$1" key="$2" bound="$3"
	shift 3
	local waited=0 found=0
	while [ "$waited" -lt "$((bound * 5))" ]; do
		found="$(jq -Rnc --arg req "$req" --arg key "$key" \
			'[inputs | fromjson? | select(.message == "broker judge: wrote a verdict" and .request == $req and .key == $key)] | length' \
			"$@" 2>/dev/null || echo 0)"
		if [ "${found:-0}" -ge 1 ]; then
			return 0
		fi
		sleep 0.2
		waited=$((waited + 1))
	done
	return 1
}

# judge_key_logged_applied reports the last logged "applied" boolean ("true"/"false"/"")
# for "broker judge: wrote a verdict" on <request id> and <key name>.
judge_key_logged_applied() { # <request id> <key name> <log file>...
	local req="$1" key="$2"
	shift 2
	jq -Rnr --arg req "$req" --arg key "$key" \
		'[inputs | fromjson? | select(.message == "broker judge: wrote a verdict" and .request == $req and .key == $key) | (.applied | tostring)] | last // ""' \
		"$@" 2>/dev/null || true
}

# judge_key_logged_rejected reports "yes" when any given broker log recorded the
# judge's late/not-applied line for <request id> and <key name>.
judge_key_logged_rejected() { # <request id> <key name> <log file>...
	local req="$1" key="$2"
	shift 2
	local count
	count="$(jq -Rnc --arg req "$req" --arg key "$key" \
		'[inputs | fromjson? | select(.message == "broker judge: the request was decided, expired, handed over or moved out of the judge\u0027s policy before the judge\u0027s grant landed" and .request == $req and .key == $key)] | length' \
		"$@" 2>/dev/null || echo 0)"
	if [ "${count:-0}" -ge 1 ]; then printf 'yes'; else printf 'no'; fi
}

# _reread_retry_delay parses Retry-After (whole seconds, default 1, capped at 5)
# from a curl -D header file so reread helpers back off on HTTP 429 without
# weakening production rate limits.
_reread_retry_delay() { # <header file>
	local raw
	raw="$(awk 'tolower($0) ~ /^retry-after:/ { gsub(/\r/, "", $2); print $2; exit }' "$1" 2>/dev/null || true)"
	case "$raw" in
	'' | *[!0-9]*) printf '1' ;;
	*)
		if [ "$raw" -lt 1 ]; then
			printf '1'
		elif [ "$raw" -gt 5 ]; then
			printf '5'
		else
			printf '%s' "$raw"
		fi
		;;
	esac
}

# reread_addr asks one broker address to reread a secret with a signed proof,
# retrying up to 5 times on HTTP 429 while honoring Retry-After (capped at 5s).
# Sets REREAD_CODE, REREAD_SERVED, REREAD_REASON, REREAD_BODY. REREAD_CODE is "" only where the
# session could not sign the reread, a retry's included: curl answers a code to every call it
# makes, 000 where no broker answered. The body file is emptied before each call, since curl
# writes none where no broker answered, and the previous call's answer must not stand in for it.
reread_addr() { # <host:port> <secret name>
	local addr="$1" name="$2" proof attempt=0 hdr="$WORK_DIR/reread-one.hdr"
	REREAD_CODE="" REREAD_SERVED="" REREAD_REASON="" REREAD_BODY=""
	while :; do
		proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$name/reread")" || {
			REREAD_CODE=""
			return 1
		}
		: >"$WORK_DIR/reread-one.json"
		REREAD_CODE="$(curl -sS -D "$hdr" -o "$WORK_DIR/reread-one.json" -w '%{http_code}' -X POST -H "Proof: $proof" "http://$addr/v1/secrets/$name/reread" 2>/dev/null)"
		if [ "$REREAD_CODE" = 429 ] && [ "$attempt" -lt 5 ]; then
			sleep "$(_reread_retry_delay "$hdr")"
			attempt=$((attempt + 1))
			continue
		fi
		break
	done
	REREAD_BODY="$(cat "$WORK_DIR/reread-one.json" 2>/dev/null || true)"
	REREAD_SERVED="$(jq -r 'if .served == null then "" else (.served | tostring) end' <<<"$REREAD_BODY" 2>/dev/null)"
	REREAD_REASON="$(jq -r '.reason // ""' <<<"$REREAD_BODY" 2>/dev/null)"
	[ "$REREAD_CODE" = 200 ]
}

# upsert_fake_secret adds or replaces one secret in AIRLOCK_MEMORY_SECRETS_FILE.
upsert_fake_secret() { # <store name> <tags json> <value>
	local tmp="$WORK_DIR/memory-secrets.json"
	jq --arg name "$1" --argjson tags "$2" --arg value "$3" '
		if any(.secrets[]; .name == $name) then
			.secrets = [.secrets[] | if .name == $name then {name: $name, tags: $tags, value: $value} else . end]
		else
			.secrets += [{name: $name, tags: $tags, value: $value}]
		end' "$AIRLOCK_MEMORY_SECRETS_FILE" >"$tmp"
	cat "$tmp" >"$AIRLOCK_MEMORY_SECRETS_FILE"
	rm -f "$tmp"
}

# post_key_decision submits an approve or deny form using every hidden token field of the page
# page_of last read for that record (printed, token, expires, scope_digest, key_scope).
post_key_decision() { # <record id> <approve|deny>
	local rec="$1" dec="$2" args=() name val
	while IFS=$'\t' read -r name val; do
		[ -n "$name" ] && args+=(--data-urlencode "$name=$val")
	done < <(grep -o 'name="\(printed\|token\|expires\|scope_digest\|key_scope\)" value="[^"]*"' "$WORK_DIR/page-$rec.html" |
		sed 's/name="\([a-z_]*\)" value="\([^"]*\)"/\1\t\2/' || true)
	args+=(--data-urlencode "record=$rec" --data-urlencode "decision=$dec")
	local code
	code="$(curl -sS -o "$WORK_DIR/decide.out" -w '%{http_code}' -X POST \
		-H "Cookie: $SIGNED_IN_COOKIE" -H "Origin: $AGENT_SECRETS_URL" \
		"${args[@]}" "$AGENT_SECRETS_URL/approve")"
	if [ "$code" = 503 ] && grep -q 'policy is behind the committed policy revision' "$WORK_DIR/decide.out"; then
		printf '%s\n' "$rec" >>"$WORK_DIR/policy-stale"
		code="503 POLICY_STALE"
	fi
	printf '%s' "$code"
}

# --- Classified source audit for removed numeric judge-tag symbols and flags -----------------

# audit_numeric_judge_pattern builds the audit regex from pieces so no line in
# judge-check.sh or its libraries matches the removed symbols or flag literally.
audit_numeric_judge_pattern() {
	local p1="Tag""Judge"
	local p2="Parse""Judge"
	local p3="MaxJudge""Seconds"
	local p4='Secret\.'"Judge"
	local p5='--'"judge"'([^-[:alnum:]_]|$)'
	printf '%s|%s|%s|%s|%s' "$p1" "$p2" "$p3" "$p4" "$p5"
}

# removed_flag_lines prints the first and last line numbers of the removed-flag subtest in a copy
# of cmd/cipher/secret_judge_test.go: the one test whose matches the audit lets stand, since it
# runs each spelling of the removed flag and requires the client to refuse it. It prints nothing,
# and answers 0, for a file with no such block or no file at all.
removed_flag_lines() { # <test file>
	[ -f "$1" ] || return 0
	awk -v opener='t.Run("removed-flag", func(t *testing.T) {' '
		!first && index($0, opener) { first = NR; closer = substr($0, 1, index($0, opener) - 1) "})"; next }
		first && $0 == closer { print first, NR; exit }
	' "$1"
}

# run_numeric_source_audit runs the classified source audit over a directory representing
# packages/envoy, keeping only the approved exclusions (.changes, *_test.go, *.test.sh) so
# judge-check.sh and its libraries are audited too. It reads the tracked sources, as the approved
# text's git grep does: in a git checkout, the files git tracks under the directory; in a tree with
# no git metadata (the git archive a build Job unpacks, or a control's copy), every file but those
# the tree's own .gitignore files name, which are build products such as a stale local binary whose
# symbol table still holds a removed name. A test-file match stands only inside the removed-flag
# subtest of cmd/cipher/secret_judge_test.go (removed_flag_lines) and only where it calls no
# policy reader; every other one is unexpected.
# Distinguishes git-grep exit 1 (no match) from exit >= 2 (tool error, returning 1).
# Sets AUDIT_NONTEST_HITS, AUDIT_TEST_HITS, AUDIT_UNEXPECTED_TEST_HITS, AUDIT_ERROR.
run_numeric_source_audit() { # <envoy dir> <out prefix>
	local dir="$1" prefix="$2" pattern rc1=0 rc2=0 grep_from=(--no-index --exclude-standard)
	pattern="$(audit_numeric_judge_pattern)"
	AUDIT_ERROR=""
	AUDIT_NONTEST_HITS=0
	AUDIT_TEST_HITS=0
	AUDIT_UNEXPECTED_TEST_HITS=0
	if [ ! -d "$dir" ]; then
		AUDIT_ERROR="directory not found: $dir"
		return 1
	fi
	: >"$prefix-nontest.txt"
	: >"$prefix-test.txt"
	: >"$prefix-unexpected-test.txt"
	: >"$prefix-grep.err"

	# A directory that holds files git tracks is a checkout, and git grep reads those files alone.
	if git -C "$dir" ls-files --error-unmatch -- . >/dev/null 2>&1; then
		grep_from=()
	fi

	# Primary pass: every non-test, non-changelog file under packages/envoy.
	(
		cd "$dir" &&
			git grep ${grep_from[@]+"${grep_from[@]}"} -n -E "$pattern" -- . \
				':!.changes/**' ':!**/*_test.go' ':!**/*.test.sh'
	) >"$prefix-nontest.txt" 2>"$prefix-grep.err" || rc1=$?
	if [ "$rc1" -gt 1 ]; then
		AUDIT_ERROR="primary git grep exited $rc1: $(tr '\n' ' ' <"$prefix-grep.err")"
		return 1
	fi

	# Secondary pass: classify every hit in excluded test files; only removal/absence assertions pass.
	(
		cd "$dir" &&
			git grep ${grep_from[@]+"${grep_from[@]}"} -n -E "$pattern" -- '**/*_test.go' '**/*.test.sh'
	) >"$prefix-test.txt" 2>>"$prefix-grep.err" || rc2=$?
	if [ "$rc2" -gt 1 ]; then
		AUDIT_ERROR="test-file git grep exited $rc2: $(tr '\n' ' ' <"$prefix-grep.err")"
		return 1
	fi

	local block first=0 last=0 line file num
	block="$(removed_flag_lines "$dir/cmd/cipher/secret_judge_test.go")"
	[ -z "$block" ] || read -r first last <<<"$block"
	while IFS= read -r line; do
		[ -n "$line" ] || continue
		file="${line%%:*}"
		num="${line#*:}"
		num="${num%%:*}"
		case "$num" in '' | *[!0-9]*) num=0 ;; esac
		case "$line" in
		*"policy.Tag""Judge"* | *"policy.Parse""Judge"* | *"policy.MaxJudge""Seconds"*) ;;
		*)
			# A removal assertion: a line inside the removed-flag subtest.
			if [ "$file" = cmd/cipher/secret_judge_test.go ] && [ "$num" -gt "$first" ] && [ "$num" -lt "$last" ]; then
				continue
			fi
			;;
		esac
		printf '%s\n' "$line" >>"$prefix-unexpected-test.txt"
	done <"$prefix-test.txt"

	AUDIT_NONTEST_HITS="$(wc -l <"$prefix-nontest.txt" | tr -d ' ')"
	AUDIT_TEST_HITS="$(wc -l <"$prefix-test.txt" | tr -d ' ')"
	AUDIT_UNEXPECTED_TEST_HITS="$(wc -l <"$prefix-unexpected-test.txt" | tr -d ' ')"
}

# --- Disposable Postgres database helpers (b1's pre-change migration database) ---------------

admin_psql_server() {
	pg_url_run "$(test_pg_url)" psql -Atq -v ON_ERROR_STOP=1 "$@"
}

db_url_for() { # <db name>
	local base
	base="$(test_pg_url)" || return 1
	if [[ "$base" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
		printf '%s/%s%s' "${BASH_REMATCH[1]}" "$1" "${BASH_REMATCH[3]:-}"
	else
		echo "judge-check: the Postgres URL is not postgres://<user>@<host>:<port>/<database>" >&2
		return 1
	fi
}

# apply_migrations_up_to applies every *.up.sql migration <= max_num to a database URL, in order,
# and returns 1 at the first one psql refuses, applying none after it.
apply_migrations_up_to() { # <db url> <migrations dir> <max num>
	local url="$1" mdir="$2" max="$3" file base num
	for file in "$mdir"/*.up.sql; do
		[ -e "$file" ] || continue
		base="$(basename "$file")"
		num="${base%%_*}"
		# Strip leading zeros safely for integer compare.
		if [ "$((10#$num))" -le "$((10#$max))" ]; then
			pg_url_run "$url" psql -q -v ON_ERROR_STOP=1 -f "$file" >/dev/null || return 1
		fi
	done
}
