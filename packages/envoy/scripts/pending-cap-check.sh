#!/usr/bin/env bash
# Drive the real stack, then judge recorded identities, rows, plans and relay request lines.
# shellcheck disable=SC2016 # jq expressions passed through property keep their own $variables.
# shellcheck disable=SC2030,SC2031 # Each command mode deliberately owns a subshell's WORK and EVIDENCE.
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
PARSER="$ROOT/scripts/e2e/lib/pending-cap-evidence.ts"
PREDICATE="$ROOT/scripts/e2e/pending-relay-predicate.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stack-entries.sh
. "$SCRIPT_DIR/lib/stack-entries.sh"
# dev-stack.sh prints its exports through printf %q; rig-banner.sh is their one decoder.
# shellcheck source-path=SCRIPTDIR source=lib/rig-banner.sh
. "$SCRIPT_DIR/lib/rig-banner.sh"

usage() {
	cat <<'EOF'
usage: pending-cap-check.sh build --source-root DIR --out DIR
       pending-cap-check.sh capture|run|controls --binaries DIR --evidence DIR
       pending-cap-check.sh proof-control [--binaries DIR] --evidence DIR
       pending-cap-check.sh registry-capture --image REF --evidence ABS_DIR
       pending-cap-check.sh readers --inventory-source FILE --required-commit SHA --evidence DIR
                            [--source-root DIR --registry-evidence ABS_DIR --from-captured DIR]
       pending-cap-check.sh production --merge SHA --infra-merge SHA --evidence DIR
                            [--source-root DIR --registry-evidence ABS_DIR --from-captured DIR]

build/run/capture/controls belong outside an issue pod. Runtime modes require
LEGION_TEST_PG_DSN (or BROKER_TEST_DATABASE_URL), a superuser on disposable PostgreSQL 18
on a literal loopback address with explicit sslmode=disable.
build writes flat dev-stack binaries, the explicitly compiled capture adapter and manifest.json.
readers and production require DISPATCH_URL and PENDING_DEPLOY_REPO,
PENDING_DEPLOY_PROGRAM, PENDING_PIN_PATH, PENDING_PIN_KEY, PENDING_BROKER_NAMESPACE,
PENDING_BROKER_DEPLOYMENT, PENDING_BROKER_CONTAINER and PENDING_BROKER_SELECTOR.
Live apply reads also require PENDING_APPLY_RECORD_PATH (the deploy repo's reader path).
production additionally requires PENDING_LOG_PROJECT, PENDING_LOG_BUCKET,
PENDING_LOG_LOCATION, PENDING_LOG_VIEW, PENDING_DISPATCH_NAMESPACE and
PENDING_DISPATCH_CONTAINER. --from-captured reads documents instead of network services.
readers uses PENDING_INFRA_MERGE when set. Its required source is the compatible-reader
merge commit on main, supplied by --required-commit or PENDING_READER_COMMIT, never cap HEAD.
registry-capture runs only Docker CLI/buildx imagetools reads, externally when the caller has
no Docker. Pass its bound receipt to readers/production with --registry-evidence.
No Docker and no receipt means pending, never a guessed image revision.
All directory arguments must be absolute. --help exits 0.
Exit 0: pass; 1: contradiction, failed assertion or failed evidence; 2: usage;
3: pending/unread (including an unjudged control). A failure takes precedence over pending.
EOF
}
need() { command -v "$1" >/dev/null 2>&1 || { printf 'pending-cap-check: needs %s\n' "$1" >&2; return 2; }; }
required_env() {
	local key missing=0
	for key; do
		if [[ -z "${!key:-}" ]]; then printf 'pending-cap-check: missing %s\n' "$key" >&2; missing=1; fi
	done
	[[ "$missing" == 0 ]] || return 2
}
patch_headers() {
	jq -Rn '[inputs] | {
	 check: ([.[]|select(startswith("# check: "))|ltrimstr("# check: ")] | if length==1 then .[0] else "" end),
	 binary: ([.[]|select(startswith("# binary: "))|ltrimstr("# binary: ")] | if length==1 then .[0] else "" end),
	 must_fail: [.[]|select(startswith("# must fail: "))|ltrimstr("# must fail: ")],
	 must_pass: [.[]|select(startswith("# must pass: "))|ltrimstr("# must pass: ")],
	 preconditions: [.[]|select(startswith("# precondition: "))|ltrimstr("# precondition: ")]}' <"$1"
}
mutant_declarations() {
	local patch_file name declaration
	for patch_file in "$SOURCE_ROOT/packages/envoy/scripts/testdata/pending-cap-mutants/"*.patch; do
		name="${patch_file##*/}"; name="${name%.patch}"
		[[ "$name" =~ ^[a-z0-9-]+$ ]] || return 1
		declaration="$(patch_headers "$patch_file")" || return 1
		jq -ce --arg name "$name" 'select((.binary=="broker" or .binary=="dispatch") and (.check|length>0) and (.must_fail|length>0))|.+{name:$name}' <<<"$declaration" || return 1
	done
}
begin_run() {
	mkdir -p "$EVIDENCE" || return 1
	: >"$EVIDENCE/properties.jsonl"
	: >"$EVIDENCE/replay-cases.jsonl"
	rm -f "$EVIDENCE/stack-startup.json"
}
build_failed() {
	printf 'pending-cap-check: %s %s failed; retained log: %s\n' "$1" "$2" "$3" >&2
	cat "$3" >&2
	return 1
}
property() { # <property> <assertion command...>; observations accumulate even after a failed assertion
	local name="$1" status=PASS; shift
	"$@" >/dev/null 2>&1 || status=FAIL
	jq -cn --arg property "$name" --arg status "$status" '{property:$property,status:$status}' >>"$EVIDENCE/properties.jsonl" || return 1
	printf '%s: %s\n' "$status" "$name"
}
judged() { # <property> <adapter report>; malformed evidence is never a caught assertion
	local name="$1" file="$2" status=UNKNOWN
	if jq -e '.version==1 and (.judgments|type=="array" and length>0) and
	  all(.judgments[];(.status=="PASS" or .status=="FAIL" or .status=="UNKNOWN") and (.reason|type=="string"))' "$file" >/dev/null 2>&1; then
		status="$(jq -r 'if any(.judgments[];.status=="UNKNOWN") then "UNKNOWN" elif any(.judgments[];.status=="FAIL") then "FAIL" else "PASS" end' "$file")" || return 1
	fi
	jq -cn --arg property "$name" --arg status "$status" '{property:$property,status:$status}' >>"$EVIDENCE/properties.jsonl" || return 1
	printf '%s: %s\n' "$status" "$name"
	[[ "$status" != UNKNOWN ]]
}
control_verdict() { # <properties> <declaration>; an unfinished scenario never catches a mutant
	jq -sn --slurpfile rows "$1" --argjson declaration "$2" '
	 def status($p): [$rows[]|select(.property==$p)|.status] |
	   if length==0 or any(.=="UNKNOWN") then "UNKNOWN" elif any(.=="FAIL") then "FAIL" else "PASS" end;
	 if status("stack-boot")!="PASS" or status("corpus-seeded")!="PASS" or status("scenario-complete")!="PASS" or
	    any(($declaration.preconditions//[])[]; status(.)!="PASS") or ($declaration.must_fail|length)==0 or
	    any(($declaration.must_fail+$declaration.must_pass)[]; status(.)=="UNKNOWN") then "UNKNOWN"
	 elif all($declaration.must_fail[]; status(.)=="FAIL") and all($declaration.must_pass[]; status(.)=="PASS") then "CAUGHT"
	 else "MISSED" end' -r
}
binary_record() {
	local hash; hash="$(sha256sum "$1")" || return 1
	jq -cn --arg path "$1" --arg sha256 "${hash%% *}" --arg source_commit "$SOURCE_COMMIT" --arg patch "$2" \
		'{path:$path,sha256:$sha256,source_commit:$source_commit,patch:($patch|if .=="" then null else . end)}'
}
build_mode() (
	need go && need tar && need patch && need sha256sum || return 2
	[[ -f "$SOURCE_ROOT/packages/envoy/go.mod" ]] || return 2
	local work entry binary package patch_file name declaration target record
	work="$(mktemp -d "${TMPDIR:-/tmp}/pending-cap-build.XXXXXX")" || return 1
	trap 'rm -rf "$work"' EXIT
	mkdir -p "$OUT/mutants" || return 1
	SOURCE_COMMIT="$(git -C "$SOURCE_ROOT" rev-parse HEAD)" || return 1
	mutant_declarations >"$work/declarations.jsonl" || return 1
	jq -se 'length>0 and ([.[].name]|unique|length)==length' "$work/declarations.jsonl" >/dev/null || return 1
	printf '[]\n' >"$work/binaries.json"
	local entries=("${STACK_ENTRIES[@]}" requestseed=./internal/cipher/ciphertest/requestseed) packages=()
	for entry in "${entries[@]}"; do
		printf 'pending-cap-check: building head %s\n' "${entry%%=*}"
		packages+=("${entry#*=}")
	done
	(cd "$SOURCE_ROOT/packages/envoy" && CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags "-X main.buildCommit=$SOURCE_COMMIT" -o "$OUT/" "${packages[@]}") >"$OUT/build.txt" 2>&1 ||
		{ build_failed head build "$OUT/build.txt"; return 1; }
	for entry in "${entries[@]}"; do
		binary="${entry%%=*}"; package="${entry#*=}"; package="${package##*/}"
		[[ "$binary" == "$package" ]] || mv "$OUT/$package" "$OUT/$binary" || return 1
		record="$(binary_record "$OUT/$binary" '')" || return 1
		jq --argjson record "$record" '.+[$record]' "$work/binaries.json" >"$work/next.json" && mv "$work/next.json" "$work/binaries.json" || return 1
	done
	(cd "$SOURCE_ROOT/packages/envoy" && CGO_ENABLED=0 GOWORK=off go test -c -trimpath -o "$OUT/pending-cap-driver" ./scripts/testdata/pending-cap-driver/) >"$OUT/adapter-build.txt" 2>&1 ||
		{ build_failed adapter build "$OUT/adapter-build.txt"; return 1; }
	record="$(binary_record "$OUT/pending-cap-driver" '')" || return 1
	jq --argjson record "$record" '.+[$record]' "$work/binaries.json" >"$work/next.json" && mv "$work/next.json" "$work/binaries.json" || return 1
	(cd "$SOURCE_ROOT" && sha256sum packages/envoy/scripts/testdata/pending-cap-driver/*.go \
		packages/envoy/internal/cipher/ciphertest/pgrelay/*.go packages/envoy/internal/explaintest/envelope.go \
		packages/envoy/internal/explaintest/batch.go) >"$OUT/capture-source.sha256" || return 1
	printf '[]\n' >"$work/mutants.json"
	while IFS= read -r declaration; do
		name="$(jq -r .name <<<"$declaration")"
		binary="$(jq -r .binary <<<"$declaration")"; package=./cmd/cipherd
		patch_file="$SOURCE_ROOT/packages/envoy/scripts/testdata/pending-cap-mutants/$name.patch"
		[[ "$binary" != dispatch ]] || package=./cmd/dispatch
		printf 'pending-cap-check: building mutant %s (%s)\n' "$name" "$binary"
		target="$work/$name"; mkdir -p "$target/packages/envoy" "$OUT/mutants/$name" || return 1
		tar -C "$SOURCE_ROOT/packages/envoy" --exclude='./internal/cipher/proxyrules/lean/.lake' -cf - . | tar -C "$target/packages/envoy" -xf - || return 1
		patch -p1 --batch --forward -d "$target" -i "$patch_file" >"$OUT/mutants/$name/build.txt" 2>&1 ||
			{ build_failed "$name" patch "$OUT/mutants/$name/build.txt"; return 1; }
		(cd "$target/packages/envoy" && CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags "-X main.buildCommit=$SOURCE_COMMIT" -o "$OUT/mutants/$name/$binary" "$package") >>"$OUT/mutants/$name/build.txt" 2>&1 ||
			{ build_failed "$name" build "$OUT/mutants/$name/build.txt"; return 1; }
		cp "$patch_file" "$OUT/mutants/$name/mutation.patch" || return 1
		record="$(binary_record "$OUT/mutants/$name/$binary" "$OUT/mutants/$name/mutation.patch")" || return 1
		jq --argjson binary "$record" --argjson declaration "$declaration" --arg name "$name" '.+[$declaration+{name:$name,binary_record:$binary}]' "$work/mutants.json" >"$work/next.json" && mv "$work/next.json" "$work/mutants.json" || return 1
	done <"$work/declarations.jsonl"
	jq -n --arg source_commit "$SOURCE_COMMIT" --arg source_root "$SOURCE_ROOT" --slurpfile binaries "$work/binaries.json" --slurpfile mutants "$work/mutants.json" \
		'{source_commit:$source_commit,source_root:$source_root,binaries:$binaries[0],mutants:$mutants[0]}' >"$OUT/manifest.json" || return 1
	printf 'PENDING_CAP_BINARIES=%s\n' "$OUT"
)

# The wrapper delegates only process ownership and wire observation to the test
# adapter. It always runs the supplied broker executable, including controls.
# dev-stack.sh runs `broker migrate` before it serves, with only PATH and the
# database URL: that call runs the supplied broker's own migrate, not the adapter.
make_broker_wrapper() {
	{
		printf '#!/usr/bin/env bash\nset -uo pipefail\n'
		printf 'if [[ "${1:-}" == migrate ]]; then exec %q "$@"; fi\n' "$1"
		cat <<'WRAPPER'
export BROKER_DATABASE_URL="${BROKER_DATABASE_URL//pool_max_conns=10/}"
BROKER_DATABASE_URL="${BROKER_DATABASE_URL%&}"; export BROKER_DATABASE_URL="${BROKER_DATABASE_URL%\?}"
export BROKER_SERVICE_LOGINS="${BROKER_SERVICE_LOGINS:-} example-launcher=system:serviceaccount:example-system:example-launcher"
export BROKER_SERVICES="${BROKER_SERVICES:-} example-launcher=system:serviceaccount:example:example-worker"
WRAPPER
		printf 'exec %q -test.run "^TestPendingCapService$" -test.timeout=0 -broker %q -socket %q -history %q -observer-url-file %q -start-unready=%q\n' \
			"$BINARIES/pending-cap-driver" "$1" "$WORK/capture.sock" "$ROOT/packages/envoy/internal/cipher/store/storetest/bulk_history.sql" "$WORK/broker-observer-url" "${START_UNREADY:-false}"
	} >"$WORK/broker-wrapper"
	chmod 700 "$WORK/broker-wrapper"
}
# Route only Dispatch's own broker client through the transparent observer,
# keeping the actual broker's own public URL, approve_url and pages untouched.
make_dispatch_wrapper() {
	{
		printf '#!/usr/bin/env bash\nset -uo pipefail\n'
		printf 'if [[ -n "${DISPATCH_AGENT_SECRETS_URL:-}" && -s %q ]]; then export DISPATCH_AGENT_SECRETS_URL="$(<%q)"; fi\n' "$WORK/broker-observer-url" "$WORK/broker-observer-url"
		printf 'exec %q "$@"\n' "$1"
	} >"$WORK/dispatch-wrapper"
	chmod 700 "$WORK/dispatch-wrapper"
}
adapter() { curl --fail-with-body -sS --max-time "${CAPTURE_TIMEOUT:-180}" --unix-socket "$WORK/capture.sock" "http://localhost$1"; }
offline_fixture() {
	local kind="$1" boundary="${2:-0}"
	curl --fail-with-body -sS --max-time 1800 --unix-socket "$WORK/capture.sock" --get http://localhost/fixture \
		--data-urlencode "kind=$kind" --data-urlencode "boundary=$boundary" --data-urlencode "approver=$AGENT_SECRETS_APPROVER" >"$WORK/fixture-result.json" || return 1
	jq -e '.status=="PASS"' "$WORK/fixture-result.json" >/dev/null
}
stack_stop() {
	if [[ -n "${STACK_PID:-}" ]]; then kill -TERM "$STACK_PID" 2>/dev/null || true; wait "$STACK_PID" 2>/dev/null || true; STACK_PID=""; fi
}
# Before readiness dev-stack prints only its own progress and, for a process that failed, that
# process's name and log; its export banner follows readiness. boot_failed reaps the owned child,
# then keeps that output alone, never a state or token file: a credential-bearing line becomes a
# marker, and JWTs, URL user information, hex runs of 32 or more and runs of 24 or more that mix
# upper case, lower case and digits are redacted in the lines kept.
boot_failed() { # <exited|readiness-timeout> <SECONDS at start>
	local status=0 seconds reason
	wait "$STACK_PID" || status=$?
	STACK_PID=""
	seconds=$((SECONDS-$2))
	reason="dev-stack exited with status $status after $seconds s, before readiness"
	[[ "$1" == exited ]] || reason="dev-stack was not ready after $seconds s and exited with status $status after its SIGTERM"
	printf 'UNKNOWN: stack did not boot: %s; sanitized startup output: %s\n' "$reason" "$EVIDENCE/stack-startup.json" >&2
	jq -Rn --arg outcome "$1" --argjson exit_status "$status" --argjson seconds "$seconds" --arg reason "$reason" '
	 def credential: test("^\\s*export\\s|(authorization|cookie)\"?\\s*[:=]|\\bbearer\\s|(token|secret|passw(or)?d|credential|api[_-]?key|private[_-]?key)[a-z0-9_-]*(=|\"\\s*:)"; "i");
	 def random: test("[A-Z]") and test("[a-z]") and test("[0-9]");
	 def redact: gsub("eyJ[A-Za-z0-9_-]+\\.[A-Za-z0-9_-]+\\.[A-Za-z0-9_-]*"; "[redacted]") |
	   gsub("://[^/\\s:@]+:[^/\\s@]+@"; "://[redacted]@") | gsub("[0-9A-Fa-f]{32,}"; "[redacted]") |
	   gsub("(?<run>[A-Za-z0-9+/=_-]{24,})"; if .run|random then "[redacted]" else .run end);
	 def marks: [match("\\[redacted\\]"; "g")] | length;
	 [inputs] as $lines | [$lines[]|select(credential|not)] as $kept |
	 {outcome:$outcome, exit_status:$exit_status, seconds:$seconds, reason:$reason,
	  removed_lines:(($lines|length)-($kept|length)),
	  output:[$lines[]|if credential then "[credential-bearing line removed]" else redact end]} |
	 .redacted_values=(([.output[]|marks]|add//0)-([$kept[]|marks]|add//0))' <"$WORK/stack.txt" >"$EVIDENCE/stack-startup.json" || return 1
	jq -r '"\(.removed_lines) credential-bearing lines removed and \(.redacted_values) values redacted; its last lines:",
	 (.output[-40:][]|"  "+.)' "$EVIDENCE/stack-startup.json" >&2
}
stack_start() {
	local broker="$1" dispatch="$2" started="$SECONDS" key value
	make_broker_wrapper "$broker" || return 1
	make_dispatch_wrapper "$dispatch" || return 1
	bash "$SCRIPT_DIR/dev-stack.sh" --binaries "$BINARIES" --broker-bin "$WORK/broker-wrapper" --dispatch-bin "$WORK/dispatch-wrapper" >"$WORK/stack.txt" 2>&1 &
	STACK_PID=$!
	until rig_banner_complete "$WORK/stack.txt" "${DEV_STACK_BANNER[@]}"; do
		if ! kill -0 "$STACK_PID" 2>/dev/null; then boot_failed exited "$started"; return 1; fi
		if ((SECONDS-started>=180)); then
			kill -TERM "$STACK_PID" 2>/dev/null || true
			boot_failed readiness-timeout "$started"; return 1
		fi
		sleep 0.1
	done
	# A refused banner (its first line printed twice) reads nothing and fails the boot below.
	for key in AGENT_SECRETS_URL AGENT_SECRETS_ACCOUNT_TOKEN_FILE AGENT_SECRETS_APPROVER DISPATCH_URL DISPATCH_TOKEN DEV_STACK_DIR DEV_STACK_ISSUER_URL; do
		value="$(rig_banner_value "$WORK/stack.txt" "${DEV_STACK_BANNER[@]}" "$key")" || return 1
		printf -v "$key" '%s' "$value"
	done
	[[ -n "${DEV_STACK_DIR:-}" && -n "${AGENT_SECRETS_URL:-}" ]] || return 1
	local db suffix query server
	suffix="${DEV_STACK_DIR##*.}"; suffix="${suffix,,}"; db="dev_stack_broker_$suffix"
	server="${ADMIN_URL%%\?*}"; server="${server%/*}"; query=""
	[[ "$ADMIN_URL" != *\?* ]] || query="?${ADMIN_URL#*\?}"
	BROKER_DB_URL="$server/$db$query"
	[[ "$(pg_url_run "$BROKER_DB_URL" psql -X -Atqc 'select current_database()')" == "$db" ]] || return 1
	DISPATCH_LOG="$DEV_STACK_DIR/logs/dispatch.log"
	SOURCE_COMMIT="$(jq -er .source_commit "$BINARIES/manifest.json")" || return 1
	cp "$BINARIES/manifest.json" "$EVIDENCE/build-manifest.json" || return 1
	: >"$EVIDENCE/processes.jsonl"
	for key in broker dispatch dev-oidc-issuer listener natsd; do
		value="$BINARIES/$key"; [[ "$key" != broker ]] || value="$broker"; [[ "$key" != dispatch ]] || value="$dispatch"
		binary_record "$value" '' >>"$EVIDENCE/processes.jsonl" || return 1
	done
	property stack-boot true
	binary_record "$BINARIES/pending-cap-driver" '' >"$EVIDENCE/capture-adapter.json" || return 1
	[[ ! -f "$BINARIES/capture-source.sha256" ]] || cp "$BINARIES/capture-source.sha256" "$EVIDENCE/capture-source.sha256" || return 1
	adapter /boot >"$EVIDENCE/boot-capture.json" || return 1
	curl -sS --max-time 10 -D "$WORK/dispatch-signin.headers" -o /dev/null --get "$DISPATCH_URL/auth/_dev/signin" --data-urlencode "login=$AGENT_SECRETS_APPROVER" || return 1
	DISPATCH_COOKIE="$(header_cookie "$WORK/dispatch-signin.headers")"
	[[ -n "$DISPATCH_COOKIE" ]] || return 1
}
header_cookie() {
	jq -Rsr 'split("\n") | map(select(test("^set-cookie:";"i"))|sub("^[^:]+: *";"")|split(";")[0])|join("; ")' "$1"
}
header_value() {
	jq -Rsr --arg name "$2" 'split("\n")|map(select(test("^"+$name+":";"i"))|sub("^[^:]+: *";"")|gsub("\r";""))|if length==1 then .[0] else empty end' "$1"
}
broker_sql() { pg_url_run "$BROKER_DB_URL" psql -X -q -v ON_ERROR_STOP=1 "$@"; }
seed() {
	local count="$1" label="$2"
	"$BINARIES/requestseed" ask --broker "$AGENT_SECRETS_URL" --issuer "$DEV_STACK_ISSUER_URL" --audience legion-broker-pod --state "$WORK/seed-$label.state" --secret DEMO_API_KEY --count "$count" >"$WORK/seed-$label.json" 2>"$WORK/seed-$label.txt" || return 1
	jq '{record_ids:[.requests[].record_id],count:(.requests|length)}' "$WORK/seed-$label.json" >"$EVIDENCE/seed-$label.json" || return 1
	jq -e --argjson count "$count" '.requests|length==$count and ([.[].record_id]|unique|length)==$count and all(.[];.record_id|test("^[a-f0-9]{64}$"))' "$WORK/seed-$label.json" >/dev/null
}
# The template is a real signed request, cancelled by its own pod before the n0 read.
# Its enrollment is one of the history's 10,000; other live stack enrollments are additional.
seed_history() {
	local template
	seed 1 history-template || return 1
	template="$(jq -er '.requests|select(length==1)|.[0].record_id' "$WORK/seed-history-template.json")" || return 1
	"$BINARIES/requestseed" withdraw --broker "$AGENT_SECRETS_URL" --state "$WORK/seed-history-template.state" >"$WORK/history-withdraw.json" 2>"$WORK/history-withdraw.txt" || return 1
	"$BINARIES/requestseed" state --broker "$AGENT_SECRETS_URL" --state "$WORK/seed-history-template.state" >"$WORK/history-state.json" 2>"$WORK/history-state.txt" || return 1
	jq -e '.requests|length==1 and .[0].state=="cancelled"' "$WORK/history-state.json" >/dev/null || return 1
	broker_sql -v template="$template" -v approver="$AGENT_SECRETS_APPROVER" <<'SQL' >/dev/null || return 1
create table hot_history_template as
 select cr.enrollment_id,cr.approver from credential_requests cr join requests r on r.record_id=cr.id
 where cr.id=:'template' and cr.approver=:'approver' and r.state='cancelled';
select 1 / ((count(*)=1 and min(approver)<>'history@example.com')::integer) from hot_history_template;
-- The one real template must outlive the load just as its 9,999 history copies do.
update enrollments set lease_expires_at=now()+interval '1 day'
 where id=(select enrollment_id from hot_history_template);
SQL
	offline_fixture history >"$WORK/history-seed.txt" 2>&1 || return 1
	broker_sql -c 'analyze grants,requests,request_secrets,enrollments,credential_requests,credential_request_events,credential_request_dismissals' >/dev/null || return 1
	history_corpus "$EVIDENCE/history-corpus-start.json"
}
history_corpus() {
	broker_sql -At -v approver="$AGENT_SECRETS_APPROVER" <<'SQL' >"$1" || return 1
with populations as (select enrollment_id,count(*) n from hot_history group by enrollment_id)
select json_build_object(
 'history_rows',count(*),'history_grants',count(g.id),
 'history_enrollments',(select count(*) from hot_enrollments h join enrollments e on e.id=h.id),
 'history_enrollments_used',(select count(*) from populations),
 'grants_per_enrollment_min',(select min(n) from populations),
 'grants_per_enrollment_max',(select max(n) from populations),
 'additional_stack_enrollments',(select count(*) from enrollments e where not exists(select 1 from hot_enrollments h where h.id=e.id)),
 'additional_live_stack_enrollments',(select count(*) from enrollments e where e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
   and not exists(select 1 from hot_enrollments h where h.id=e.id)),
 'measured_viewer_decided',count(*) filter(where cr.approver=:'approver' and r.state='granted'),
 'other_viewer_decided',count(*) filter(where cr.approver='history@example.com' and r.state='granted'),
 'expired_grants',count(*) filter(where g.expires_at<now()),
 'revoked_grants',count(*) filter(where g.revoked_at is not null),
 'long_lifetime_requests',count(*) filter(where r.lifetime_seconds=43200),
 'invalid_rows',count(*) filter(where not coalesce(
   cr.id=replace(h.request_id::text,'-','')||replace(h.grant_id::text,'-','') and
   cr.body='historical' and cr.kind='agent_secret' and
   cr.approver=case when h.i%10=0 then :'approver' else 'history@example.com' end and
   cr.enrollment_id=h.enrollment_id and cr.expires_at=cr.created_at+interval '1 day' and cr.expires_at<now() and
   r.enrollment_id=h.enrollment_id and r.state='granted' and r.reason='hot-history' and
   r.lifetime_seconds=case when h.i%4=0 then 43200 else 900 end and
   r.created_at=case when h.i%4=0 then (select applied_at from broker_schema_migrations where version=13)-interval '1 hour'
     else cr.created_at+interval '1 day' end and
   s.name='HISTORY_KEY' and s.decision='automatic' and s.source='memory' and
   g.id=h.grant_id and g.enrollment_id=h.enrollment_id and
   g.expires_at=cr.created_at+interval '47 hours' and
   g.created_at=cr.created_at+interval '2 days'-h.i*interval '1 millisecond' and
   case when h.i%2=0 then g.revoked_at is not null and g.revoked_by='broker'
     else g.revoked_at is null and g.revoked_by is null end,false)))
 from hot_history h
 left join requests r on r.id=h.request_id
 left join credential_requests cr on cr.id=r.record_id
 left join request_secrets s on s.request_id=h.request_id
 left join grants g on g.request_id=h.request_id;
SQL
	jq -e '.history_rows==1000000 and .history_grants==1000000 and
	 .history_enrollments==10000 and .history_enrollments_used==10000 and
	 .grants_per_enrollment_min==100 and .grants_per_enrollment_max==100 and
	 .additional_stack_enrollments>=0 and .additional_live_stack_enrollments>=0 and
	 .additional_live_stack_enrollments<=.additional_stack_enrollments and
	 .measured_viewer_decided==100000 and .other_viewer_decided==900000 and
	 .expired_grants==1000000 and .revoked_grants==500000 and
	 .long_lifetime_requests==250000 and .invalid_rows==0' "$1" >/dev/null
}
expected() {
	broker_sql -At -v approver="$AGENT_SECRETS_APPROVER" <<'SQL' >"$WORK/corpus.json" || return 1
select coalesce(json_agg(json_build_object('record_id',cr.id,'at',cr.created_at,'state',r.state,'approver',cr.approver)), '[]')
 from credential_requests cr join requests r on r.record_id=cr.id
 where cr.approver=:'approver' and r.state in ('pending','expired');
SQL
	jq --arg who "$AGENT_SECRETS_APPROVER" --arg shape "$1" '[.[]|select(.approver==$who)|select(.state=="pending" or ($shape=="states" and .state=="expired"))] |
		(sort_by(.at,.record_id)|reverse) | if $shape=="states" then ([.[]|select(.state=="pending")]+[.[]|select(.state=="expired")]) else . end | map(.record_id)' "$WORK/corpus.json" >"$2"
}
# Immutable timestamp edits are performed only after the adapter has stopped and
# waited for its exact broker child, then derived and reconciled before restart.
tie_boundary() { offline_fixture ties "$1"; }
redact_body() {
	jq 'if .==null then null else
	 {pending:(if has("pending") then [.pending[]|{record_id}] else null end),items:(if has("items") then [.items[]|{record_id}] else null end),code,total,limit,offset} |
	 with_entries(select(.value!=null)) end' "$1" >"$2" || return 1
	if jq -e 'has("next_after")' "$1" >/dev/null 2>&1; then
		jq --slurpfile raw "$1" '.+{next_after:($raw[0].next_after|if type!="string" then . elif .=="" then "" else "<continuation>" end)}' "$2" >"$WORK/redact.json" && mv "$WORK/redact.json" "$2" || return 1
	fi
}
# The nonce travels through the same relay as the actual process. Replay ends
# synchronously before another call or fixture mutation is allowed.
trace_begin() { adapter /begin >"$WORK/capture-begin.json" && jq -e '.status=="PASS"' "$WORK/capture-begin.json" >/dev/null; }
wait_window() {
	local file="$1" offset="$2" dest="$3" pattern="$4" deadline=$((SECONDS+10))
	while :; do
		dd if="$file" bs=64K iflag=skip_bytes skip="$offset" status=none >"$dest" || return 1
		grep -Eq "$pattern" "$dest" && return
		((SECONDS<deadline)) || return 1
		sleep 0.05
	done
}
trace_end() {
	local name="$1" pages="${2:-1}" probe="${3:-false}" body="${4:-$WORK/page.json}" compare_v1="${5:-false}" retry_after="${6:-}"
	curl --fail-with-body -sS --max-time 180 --unix-socket "$WORK/capture.sock" \
		--data-binary "@$body" \
		"http://localhost/end?pages=$pages&probe=$probe&status=$HTTP&compare_v1=$compare_v1&retry_after=$retry_after" >"$EVIDENCE/$name-call.json" || return 1
}
broker_get() {
	local dest="$1" shape="$2" limit="$3" after="$4"; shift 4
	local query=(--data-urlencode "approver=$AGENT_SECRETS_APPROVER")
	[[ "$shape" != states ]] || query+=(--data-urlencode state=pending --data-urlencode state=expired)
	[[ -z "$limit" ]] || query+=(--data-urlencode "limit=$limit")
	[[ -z "$after" ]] || query+=(--data-urlencode "after=$after")
	HTTP="$(curl -sS --max-time 15 -D "$WORK/broker.headers" -o "$dest" -w '%{http_code}' -H @<(printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")") --get "$AGENT_SECRETS_URL/v1/pending" "${query[@]}")" || return 1
	[[ "$HTTP" != 000 ]]
}
verify_signed_fixture() {
	local after="" pages=0
	expected states "$WORK/fixture-expected.json" || return 1
	printf '[]\n' >"$WORK/fixture-ids.json"
	while :; do
		pages=$((pages+1)); ((pages<=30)) || return 1
		broker_get "$WORK/fixture-page.json" states 100 "$after" || return 1
		[[ "$HTTP" == 200 ]] || return 1
		jq --slurpfile page "$WORK/fixture-page.json" '.+[$page[0].pending[].record_id]' "$WORK/fixture-ids.json" >"$WORK/fixture-next.json" &&
			mv "$WORK/fixture-next.json" "$WORK/fixture-ids.json" || return 1
		after="$(jq -er '.next_after|select(type=="string")' "$WORK/fixture-page.json")" || return 1
		[[ -n "$after" ]] || break
	done
	jq -ne --slurpfile got "$WORK/fixture-ids.json" --slurpfile want "$WORK/fixture-expected.json" \
		'$got[0]==$want[0] and ($got[0]|length)==($got[0]|unique|length)'
}
traverse() {
	local shape="$1" limit="$2" prefix="$3" want="$4" after="" pages=0 valid=true
	printf '[]\n' >"$WORK/ids.json"
	while :; do
		pages=$((pages+1)); ((pages<=30)) || return 1
		trace_begin || return 1
		broker_get "$WORK/page.json" "$shape" "$limit" "$after" || return 1
		trace_end "$prefix-page-$pages" || return 1
		redact_body "$WORK/page.json" "$EVIDENCE/$prefix-page-$pages.json" || return 1
		judged explicit-statements "$EVIDENCE/$prefix-page-$pages-call.json" || return 1
		if [[ "$HTTP" != 200 ]] || ! jq -e '(.pending|type=="array" and length<=100) and (.next_after|type=="string")' "$WORK/page.json" >/dev/null; then valid=false; break; fi
		jq --slurpfile page "$WORK/page.json" '.+[$page[0].pending[].record_id]' "$WORK/ids.json" >"$WORK/next.json" && mv "$WORK/next.json" "$WORK/ids.json" || return 1
		after="$(jq -r .next_after "$WORK/page.json")"
		[[ -n "$after" ]] || break
	done
	cp "$WORK/ids.json" "$EVIDENCE/$prefix-ids.json" || return 1
	property explicit-page-bound test "$valid" = true
	property explicit-ids jq -ne --slurpfile got "$WORK/ids.json" --slurpfile want "$want" '$got[0]==$want[0] and ($got[0]|length)==($got[0]|unique|length)'
	TRAVERSAL_ROWS="$(jq length "$WORK/ids.json")"; TRAVERSAL_PAGES="$pages"
}
unmarked() {
	local shape="$1" prefix="$2" want="$3" count
	count="${4:-$(jq length "$want")}" || return 1
	trace_begin || return 1
	broker_get "$WORK/unmarked.json" "$shape" '' '' || return 1
	trace_end "$prefix-unmarked" 1 true "$WORK/unmarked.json" || return 1
	redact_body "$WORK/unmarked.json" "$EVIDENCE/$prefix-unmarked.json" || return 1
	if ((count<=100)); then
		property unmarked-bound test "$HTTP" = 200
		property unmarked-complete jq -e 'has("next_after")|not' "$WORK/unmarked.json"
		property unmarked-complete jq -e --slurpfile want "$want" '[.pending[].record_id]==$want[0]' "$WORK/unmarked.json"
	else
		property unmarked-bound test "$HTTP" = 409
		property unmarked-bound jq -e '.code=="PENDING_PAGING_REQUIRED" and (has("pending")|not)' "$WORK/unmarked.json"
	fi
	judged unmarked-statements "$EVIDENCE/$prefix-unmarked-call.json"
}
predicate_judged() {
	# A violation is an assertion failure. Unreadable evidence and refused-only
	# traffic say nothing about whether a telemetry mutant was caught.
	jq -e '.verdict=="pass" or (.verdict=="fail" and (.violations|type=="array" and length>0))' "$1" >/dev/null
}
relay_call() {
	local route="$1" name="$2" offset
	offset="$(stat -c %s "$DISPATCH_LOG")" || return 1
	trace_begin || return 1
	HTTP="$(curl -sS --max-time 20 -o "$WORK/relay.json" -w '%{http_code}' -H "Cookie: $DISPATCH_COOKIE" "$DISPATCH_URL$route")" || return 1
	trace_end "$name" "$TRAVERSAL_PAGES" false "$WORK/relay.json" || return 1
	judged relay-statements "$EVIDENCE/$name-call.json" || return 1
	redact_body "$WORK/relay.json" "$EVIDENCE/$name-response.json" || return 1
	wait_window "$DISPATCH_LOG" "$offset" "$WORK/relay-lines.txt" \
		"msg=\"dispatch: request\" method=GET route=${route%%\?*}([[:space:]]|$)" || return 1
	local code=0
	bash "$PREDICATE" --input "$WORK/relay-lines.txt" --expected-rows "$TRAVERSAL_ROWS" --expected-pages "$TRAVERSAL_PAGES" --redacted-out "$EVIDENCE/$name-lines.jsonl" >"$EVIDENCE/$name-predicate.json" || code=$?
	[[ "$code" != 2 ]] || return 1
	predicate_judged "$EVIDENCE/$name-predicate.json" || return 1
	# Redacted records are made into minimal handler records for proof-control's re-read.
	jq -c '.+{msg:"dispatch: request"}' "$EVIDENCE/$name-lines.jsonl" >"$EVIDENCE/$name-replay.jsonl" || return 1
	jq -cn --arg input "$name-replay.jsonl" --argjson rows "$TRAVERSAL_ROWS" --argjson pages "$TRAVERSAL_PAGES" --argjson exit "$code" --slurpfile answer "$EVIDENCE/$name-predicate.json" \
		'{input:$input,rows:$rows,pages:$pages,exit:$exit,verdict:$answer[0].verdict}' >>"$EVIDENCE/replay-cases.jsonl" || return 1
	property relay-status test "$HTTP" = 200
	property relay-predicate jq -e '.verdict=="pass"' "$EVIDENCE/$name-predicate.json"
}
relays() {
	local want="$1" prefix="$2" offset
	relay_call '/api/v1/credential-requests?approver=me' "$prefix-v1" || return 1
	property relay-v1-ids jq -e --slurpfile want "$want" '[.pending[].record_id]==$want[0]' "$WORK/relay.json"
	printf '[]\n' >"$WORK/v2-ids.json"
	for offset in 0 100 200; do
		relay_call "/api/v2/credential-requests?limit=100&offset=$offset" "$prefix-v2-$offset" || return 1
		property relay-v2-metadata jq -e --slurpfile want "$want" --argjson offset "$offset" '.total==($want[0]|length) and .limit==100 and .offset==$offset and [.items[].record_id]==$want[0][$offset:$offset+100]' "$WORK/relay.json"
		jq --slurpfile answer "$WORK/relay.json" '.+[$answer[0].items[]?.record_id]' "$WORK/v2-ids.json" >"$WORK/next.json" && mv "$WORK/next.json" "$WORK/v2-ids.json" || return 1
	done
	cp "$WORK/v2-ids.json" "$EVIDENCE/$prefix-v2-ids.json" || return 1
	property relay-v2-ids jq -ne --slurpfile got "$WORK/v2-ids.json" --slurpfile want "$want" '$got[0]==$want[0]'
}
approval_page() {
	local id="$1" url cookie
	curl -sS --max-time 10 -D "$WORK/signin-start" -o /dev/null "$AGENT_SECRETS_URL/approve/$id" || return 1
	url="$(header_value "$WORK/signin-start" location)"; cookie="$(header_cookie "$WORK/signin-start")"; [[ -n "$url" && -n "$cookie" ]] || return 1
	curl -sS --max-time 10 -D "$WORK/signin-auth" -o /dev/null "$url" || return 1
	url="$(header_value "$WORK/signin-auth" location)"; [[ -n "$url" ]] || return 1
	curl -sS --max-time 10 -D "$WORK/signin-callback" -o /dev/null -H "Cookie: $cookie" "$url" || return 1
	cookie="$(header_cookie "$WORK/signin-callback")"; [[ -n "$cookie" ]] || return 1
	HTTP="$(curl -sS --max-time 20 -H "Cookie: $cookie" -o "$WORK/approval.html" -w '%{http_code}' "$AGENT_SECRETS_URL/approve/$id")" || return 1
	bun "$PARSER" approval "$WORK/approval.html" "$id" "$EVIDENCE/approval-page.html" >"$EVIDENCE/approval-page.json" || return 1
	property approval-status test "$HTTP" = 200
	property approval-bound jq -e '.decision_forms==100 and .current_occurrences==1 and .current_cards==1' "$EVIDENCE/approval-page.json"
	property approval-unshown jq -e '.unshown==151' "$EVIDENCE/approval-page.json"
}
script_readers() (
	local want="$1" target definition guide got
	target="$(jq -er '.[230]' "$want")" || return 1
	definition="$(sed -n '/^listed() {/,/^}/p' "$SCRIPT_DIR/judge-check.sh")"; [[ -n "$definition" ]] || return 1
	eval "$definition"
	# shellcheck disable=SC2034 # read by the actual listed function above
	AIRLOCK_APPROVER="$AGENT_SECRETS_APPROVER"
	# shellcheck disable=SC2329 # Called by the listed function extracted above.
	account_get() { curl --fail-with-body -sS --max-time 15 -H @<(printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")") "$AGENT_SECRETS_URL$1"; }
	got="$(listed "$target")" || return 1
	property listed-page-three test "$got" = yes
	for guide in approve-a-request run-locally; do
		sed -n '/^# pending-pages:start$/,/^# pending-pages:end$/p' "$ROOT/docs/site/src/content/docs/broker/guides/$guide.md" >"$WORK/guide.sh"
		[[ -s "$WORK/guide.sh" ]] || return 1
		# shellcheck source=/dev/null
		(. "$WORK/guide.sh") >"$WORK/guide.jsonl" || return 1
		property documented-reader jq -se --slurpfile want "$want" '[.[].record_id]==$want[0]' "$WORK/guide.jsonl"
	done
)
hidden_scenario() {
	local want="$1" shape name
	curl --fail-with-body -sS --max-time 180 --unix-socket "$WORK/capture.sock" --get http://localhost/hidden \
		--data-urlencode action=enable --data-urlencode "approver=$AGENT_SECRETS_APPROVER" >"$EVIDENCE/hidden-fixture.json" || return 1
	jq -e '.status=="PASS" and (.hidden_ids|length)==151' "$EVIDENCE/hidden-fixture.json" >/dev/null || return 1
	for shape in none states; do
		name="hidden-$shape"
		# At this boundary only 100 candidates are visible, but 151 newer actual
		# private-project candidates precede them in the membership selection.
		unmarked "$shape" "$name" "$want" 251 || return 1
		traverse "$shape" 100 "$name" "$want" || return 1
		property hidden-ids jq -ne --slurpfile got "$EVIDENCE/$name-ids.json" --slurpfile want "$want" '$got[0]==$want[0]'
		property hidden-preconditions jq -e '.charges|length>0 and all(.[];.C==101)' "$EVIDENCE/$name-page-1-call.json"
		property hidden-preconditions jq -e '.pending|length==0' "$EVIDENCE/$name-page-1.json"
		property hidden-continuation jq -e '.next_after=="<continuation>"' "$EVIDENCE/$name-page-1.json"
		if [[ "$shape" == states ]]; then relays "$want" hidden || return 1; fi
	done
	adapter '/hidden?action=read' >"$EVIDENCE/hidden-provider.json" || return 1
	property hidden-preconditions jq -e '.project_calls>0' "$EVIDENCE/hidden-provider.json"
	adapter '/hidden?action=clear' >"$WORK/hidden-clear.json" || return 1
	jq -e '.status=="PASS"' "$WORK/hidden-clear.json" >/dev/null
}
generation_fault_call() { # each real HTTP call must add exactly one WARN and one metric
	local kind="$1" shape="$2" name="$3" offset before property_name=generation-refusal probe=false compare_v1=false retry_after=""
	adapter /state >"$WORK/state-before.json" || return 1
	jq -e '.status=="PASS"' "$WORK/state-before.json" >/dev/null || return 1
	before="$(jq -r .generation_unready "$WORK/state-before.json")"
	offset="$(stat -c %s "$DEV_STACK_DIR/logs/broker.log")" || return 1
	trace_begin || return 1
	case "$kind" in
		explicit) broker_get "$WORK/fault.json" "$shape" 100 '' || return 1 ;;
		unmarked) probe=true; broker_get "$WORK/fault.json" "$shape" '' '' || return 1 ;;
		v1|v2)
			property_name="generation-$kind-refusal"
			local route="/api/$kind/credential-requests"
			[[ "$kind" != v1 ]] || { route+='?approver=me'; compare_v1=true; }
			HTTP="$(curl -sS --max-time 20 -D "$WORK/broker.headers" -o "$WORK/fault.json" -w '%{http_code}' -H "Cookie: $DISPATCH_COOKIE" "$DISPATCH_URL$route")" || return 1 ;;
	esac
	retry_after="$(header_value "$WORK/broker.headers" retry-after)"
	trace_end "$name" 1 "$probe" "$WORK/fault.json" "$compare_v1" "$retry_after" || return 1
	# Missing selector activity in a genuine startup-cache control is a valid
	# structural FAIL. It must not stop the scenario before post-commit G3.
	judged generation-fault-statements "$EVIDENCE/$name-call.json" || return 1
	if [[ "$compare_v1" == true ]]; then
		jq '{version:1,judgments:[.judgments[]|select(.property=="v1-same-call-bytes")]}' "$EVIDENCE/$name-call.json" >"$EVIDENCE/$name-v1-bytes.json" || return 1
		judged generation-v1-refusal "$EVIDENCE/$name-v1-bytes.json" || return 1
	fi
	redact_body "$WORK/fault.json" "$EVIDENCE/$name-response.json" || return 1
	property "$property_name" test "$HTTP" = 503
	property "$property_name" jq -e '.code=="PENDING_GENERATION_NOT_READY" and (has("pending")|not) and (has("items")|not)' "$WORK/fault.json"
	property "$property_name" jq -Rse 'test("(?im)^retry-after: 60\\r?$")' "$WORK/broker.headers"
	adapter /state >"$WORK/state-after.json" || return 1
	property generation-telemetry jq -e --argjson before "$before" '.status=="PASS" and .generation_unready==$before+1' "$WORK/state-after.json"
	dd if="$DEV_STACK_DIR/logs/broker.log" bs=64K iflag=skip_bytes skip="$offset" status=none >"$WORK/generation-log.txt" || return 1
	jq -Rn --argjson generation "$generation" '[inputs | fromjson? | select(.message=="broker: pending membership generation is not ready; refusing the pending list")] |
	 {warnings:length,correct:all(.[];.severity=="WARNING" and .generation==$generation)}' <"$WORK/generation-log.txt" >"$EVIDENCE/$name-telemetry.json" || return 1
	property generation-telemetry jq -e '.warnings==1 and .correct' "$EVIDENCE/$name-telemetry.json"
}
generation_activation() {
	local startup="$1"
	if [[ "$startup" == true ]]; then
		adapter /boot >"$EVIDENCE/g3-boot.json" || return 1
		property generation-start-state jq -e --argjson generation "$generation" '.started_unready and .own_generation==$generation and (.constructor_reads|length)>0 and
		 (.constructor_ready_values|length)>0 and all(.constructor_ready_values[];.==false)' "$EVIDENCE/g3-boot.json"
	fi
	adapter /state >"$EVIDENCE/g3-before-state.json" || return 1
	generation_fault_call explicit states g3-precommit || return 1
	property generation-precommit-refusal test "$HTTP" = 503
	property generation-precommit-refusal jq -e '.code=="PENDING_GENERATION_NOT_READY"' "$WORK/fault.json"
	# Commit readiness as the explicit runner does: an update of the same row,
	# which keeps tracking_active so later source writes keep their anchors.
	[[ "$(broker_sql -At -c "with readied as (update pending_membership_generations set ready=true,completed_at=now() where generation=$generation returning 1) select count(*) from readied")" == 1 ]] || return 1
	trace_begin || return 1
	broker_get "$WORK/page.json" states 100 '' || return 1
	trace_end g3-postcommit || return 1
	judged generation-activation "$EVIDENCE/g3-postcommit-call.json" || return 1
	property generation-activation test "$HTTP" = 200
	property generation-activation jq -e --slurpfile want "$WORK/generation-expected.json" '[.pending[]?.record_id]==$want[0][:100] and (.next_after|type=="string")' "$WORK/page.json"
	adapter /state >"$EVIDENCE/g3-after-state.json" || return 1
	property generation-activation jq -ne --slurpfile before "$EVIDENCE/g3-before-state.json" --slurpfile after "$EVIDENCE/g3-after-state.json" '$before[0].pid==$after[0].pid'
}
# generation is the membership generation this build reads (store.PendingMembershipGeneration,
# as the driver compiled from the same source reports it); generation_fault_call and
# generation_activation read it from here. A later derivation is the one after it.
generation_scenario() {
	local startup="$1" shape generation newer
	adapter /state >"$WORK/generation-state.json" || return 1
	generation="$(jq -er '.own_generation|select(type=="number" and . >= 1 and . == floor)' "$WORK/generation-state.json")" || return 1
	newer=$((generation + 1))
	expected states "$WORK/generation-expected.json" || return 1
	if [[ "$startup" != true ]]; then
		broker_sql <<SQL >/dev/null || return 1
create or replace function pending_membership_version() returns bigint language sql immutable as 'select $newer::bigint';
insert into pending_membership_generations(generation,ready) values($newer,false);
create table pending_memberships_generation_$newer(like pending_memberships);
SQL
		for shape in none states; do
			expected "$shape" "$WORK/g1-expected.json" || return 1
			traverse "$shape" 100 "g1-$shape" "$WORK/g1-expected.json" || return 1
			property generation-own-build jq -ne --slurpfile got "$EVIDENCE/g1-$shape-ids.json" --slurpfile want "$WORK/g1-expected.json" '$got[0]==$want[0]'
			unmarked "$shape" "g1-$shape" "$WORK/g1-expected.json" || return 1
		done
		for shape in v1 v2; do
			local route="/api/v1/credential-requests?approver=me"
			[[ "$shape" != v2 ]] || route='/api/v2/credential-requests?limit=100&offset=0'
			trace_begin || return 1
			HTTP="$(curl -sS --max-time 20 -o "$WORK/relay.json" -w '%{http_code}' -H "Cookie: $DISPATCH_COOKIE" "$DISPATCH_URL$route")" || return 1
			trace_end "g1-$shape" 3 false "$WORK/relay.json" || return 1
			judged generation-own-build "$EVIDENCE/g1-$shape-call.json" || return 1
			property generation-own-build test "$HTTP" = 200
			if [[ "$shape" == v1 ]]; then
				property generation-own-build jq -e --slurpfile want "$WORK/generation-expected.json" '[.pending[]?.record_id]==$want[0]' "$WORK/relay.json"
			else
				property generation-own-build jq -e --slurpfile want "$WORK/generation-expected.json" '.total==($want[0]|length) and .limit==100 and .offset==0 and [.items[]?.record_id]==$want[0][:100]' "$WORK/relay.json"
			fi
		done
		# Keep the later marker and relation, but restore the fixture writer's
		# generation function before any future request mutation.
		broker_sql -c "create or replace function pending_membership_version() returns bigint language sql immutable as 'select $generation::bigint'" >/dev/null || return 1
		# Clear the committed ready marker as the driver's startup seam does; the
		# row and its tracking_active stay, so source writes still pass the guard.
		[[ "$(broker_sql -At -c "with cleared as (update pending_membership_generations set ready=false,completed_at=null where generation=$generation returning 1) select count(*) from cleared")" == 1 ]] || return 1
		for shape in none states; do
			generation_fault_call explicit "$shape" "g2-$shape-explicit" || return 1
			generation_fault_call unmarked "$shape" "g2-$shape-unmarked" || return 1
		done
		generation_fault_call v1 states g2-v1 || return 1
		generation_fault_call v2 states g2-v2 || return 1
	fi
	generation_activation "$startup"
}
scenario() (
	local check="$1" broker="$2" dispatch="$3" count current=0 shape stage prefix deadline
	local with_history="${4:-true}"
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/pending-cap-run.XXXXXX")" || return 1
	STACK_PID=""; trap 'stack_stop; rm -rf "$WORK"' EXIT
	begin_run || return 1
	local START_UNREADY=false
	[[ "$check" != generation-startup ]] || START_UNREADY=true
	stack_start "$broker" "$dispatch" || return 3
	seed 2 other || return 3
	offline_fixture other || return 3
	local sizes=(251)
	[[ "$check" != all && "$check" != capture ]] || sizes=(0 1 99 100 101 251)
	if [[ "$with_history" == true ]]; then seed_history || return 3; fi
	[[ "$check" != unmarked-bound ]] || sizes=(100 101)
	[[ "$check" != hidden ]] || sizes=(100)
	for count in "${sizes[@]}"; do
		if ((count>current)); then seed "$((count-current))" "$count" || return 3; fi
		current="$count"; stage="rows-$count"
		expected states "$WORK/seeded-ids.json" || return 3
		[[ "$(jq length "$WORK/seeded-ids.json")" == "$count" ]] || return 3
		property corpus-seeded true
		if ((count==99 || count==251)); then tie_boundary 50 >/dev/null || return 3; fi
		if ((count==251)); then tie_boundary 100 >/dev/null && tie_boundary 200 >/dev/null || return 3; fi
		if [[ "$check" != generation && "$check" != generation-startup ]] && ((count==99 || count==251)); then verify_signed_fixture >/dev/null || return 3; fi
		for shape in none states; do
			expected "$shape" "$EVIDENCE/$stage-$shape-expected.json" || return 3
			prefix="$stage-$shape"
			case "$check" in all|capture|unmarked-bound|unmarked-statements) unmarked "$shape" "$prefix" "$EVIDENCE/$prefix-expected.json" || return 3 ;; esac
			case "$check" in explicit-structure)
				traverse "$shape" 100 "$prefix-limit-100" "$EVIDENCE/$prefix-expected.json" || return 3 ;;
			esac
			case "$check" in all|capture|explicit-limit|relays)
				traverse "$shape" 100 "$prefix-limit-100" "$EVIDENCE/$prefix-expected.json" || return 3
				if [[ "$shape" == states ]]; then relays "$EVIDENCE/$prefix-expected.json" "$stage" || return 3; fi
				traverse "$shape" 1000 "$prefix-limit-1000" "$EVIDENCE/$prefix-expected.json" || return 3 ;;
			esac
		done
		if ((count==100)); then
			case "$check" in all|capture|hidden) hidden_scenario "$EVIDENCE/$stage-states-expected.json" || return 3 ;; esac
		fi
		if ((count==251)); then
			case "$check" in all|capture|approval) approval_page "$(jq -r '.[0]' "$EVIDENCE/$stage-none-expected.json")" || return 3 ;; esac
			case "$check" in all|capture) script_readers "$EVIDENCE/$stage-none-expected.json" || return 3 ;; esac
		fi
	done
	case "$check" in
		all|capture|generation) generation_scenario false || return 3 ;;
		generation-startup) generation_scenario true || return 3 ;;
	esac
	if [[ "$check" == all || "$check" == capture ]]; then
		# Let the real sweeper end these requests; the states traversal must keep undismissed expired rows.
		broker_sql -v approver="$AGENT_SECRETS_APPROVER" <<'SQL' >/dev/null || return 3
update requests set pending_expires_at=now()-interval '1 second'
 where record_id in(select id from credential_requests where approver=:'approver' order by created_at desc,id desc limit 7);
SQL
		deadline=$((SECONDS+60))
		until [[ "$(broker_sql -At -v approver="$AGENT_SECRETS_APPROVER" <<'SQL'
select count(*) from requests where state='expired'
 and record_id in(select id from credential_requests where approver=:'approver' order by created_at desc,id desc limit 7);
SQL
)" == 7 ]]; do ((SECONDS<deadline)) || return 3; sleep 0.1; done
		expected states "$WORK/mixed-ids.json" || return 3
		jq -e --arg approver "$AGENT_SECRETS_APPROVER" '
		 [.[]|select(.approver==$approver)] |
		 (map(select(.state=="expired"))|length)==7 and (map(select(.state=="pending"))|length)==244' "$WORK/corpus.json" >/dev/null || return 3
		for shape in none states; do
			prefix="mixed-$shape"; expected "$shape" "$EVIDENCE/$prefix-expected.json" || return 3
			unmarked "$shape" "$prefix" "$EVIDENCE/$prefix-expected.json" || return 3
			traverse "$shape" 100 "$prefix-limit-100" "$EVIDENCE/$prefix-expected.json" || return 3
			if [[ "$shape" == states ]]; then relays "$EVIDENCE/$prefix-expected.json" mixed || return 3; fi
			traverse "$shape" 1000 "$prefix-limit-1000" "$EVIDENCE/$prefix-expected.json" || return 3
		done
	fi
	if [[ "$with_history" == true ]]; then history_corpus "$EVIDENCE/history-corpus-end.json" || return 3; fi
	property scenario-complete true
	if jq -se 'any(.[];.status=="UNKNOWN")' "$EVIDENCE/properties.jsonl" >/dev/null; then return 3; fi
	jq -se 'all(.[];.status=="PASS")' "$EVIDENCE/properties.jsonl" >/dev/null
)
runtime_inputs() {
	need psql && need curl && need sha256sum && need bun || return 2
	[[ -x "$BINARIES/pending-cap-driver" && -s "$BINARIES/manifest.json" ]] || { echo 'pending-cap-check: missing capture adapter or build manifest' >&2; return 2; }
	ADMIN_URL="${LEGION_TEST_PG_DSN:-${BROKER_TEST_DATABASE_URL:-}}"
	[[ "$ADMIN_URL" =~ ^postgres(ql)?:// ]] || { echo 'pending-cap-check: needs LEGION_TEST_PG_DSN or BROKER_TEST_DATABASE_URL' >&2; return 2; }
	export LEGION_TEST_PG_DSN="$ADMIN_URL"
}

positive_controls() (
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/pending-cap-positive.XXXXXX")" || return 1
	STACK_PID=""; trap 'stack_stop; rm -rf "$WORK"' EXIT
	begin_run || return 1
	stack_start "$BINARIES/broker" "$BINARIES/dispatch" || return 3
	seed 1 positive || return 3
	local offset code id name method route
	id="$(jq -er '.requests[0].record_id' "$WORK/seed-positive.json")" || return 3
	for name in scopeless dismiss; do
		offset="$(stat -c %s "$DISPATCH_LOG")" || return 3
		if [[ "$name" == scopeless ]]; then
			HTTP="$(curl -sS --max-time 15 -o "$WORK/positive.json" -w '%{http_code}' -H @<(printf 'Authorization: Bearer %s' "$DISPATCH_TOKEN") "$DISPATCH_URL/api/v1/credential-requests?approver=me")" || return 3
			property scopeless-status test "$HTTP" = 403
			property scopeless-code jq -e '.code=="OAUTH_SCOPE_REQUIRED"' "$WORK/positive.json"
		else
			curl -sS --max-time 15 -o "$WORK/positive.json" -X POST -H "Cookie: $DISPATCH_COOKIE" -H "Origin: $DISPATCH_URL" -H 'Content-Type: application/json' --data '{}' "$DISPATCH_URL/api/v1/credential-requests/$id/dismiss" >/dev/null || return 3
		fi
		method=GET; route=/api/v1/credential-requests
		[[ "$name" != dismiss ]] || { method=POST; route='/api/v1/credential-requests/\{id\}/dismiss'; }
		wait_window "$DISPATCH_LOG" "$offset" "$WORK/positive.txt" \
			"msg=\"dispatch: request\" method=$method route=$route([[:space:]]|$)" || return 3
		code=0
		bash "$PREDICATE" --input "$WORK/positive.txt" --redacted-out "$EVIDENCE/$name-lines.jsonl" >"$EVIDENCE/$name-predicate.json" || code=$?
		property "$name-predicate" test "$code" = 3
		if [[ "$name" == scopeless ]]; then
			property scopeless-counted jq -e '.verdict=="pending" and .statuses["403"]==1' "$EVIDENCE/$name-predicate.json"
			jq -c '.+{msg:"dispatch: request"}' "$EVIDENCE/$name-lines.jsonl" >"$EVIDENCE/$name-replay.jsonl"
		else
			property dismiss-skipped jq -e '.verdict=="pending" and .skipped==1' "$EVIDENCE/$name-predicate.json"
			# --redacted-out intentionally omits skipped lines. Save only the observed
			# POST's fixed method, route and status, without the record-bearing path.
			jq -Rnc '[inputs|capture("method=(?<method>[^ ]+) route=(?<route>[^ ]+) .*status=(?<status>[0-9]+)")?] |
			  .[]|select(.method=="POST" and .route=="/api/v1/credential-requests/{id}/dismiss")|
			  .+{msg:"dispatch: request",status:(.status|tonumber)}' "$WORK/positive.txt" >"$EVIDENCE/$name-replay.jsonl"
		fi
		jq -cn --arg input "$name-replay.jsonl" '{input:$input,exit:3,verdict:"pending"}' >>"$EVIDENCE/replay-cases.jsonl"
	done
	jq -se 'all(.[];.status=="PASS")' "$EVIDENCE/properties.jsonl" >/dev/null
)
budget_controls() (
	[[ -x "$BINARIES/pending-cap-driver" ]] || { echo 'pending-cap-check: missing capture adapter for fixed-C budget controls' >&2; return 3; }
	local code=0
	"$BINARIES/pending-cap-driver" -test.run '^TestPendingCapService$' -test.timeout=150s \
		-budget-controls -budget-output "$EVIDENCE/budget-controls.json" >"$EVIDENCE/budget-controls-test.txt" 2>&1 || code=$?
	if [[ "$code" != 0 ]] || ! jq -e 'type=="array" and length==6 and all(.[];(.status=="PASS" or .status=="FAIL" or .status=="UNKNOWN"))' "$EVIDENCE/budget-controls.json" >/dev/null 2>&1; then
		return 3
	fi
	jq '{version:1,judgments:.}' "$EVIDENCE/budget-controls.json" >"$EVIDENCE/budget-report.json" || return 1
	jq -e 'all(.judgments[];.status=="PASS")' "$EVIDENCE/budget-report.json" >/dev/null
)
controls_mode() (
	runtime_inputs || return $?
	local base="$EVIDENCE" control name declaration broker dispatch verdict status=0 code with_history
	mutant_declarations >"$EVIDENCE/expected-mutants.jsonl" || return 1
	jq -e --slurpfile expected "$EVIDENCE/expected-mutants.jsonl" '
	 ($expected|length)>0 and
	 ([.mutants[]|{name,check,binary,must_fail,must_pass,preconditions}]|sort_by(.name))==($expected|sort_by(.name))' "$BINARIES/manifest.json" >/dev/null ||
		{ echo 'pending-cap-check: mutant manifest does not match every patch declaration' >&2; return 1; }
	while IFS= read -r control; do
		name="$(jq -er .name <<<"$control")" || return 1
		[[ "$name" =~ ^[a-z0-9-]+$ ]] || return 1
		EVIDENCE="$base/controls/$name"; mkdir -p "$EVIDENCE" || return 1
		broker="$BINARIES/broker"; dispatch="$BINARIES/dispatch"
		if [[ "$(jq -r .binary <<<"$control")" == broker ]]; then broker="$BINARIES/mutants/$name/broker"; else dispatch="$BINARIES/mutants/$name/dispatch"; fi
		declaration="$(jq '{check,must_fail,must_pass,preconditions}' <<<"$control")" || return 1
		with_history="$(jq -r '.check!="approval"' <<<"$declaration")" || return 1
		code=0
		scenario "$(jq -r .check <<<"$control")" "$broker" "$dispatch" "$with_history" || code=$?
		verdict=UNKNOWN
		[[ ! -s "$EVIDENCE/properties.jsonl" ]] || verdict="$(control_verdict "$EVIDENCE/properties.jsonl" "$declaration")"
		[[ "$code" != 3 ]] || verdict=UNKNOWN
		jq -n --arg name "$name" --arg verdict "$verdict" --argjson exit "$code" --argjson declaration "$declaration" \
			'{name:$name,verdict:$verdict,exit:$exit,declaration:$declaration}' >"$EVIDENCE/control.json" || return 1
		printf '%s: %s\n' "$verdict" "$name"
		case "$verdict" in MISSED) status=1 ;; UNKNOWN) [[ "$status" == 1 ]] || status=3 ;; esac
	done < <(jq -c '.mutants[]' "$BINARIES/manifest.json")
	EVIDENCE="$base/positive"; mkdir -p "$EVIDENCE" || return 1
	code=0; positive_controls || code=$?
	if [[ "$code" == 1 ]]; then status=1; elif [[ "$code" != 0 && "$status" != 1 ]]; then status=3; fi
	EVIDENCE="$base/budget"; mkdir -p "$EVIDENCE" || return 1
	code=0; budget_controls || code=$?
	if [[ "$code" == 1 ]]; then status=1; elif [[ "$code" != 0 && "$status" != 1 ]]; then status=3; fi
	return "$status"
)
capture_mode() (
	runtime_inputs || return $?
	scenario capture "$BINARIES/broker" "$BINARIES/dispatch" || return $?
	local base="$EVIDENCE"
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/pending-cap-brokerless.XXXXXX")" || return 1
	STACK_PID=""; trap 'stack_stop; rm -rf "$WORK"' EXIT
	{
		printf '#!/usr/bin/env bash\nunset DISPATCH_AGENT_SECRETS_URL DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE\nexec %q "$@"\n' "$BINARIES/dispatch"
	} >"$WORK/brokerless-dispatch"
	chmod 700 "$WORK/brokerless-dispatch"
	EVIDENCE="$base/brokerless"; mkdir -p "$EVIDENCE" || return 1
	begin_run || return 1
	stack_start "$BINARIES/broker" "$WORK/brokerless-dispatch" || return 3
	binary_record "$BINARIES/dispatch" '' >"$EVIDENCE/wrapped-dispatch.json" || return 1
	HTTP="$(curl -sS --max-time 15 -o "$WORK/brokerless.json" -w '%{http_code}' -H "Cookie: $DISPATCH_COOKIE" "$DISPATCH_URL/api/v1/credential-requests?approver=me")" || return 3
	redact_body "$WORK/brokerless.json" "$EVIDENCE/v1-null.json" || return 1
	property brokerless-status test "$HTTP" = 200
	property brokerless-null jq -e '.==null' "$WORK/brokerless.json"
	jq -se 'all(.[];.status=="PASS")' "$EVIDENCE/properties.jsonl" >/dev/null
)
predicate_proof_controls() (
	local fixtures="$ROOT/scripts/e2e/lib/testdata/pending-relay-predicate" file expected_exit exit_code failed=0 name verdict cases input directory expected_rows expected_pages
	: >"$EVIDENCE/proof-control.jsonl"
	for file in "$fixtures"/*.txt "$fixtures"/*.jsonl "$fixtures"/*.json; do
		name="${file##*/}"
		case "$name" in
			captured-*|v2.*|cloud-*-good-v1.json) expected_exit=0 ;;
			refused.*|dismiss.*) expected_exit=3 ;;
			*) expected_exit=1 ;;
		esac
		exit_code=0
		bash "$PREDICATE" --input "$file" --expected-rows 251 --expected-pages 3 >"$EVIDENCE/proof-$name.json" || exit_code=$?
		verdict=FAIL; [[ "$exit_code" != "$expected_exit" ]] || verdict=PASS
		jq -cn --arg case "$name" --arg verdict "$verdict" --argjson expected "$expected_exit" --argjson actual "$exit_code" \
			'{case:$case,verdict:$verdict,expected_exit:$expected,actual_exit:$actual}' >>"$EVIDENCE/proof-control.jsonl"
		[[ "$verdict" == PASS ]] || failed=1
	done
	while IFS= read -r cases; do
		directory="${cases%/*}"
		while IFS= read -r input; do
			file="$directory/$(jq -r .input <<<"$input")"
			local args=()
			expected_rows="$(jq -r '.rows//empty' <<<"$input")"; expected_pages="$(jq -r '.pages//empty' <<<"$input")"
			[[ -z "$expected_rows" ]] || args=(--expected-rows "$expected_rows" --expected-pages "$expected_pages")
			exit_code=0
			bash "$PREDICATE" --input "$file" "${args[@]}" >"$directory/proof-$(basename "$file").json" || exit_code=$?
			expected_exit="$(jq -r .exit <<<"$input")"; verdict=FAIL
			if [[ "$exit_code" == "$expected_exit" ]] && jq -e --arg want "$(jq -r .verdict <<<"$input")" '.verdict==$want' "$directory/proof-$(basename "$file").json" >/dev/null; then verdict=PASS; fi
			jq -cn --arg case "$file" --arg verdict "$verdict" --argjson expected "$expected_exit" --argjson actual "$exit_code" \
				'{case:$case,verdict:$verdict,expected_exit:$expected,actual_exit:$actual}' >>"$EVIDENCE/proof-control.jsonl"
			[[ "$verdict" == PASS ]] || failed=1
		done <"$cases"
	done < <(find "$EVIDENCE" -name replay-cases.jsonl -type f)
	cat "$EVIDENCE/proof-control.jsonl"
	return "$failed"
)
proof_control_mode() (
	local code=0 budget_code=0
	predicate_proof_controls || code=$?
	if [[ -n "$BINARIES" ]]; then
		budget_controls || budget_code=$?
	fi
	if [[ "$code" == 1 || "$budget_code" == 1 ]]; then return 1; fi
	if [[ "$code" != 0 ]]; then return "$code"; fi
	return "$budget_code"
)

observe_read() {
	local started code=0 ended
	started="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
	"$@" || code=$?
	ended="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
	jq -cn --arg started "$started" --arg ended "$ended" --argjson exit "$code" \
		--args '{started_at:$started,ended_at:$ended,exit:$exit,argv:$ARGS.positional}' -- "$@" >>"$EVIDENCE/observations.jsonl" || return 1
	return "$code"
}
registry_capture() (
	need docker && need sha256sum || return 2
	[[ "$IMAGE" =~ ^[A-Za-z0-9][A-Za-z0-9._/:+-]*@sha256:[a-f0-9]{64}$ ]] ||
		{ echo 'pending-cap-check: --image must be an image pinned by its full sha256 digest' >&2; return 2; }
	local media platforms platform labels hash captured_at format
	local real_platforms=()
	mkdir -p "$EVIDENCE" || return 1
	observe_read docker buildx imagetools inspect "$IMAGE" --format '{{json .Manifest.MediaType}}' >"$EVIDENCE/media-type.json" || return 1
	observe_read docker buildx imagetools inspect "$IMAGE" --raw >"$EVIDENCE/image-manifest.json" || return 1
	media="$(jq -er . "$EVIDENCE/media-type.json")" || return 1
	printf '[]\n' >"$EVIDENCE/platforms.json"
	case "$media" in
		*image.index*|*manifest.list*)
			platforms="$(observe_read docker buildx imagetools inspect "$IMAGE" --format '{{range .Manifest.Manifests}}{{.Platform.OS}}/{{.Platform.Architecture}}{{if .Platform.Variant}}/{{.Platform.Variant}}{{end}} {{end}}')" || return 1
			for platform in $platforms; do
				[[ "$platform" != unknown/unknown ]] || continue
				real_platforms+=("$platform")
			done
			for platform in "${real_platforms[@]}"; do
				[[ "$platform" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)?$ ]] || return 1
				format='{{json .Image.Config.Labels}}'
				if ((${#real_platforms[@]}>1)); then format="{{json (index .Image \"$platform\").Config.Labels}}"; fi
				labels="$(observe_read docker buildx imagetools inspect "$IMAGE" --format "$format")" || return 1
				jq --arg platform "$platform" --argjson labels "$labels" '.+[{platform:$platform,labels:$labels}]' "$EVIDENCE/platforms.json" >"$EVIDENCE/next.json" &&
					mv "$EVIDENCE/next.json" "$EVIDENCE/platforms.json" || return 1
			done ;;
		*image.manifest*|*distribution.manifest.v2*)
			labels="$(observe_read docker buildx imagetools inspect "$IMAGE" --format '{{json .Image.Config.Labels}}')" || return 1
			jq -n --argjson labels "$labels" '[{platform:"single",labels:$labels}]' >"$EVIDENCE/platforms.json" || return 1 ;;
		*) echo 'pending-cap-check: unsupported registry media type' >&2; return 1 ;;
	esac
	hash="$(sha256sum "$EVIDENCE/image-manifest.json")" || return 1
	captured_at="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
	jq -n --arg image "$IMAGE" --arg sha "${hash%% *}" --arg captured_at "$captured_at" \
		--slurpfile manifest "$EVIDENCE/image-manifest.json" --slurpfile platforms "$EVIDENCE/platforms.json" \
		'{image:$image,manifest_sha256:$sha,captured_at:$captured_at,manifest:$manifest[0],platforms:$platforms[0]}' >"$EVIDENCE/receipt.json" || return 1
	bun "$PARSER" image "$EVIDENCE" "$IMAGE"
)
registry_proof() {
	local pin="$1" directory="$REGISTRY_EVIDENCE" file
	if [[ -z "$directory" && -n "$CAPTURED" && -d "$CAPTURED/registry" ]]; then directory="$CAPTURED/registry"; fi
	if [[ -z "$directory" && -z "$CAPTURED" ]] && command -v docker >/dev/null 2>&1; then
		(IMAGE="$pin"; EVIDENCE="$EVIDENCE/registry"; registry_capture) >/dev/null || return 3
		directory="$EVIDENCE/registry"
	fi
	[[ -n "$directory" ]] || return 3
	mkdir -p "$EVIDENCE/registry" || return 1
	for file in receipt.json image-manifest.json media-type.json platforms.json; do
		[[ "$directory/$file" -ef "$EVIDENCE/registry/$file" ]] ||
			observe_read cp "$directory/$file" "$EVIDENCE/registry/$file" || return 3
	done
	bun "$PARSER" image "$EVIDENCE/registry" "$pin" >"$WORK/registry.json" || return 3
	cp "$WORK/registry.json" "$EVIDENCE/registry.json"
}
deploy_inputs() {
	required_env DISPATCH_URL PENDING_DEPLOY_REPO PENDING_DEPLOY_PROGRAM PENDING_PIN_PATH PENDING_PIN_KEY \
		PENDING_BROKER_NAMESPACE PENDING_BROKER_DEPLOYMENT PENDING_BROKER_CONTAINER PENDING_BROKER_SELECTOR
}
# Compatible requires readable ancestry, not a short SHA comparison or an HTTP 200 alone.
ancestry() {
	local required="$1" served="$2" code
	if [[ ! "$required" =~ ^[a-f0-9]{40}$ || ! "$served" =~ ^[a-f0-9]{40}$ ]]; then echo unread; return; fi
	code=0; git -C "$SOURCE_ROOT" merge-base --is-ancestor "$required" "$served" 2>/dev/null || code=$?
	case "$code" in 0) echo compatible ;; 1) echo incompatible ;; *) echo unread ;; esac
}
apply_document() {
	local path="$1" line
	line="$(jq -Rsr 'split("\n")|map(select(test("^(applied|reverted|not-applied|no-successful-apply|no-record):")))|if length==1 then .[0] else empty end' "$path")" || return 1
	[[ -n "$line" ]] || return 1
	jq -cn --arg line "$line" '$line|{verdict:(split(":")[0]),appliedCommit:((try capture("(?:Its appliedCommit is |no change since )(?<sha>[0-9a-f]{40})").sha catch null)//null),applyCompletedAt:((try capture("Its apply completed at (?<time>[0-9TZ:.+-]+)\\.").time catch null)//null)}'
}
deployment_documents() { # live or captured; no captured input is modified
	local infra="$1"
	if [[ -n "$CAPTURED" ]]; then
		observe_read cp "$CAPTURED/health.json" "$WORK/health.json" || return 1
		observe_read cp "$CAPTURED/apply-record.txt" "$WORK/apply-record.txt" || return 1
		observe_read cp "$CAPTURED/pin.txt" "$WORK/pin.txt" || return 1
	else
		need curl && need gh || return 1
		observe_read curl -fsS --max-time 30 "$DISPATCH_URL/healthz" >"$WORK/health.json" || return 1
		HEALTH_OBSERVED_AT="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
		if [[ -z "$infra" ]]; then
			printf 'no-record: no infra merge was supplied\n' >"$WORK/apply-record.txt"
			printf '\n' >"$WORK/pin.txt"
			return
		fi
		required_env PENDING_APPLY_RECORD_PATH || return 2
		observe_read gh api "repos/$PENDING_DEPLOY_REPO/contents/$PENDING_APPLY_RECORD_PATH?ref=main" -H 'Accept: application/vnd.github.raw' >"$WORK/apply-reader.sh" || return 1
		observe_read bash "$WORK/apply-reader.sh" --program "$PENDING_DEPLOY_PROGRAM" --commit "$infra" >"$WORK/apply-record.txt" || {
			# The reader's negative verdict is still evidence; a refusal with no verdict is not.
			apply_document "$WORK/apply-record.txt" >/dev/null || return 1
		}
		local applied
		applied="$(apply_document "$WORK/apply-record.txt" | jq -er '.appliedCommit//empty')" || { printf '\n' >"$WORK/pin.txt"; return; }
		observe_read gh api "repos/$PENDING_DEPLOY_REPO/contents/$PENDING_PIN_PATH?ref=$applied" -H 'Accept: application/vnd.github.raw' >"$WORK/pin-source.txt" || return 1
		bun "$PARSER" pin "$WORK/pin-source.txt" "$PENDING_PIN_KEY" >"$WORK/pin.txt" || return 1
	fi
}
rollout_proof() { # Shared all-replica proof for readers and production.
	local pin="$1" digests digest status=0
	if [[ -n "$CAPTURED" ]]; then
		observe_read cp "$CAPTURED/deployment.json" "$WORK/deployment.json" && observe_read cp "$CAPTURED/pods.json" "$WORK/pods.json" || return 1
	else
		need kubectl || return 3
		observe_read kubectl -n "$PENDING_BROKER_NAMESPACE" get deployment "$PENDING_BROKER_DEPLOYMENT" -o json >"$WORK/deployment.json" || return 1
		observe_read kubectl -n "$PENDING_BROKER_NAMESPACE" get pods -l "$PENDING_BROKER_SELECTOR" -o json >"$WORK/pods.json" || return 1
	fi
	jq --arg container "$PENDING_BROKER_CONTAINER" '{generation:.metadata.generation,observed_generation:.status.observedGeneration,replicas:(.spec.replicas//1),current:(.status.replicas//0),updated:(.status.updatedReplicas//0),ready:(.status.readyReplicas//0),images:[.spec.template.spec.containers[]|select(.name==$container)|.image]}' "$WORK/deployment.json" >"$EVIDENCE/deployment.json" || return 1
	jq --arg container "$PENDING_BROKER_CONTAINER" '[.items[]|select(.status.phase=="Running")|{deleting:(.metadata.deletionTimestamp!=null),images:[.status.containerStatuses[]?|select(.name==$container)|.imageID],ready:[.status.containerStatuses[]?|select(.name==$container)|.ready]}]' "$WORK/pods.json" >"$EVIDENCE/pods.json" || return 1
	jq -e '.replicas>0 and .current==.replicas and .updated==.replicas and .ready==.replicas and .observed_generation>=.generation' "$EVIDENCE/deployment.json" >/dev/null || status=3
	jq -e 'length>0 and all(.[];.ready==[true])' "$EVIDENCE/pods.json" >/dev/null || status=3
	jq -e '(.metadata.continue//"")==""' "$WORK/pods.json" >/dev/null || status=3
	[[ "$pin" =~ @sha256:[a-f0-9]{64}$ ]] || return 3
	digest="${pin##*@}"
	digests="$(jq -cn --arg digest "$digest" '[$digest]')"
	if [[ -s "$WORK/registry.json" ]]; then
		digests="$(jq -c .serving_digests "$WORK/registry.json")" || return 1
	fi
	jq -e --arg pin "$pin" '.images==[$pin]' "$EVIDENCE/deployment.json" >/dev/null || return 1
	jq -e --argjson allowed "$digests" 'all(.[];.images|length==1 and all(.[];capture("(?<digest>sha256:[a-f0-9]{64})$").digest as $digest|$allowed|index($digest)!=null))' "$EVIDENCE/pods.json" >/dev/null || return 1
	return "$status"
}

readers_mode() (
	[[ "$REQUIRED_COMMIT" =~ ^[a-f0-9]{40}$ ]] ||
		{ echo 'pending-cap-check: readers needs --required-commit SHA or PENDING_READER_COMMIT: use the compatible-reader merge commit on main, not the cap checkout HEAD' >&2; return 2; }
	deploy_inputs || return 2
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/pending-cap-readers.XXXXXX")" || return 1
	trap 'rm -rf "$WORK"' EXIT
	local required="$REQUIRED_COMMIT" dispatch fleet dispatch_verdict broker_verdict=unread revision="" pin="" applied status=0 rollout=0 registry=0
	deployment_documents "${PENDING_INFRA_MERGE:-}" || return $?
	bun "$PARSER" inventory "$INVENTORY" >"$WORK/inventory.jsonl" || return 1
	dispatch="$(jq -er '.commit//empty' "$WORK/health.json")" || dispatch=""
	fleet="$(jq -er '.fleet_commit//empty' "$WORK/health.json")" || fleet=""
	dispatch_verdict="$(ancestry "$required" "$dispatch")"
	if [[ "$dispatch_verdict" == compatible ]]; then dispatch_verdict="$(ancestry "$required" "$fleet")"; fi
	applied="$(apply_document "$WORK/apply-record.txt")" || return 1
	pin="$(<"$WORK/pin.txt")"
	registry_proof "$pin" || registry=$?
	[[ "$registry" != 1 ]] || return 1
	if [[ "$registry" == 0 ]]; then
		revision="$(jq -er .revision "$WORK/registry.json")" || return 1
		broker_verdict="$(ancestry "$required" "$revision")"
	fi
	rollout_proof "$pin" || rollout=$?
	if [[ "$rollout" == 1 ]]; then return 1; fi
	if [[ "$rollout" == 3 && "$broker_verdict" == compatible ]]; then broker_verdict=unread; fi
	cp "$WORK/health.json" "$EVIDENCE/health.json" && printf '%s\n' "$applied" >"$EVIDENCE/apply.json" || return 1
	git -C "$SOURCE_ROOT" ls-tree -r --name-only "$required" >"$WORK/source-members.txt" 2>/dev/null || : >"$WORK/source-members.txt"
	jq -n --arg required_commit "$required" --arg source_root "$SOURCE_ROOT" '{required_commit:$required_commit,source_root:$source_root,source:"explicit compatible-reader merge on main"}' >"$EVIDENCE/reader-source.json" || return 1
	jq -sc --rawfile source "$WORK/source-members.txt" --arg required "$required" \
		--arg dispatch "$dispatch" --arg fleet "$fleet" --arg dispatch_verdict "$dispatch_verdict" \
		--arg revision "$revision" --arg broker_verdict "$broker_verdict" --arg pin "$pin" \
		--argjson rollout "$rollout" --argjson applied "$applied" '
		($source|split("\n")|map({key:.,value:true})|from_entries) as $members |
		.[] | . as $row | ($members[.member]//false) as $exists |
		(if .role=="dispatch" then {verdict:$dispatch_verdict,deployed_identity:$dispatch,identity_source:"Dispatch /healthz commit and fleet_commit",all_replica_proof:($fleet!="")}
		 elif .role=="broker" then {verdict:(if $applied.verdict=="applied" then $broker_verdict else "unread" end),deployed_identity:(if $revision=="" then "unread: needs a bound registry receipt" else $revision end),identity_source:"apply-record appliedCommit, pin at appliedCommit, every real platform revision",all_replica_proof:($rollout==0 and $revision!="")}
		 elif .role=="web" or .role=="client" then {verdict:"no-change-needed",deployed_identity:"consumes Dispatch complete list",identity_source:"inventory behavioral tests",all_replica_proof:false}
		 elif .role=="operator-procedure" then {verdict:"operator-procedure",deployed_identity:$required,identity_source:"released source and inventory traversal tests",all_replica_proof:false}
		 else {verdict:"not-serving",deployed_identity:.required_behavior,identity_source:"inventory reason",all_replica_proof:false} end) |
		if ($exists|not) and $row.role!="artifact" then .verdict="unread" else . end |
		$row+.+{source_commit:(if $exists then $required else "unread: member absent at required source" end),pin:$pin}' \
		"$WORK/inventory.jsonl" >"$EVIDENCE/readers.jsonl" || return 1
	jq -se 'all(.[];.verdict!="incompatible" and .verdict!="unread")' "$EVIDENCE/readers.jsonl" >/dev/null || status=3
	# A served cap and an incompatible Dispatch reader contradict safe deployment order.
	if [[ "$broker_verdict" == compatible && "$dispatch_verdict" == incompatible && "$(jq -r .verdict <<<"$applied")" == applied ]]; then status=1; fi
	jq -s 'group_by(.verdict)|map({verdict:.[0].verdict,members:length})' "$EVIDENCE/readers.jsonl"
	return "$status"
)

production_mode() (
	deploy_inputs || return 2
	required_env PENDING_LOG_PROJECT PENDING_LOG_BUCKET PENDING_LOG_LOCATION PENDING_LOG_VIEW PENDING_DISPATCH_NAMESPACE PENDING_DISPATCH_CONTAINER || return 2
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/pending-cap-production.XXXXXX")" || return 1
	trap 'rm -rf "$WORK"' EXIT
	local failed=0 pending=0 served fleet verdict apply pin revision="" fleet_at read_at start apply_at pred_exit=0 registry=0
	deployment_documents "$INFRA_MERGE" || return $?
	cp "$WORK/health.json" "$EVIDENCE/health.json" || return 1
	apply="$(apply_document "$WORK/apply-record.txt")" || return 1
	printf '%s\n' "$apply" >"$EVIDENCE/apply.json"
	served="$(jq -er '.commit//empty' "$WORK/health.json")" || served=""
	fleet="$(jq -er '.fleet_commit//empty' "$WORK/health.json")" || fleet=""
	for verdict in "$(ancestry "$MERGE" "$served")" "$(ancestry "$MERGE" "$fleet")"; do
		case "$verdict" in incompatible|unread) pending=1 ;; esac
	done
	case "$(jq -r .verdict <<<"$apply")" in applied) ;; reverted) failed=1 ;; *) pending=1 ;; esac
	pin="$(<"$WORK/pin.txt")"; printf '%s\n' "$pin" >"$EVIDENCE/pin.txt"
	[[ "$pin" =~ @sha256:[a-f0-9]{64}$ ]] || pending=1
	registry_proof "$pin" || registry=$?
	if [[ "$registry" == 0 ]]; then
		revision="$(jq -er .revision "$WORK/registry.json")" || return 1
		case "$(ancestry "$MERGE" "$revision")" in incompatible|unread) pending=1 ;; esac
	elif [[ "$registry" == 1 ]]; then failed=1; else pending=1; fi
	if [[ -n "$CAPTURED" ]]; then
		[[ -f "$CAPTURED/window.json" ]] || return 1
		read_at="$(jq -er .read_at "$CAPTURED/window.json")" && fleet_at="$(jq -er .fleet_observed_at "$CAPTURED/window.json")" || return 1
	else
		need kubectl && need gcloud || return 2
		fleet_at="$HEALTH_OBSERVED_AT"
		if [[ "$(ancestry "$MERGE" "$fleet")" == compatible ]]; then
			jq -cn --arg merge "$MERGE" --arg fleet "$fleet" --arg at "$fleet_at" '{merge:$merge,fleet_commit:$fleet,observed_at:$at}' >>"$EVIDENCE/fleet-observations.jsonl"
			fleet_at="$(jq -sr --arg merge "$MERGE" '[.[]|select(.merge==$merge)|.observed_at]|min' "$EVIDENCE/fleet-observations.jsonl")"
		fi
	fi
	local rollout=0
	rollout_proof "$pin" || rollout=$?
	case "$rollout" in 1) failed=1 ;; 3) pending=1 ;; esac
	[[ -n "$CAPTURED" ]] || read_at="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
	apply_at="$(jq -r '.applyCompletedAt//empty' <<<"$apply")"
	if [[ -n "$apply_at" ]]; then
		start="$(bun "$PARSER" window "$fleet_at" "$apply_at" "$read_at")" || return 1
	else pending=1; start="$read_at"; fi
	jq -n --arg start "$start" --arg end "$read_at" --arg fleet_observed_at "$fleet_at" '{start:$start,end:$end,fleet_observed_at:$fleet_observed_at}' >"$EVIDENCE/window.json"
	if [[ -n "$CAPTURED" ]]; then observe_read cp "$CAPTURED/dispatch-lines.jsonl" "$WORK/dispatch-lines.jsonl" || return 1
	else
		local filter
		filter="resource.type=\"k8s_container\" AND resource.labels.namespace_name=\"$PENDING_DISPATCH_NAMESPACE\" AND resource.labels.container_name=\"$PENDING_DISPATCH_CONTAINER\" AND timestamp>=\"$start\" AND timestamp<=\"$read_at\" AND (textPayload:\"dispatch: request\" OR jsonPayload.message=\"dispatch: request\" OR jsonPayload.msg=\"dispatch: request\") AND (textPayload:\"/api/v1/credential-requests\" OR textPayload:\"/api/v2/credential-requests\" OR jsonPayload.route:\"/api/v1/credential-requests\" OR jsonPayload.route:\"/api/v2/credential-requests\")"
		# gcloud has no default limit for logging read. Never add --limit here.
		observe_read gcloud logging read "$filter" --project "$PENDING_LOG_PROJECT" --bucket "$PENDING_LOG_BUCKET" --location "$PENDING_LOG_LOCATION" --view "$PENDING_LOG_VIEW" --order=asc --format=json >"$WORK/dispatch-lines.jsonl" || return 1
	fi
	bash "$PREDICATE" --input "$WORK/dispatch-lines.jsonl" --redacted-out "$EVIDENCE/dispatch-lines.jsonl" >"$EVIDENCE/predicate.json" || pred_exit=$?
	case "$pred_exit" in 0) ;; 3) pending=1 ;; *) failed=1 ;; esac
	verdict=pass
	if [[ "$failed" == 1 ]]; then verdict=fail; elif [[ "$pending" == 1 ]]; then verdict=pending; fi
	jq -n --arg verdict "$verdict" --arg merge "$MERGE" --arg infra_merge "$INFRA_MERGE" --arg image_revision "$revision" \
		'{verdict:$verdict,merge:$merge,infra_merge:$infra_merge,image_revision:$image_revision}' >"$EVIDENCE/production.json"
	cat "$EVIDENCE/production.json"
	[[ "$failed" == 0 ]] || return 1
	[[ "$pending" == 0 ]] || return 3
)

main() {
	local mode="${1:-}" option
	if ((BASH_VERSINFO[0]<5 || (BASH_VERSINFO[0]==5 && BASH_VERSINFO[1]<1))); then echo 'pending-cap-check: needs bash 5.1' >&2; return 2; fi
	[[ "$mode" != --help && "$mode" != -h ]] || { usage; return; }
	[[ $# -gt 0 ]] || { usage >&2; return 2; }; shift
	SOURCE_ROOT="$ROOT"; OUT=""; EVIDENCE=""; BINARIES=""; CAPTURED=""; INVENTORY=""; REQUIRED_COMMIT="${PENDING_READER_COMMIT:-}"; MERGE=""; INFRA_MERGE=""; REGISTRY_EVIDENCE=""; IMAGE=""
	while [[ $# -gt 0 ]]; do
		[[ $# -ge 2 && -n "$2" ]] || { usage >&2; return 2; }
		option="$1"
		case "$option" in
			--source-root) SOURCE_ROOT="$2" ;; --out) OUT="$2" ;; --evidence) EVIDENCE="$2" ;; --binaries) BINARIES="$2" ;;
			--inventory-source) INVENTORY="$2" ;; --required-commit) REQUIRED_COMMIT="$2" ;; --from-captured) CAPTURED="$2" ;;
			--registry-evidence) REGISTRY_EVIDENCE="$2" ;; --image) IMAGE="$2" ;;
			--merge) MERGE="$2" ;; --infra-merge) INFRA_MERGE="$2" ;; *) usage >&2; return 2 ;;
		esac
		shift 2
	done
	need jq && need bun && need git || return 2
	for option in "$SOURCE_ROOT" "$OUT" "$EVIDENCE" "$BINARIES" "$CAPTURED" "$REGISTRY_EVIDENCE"; do
		[[ -z "$option" || "$option" == /* ]] || { echo 'pending-cap-check: directory arguments must be absolute' >&2; return 2; }
	done
	case "$mode" in
		registry-capture) [[ -n "$IMAGE" && -n "$EVIDENCE" ]] || { usage >&2; return 2; }; registry_capture ;;
		build) [[ -n "$OUT" ]] || { usage >&2; return 2; }; build_mode ;;
		run|capture|controls)
			[[ -n "$BINARIES" && -n "$EVIDENCE" ]] || { usage >&2; return 2; }
			mkdir -p "$EVIDENCE" || return 1
			case "$mode" in
				run) runtime_inputs && scenario all "$BINARIES/broker" "$BINARIES/dispatch" ;;
				capture) capture_mode ;;
				controls) controls_mode ;;
			esac ;;
		proof-control|readers|production)
			[[ -n "$EVIDENCE" ]] || { usage >&2; return 2; }
			[[ "$mode" != readers || -f "$INVENTORY" ]] || { usage >&2; return 2; }
			[[ "$mode" != production || ( "$MERGE" =~ ^[a-f0-9]{40}$ && "$INFRA_MERGE" =~ ^[a-f0-9]{40}$ ) ]] || { usage >&2; return 2; }
			mkdir -p "$EVIDENCE" || return 1
			case "$mode" in proof-control) proof_control_mode ;; readers) readers_mode ;; production) production_mode ;; esac ;;
		*) usage >&2; return 2 ;;
	esac
}
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then main "$@"; fi
