#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317,SC2329 # each launcher's own lines and anchors keep its own expansions; checks run by name through judge and the traps
# packages/envoy/scripts/fresh-broker-check.sh
#
# The real-process proof of each fresh-database broker launcher: the launcher runs from its own
# create-database step on real PostgreSQL with the broker built from the tested source, and this
# script judges what its processes and its database did.
#
#   fresh-broker-check.sh --source-root DIR --artifacts DIR --launcher NAME --control CONTROL
#
# NAME is one of dev-broker, dev-airlock, dev-stack, callout, dispatch-e2e, ci-results, fleet, solo,
# restricted-member, media and approve. CONTROL is one of:
#
#   none          the launcher as it is: its explicit migrate succeeds before its first serving
#                 process, every serving process answers health, one representative operation of
#                 the launcher succeeds, and its stop leaves no process and no database behind;
#   omit-migrate  a scratch copy of the source under TMPDIR with only that launcher's migrate call
#                 removed (the edit must change the file): the real broker exits nonzero before it
#                 listens, naming the first missing embedded migration, and no stack becomes ready;
#   fail-migrate  a scratch copy whose launcher first plants an incompatible recorded identity of
#                 version 1 in the database the launcher itself created: the real migrate command
#                 refuses it, no serving broker process starts, and the stop leaves nothing behind.
#                 dev-airlock's nested dev-broker.sh still migrates and serves its own database.
#
# The tested broker is built once from --source-root; a launcher with a prebuilt-binary option
# (DEV_BROKER_BROKER_BIN, dev-stack.sh --binaries, DISPATCH_E2E_BROKER_BIN_DIR) runs that build, and
# every other launcher builds the same source itself. A scratch copy changes only the launcher's
# file. Nothing here stands in for the broker or for its migrate command.
#
# PostgreSQL is TEST_PG_DSN, else BROKER_TEST_DATABASE_URL: a disposable server on which this run may
# create databases. A missing DSN is a usage error (exit 2), never a skip, and the live sessions
# database is refused. The DSN reaches each process through its environment and psql through
# lib/pg-url.sh; no argument, result row or artifact holds it.
#
# It prints one PASS:, FAIL: or UNKNOWN: line per observation (one per replica where a launcher
# starts several), then a summary line, and writes <artifacts>/<launcher>-<control>.json with every
# row. Exit 0: every row passed; 1: a row failed; 2: usage; 3: no row failed and one could not be
# judged (a missing prerequisite, a stack that never answered). The media row needs passwordless
# sudo, unshare, setpriv, Playwright's Chromium and a loopback database, and runs on the authorized
# grade route; without them it is UNKNOWN, never a pass.
set -uo pipefail
# The proof reads private LOGIN capabilities; inherited tracing must not print them.
{ set +x; } 2>/dev/null

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"

usage() {
	cat <<'EOF'
usage: fresh-broker-check.sh --source-root DIR --artifacts DIR --launcher NAME --control none|omit-migrate|fail-migrate

NAME: dev-broker dev-airlock dev-stack callout dispatch-e2e ci-results fleet solo
      restricted-member media approve
Both directories are absolute. TEST_PG_DSN (else BROKER_TEST_DATABASE_URL) names the disposable
PostgreSQL server. Exit 0 pass, 1 fail, 2 usage, 3 unjudged.
EOF
}

refuse() {
	printf 'fresh-broker-check: %s\n' "$1" >&2
	usage >&2
	exit 2
}

SOURCE_ROOT="" ARTIFACTS="" LAUNCHER="" CONTROL=""
while [ $# -gt 0 ]; do
	[ $# -ge 2 ] || refuse "$1 needs a value"
	case "$1" in
	--source-root) SOURCE_ROOT="$2" ;;
	--artifacts) ARTIFACTS="$2" ;;
	--launcher) LAUNCHER="$2" ;;
	--control) CONTROL="$2" ;;
	*) refuse "unexpected argument $1" ;;
	esac
	shift 2
done
case "$LAUNCHER" in
dev-broker | dev-airlock | dev-stack | callout | dispatch-e2e | ci-results | fleet | solo | restricted-member | media | approve) ;;
*) refuse "--launcher must name one of the eleven fresh-database launchers, not '$LAUNCHER'" ;;
esac
case "$CONTROL" in
none | omit-migrate | fail-migrate) ;;
*) refuse "--control must be none, omit-migrate or fail-migrate, not '$CONTROL'" ;;
esac
[[ "$SOURCE_ROOT" == /* && "$ARTIFACTS" == /* ]] || refuse "--source-root and --artifacts must be absolute"
[ -f "$SOURCE_ROOT/packages/envoy/go.mod" ] || refuse "--source-root $SOURCE_ROOT holds no packages/envoy/go.mod"
SOURCE_ROOT="$(cd "$SOURCE_ROOT" && pwd -P)"

DSN="${TEST_PG_DSN:-${BROKER_TEST_DATABASE_URL:-}}"
[ -n "$DSN" ] || refuse "TEST_PG_DSN or BROKER_TEST_DATABASE_URL must name a disposable PostgreSQL server; this proof never skips"
if [ -n "${OMP_SESSION_SQL_DSN_FILE:-}" ] && [ -r "$OMP_SESSION_SQL_DSN_FILE" ] && [ "$(tr -d '\n' <"$OMP_SESSION_SQL_DSN_FILE")" = "$DSN" ]; then
	refuse "the DSN is the live sessions database's; name a disposable server"
fi
[[ "$DSN" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]] || refuse "the DSN must be postgres://<user>@<host>:<port>/<database>"
DSN_SERVER="${BASH_REMATCH[1]}"
DSN_QUERY="${BASH_REMATCH[3]:-}"
# The credentials' password, read only to keep it out of every row this script writes.
PASSWORD=""
if [[ "$DSN_SERVER" =~ ^postgres(ql)?://[^:/@]*:([^@/]*)@ ]]; then PASSWORD="${BASH_REMATCH[2]}"; fi

for tool in go jq curl psql setsid sha256sum tar awk diff date stat; do
	command -v "$tool" >/dev/null 2>&1 || refuse "needs $tool on PATH"
done
mkdir -p "$ARTIFACTS" || refuse "cannot create --artifacts $ARTIFACTS"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/fresh-broker-check.XXXXXX")" || exit 1
ROWS="$WORK/rows.jsonl"
: >"$ROWS"
STARTED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
ROW_COUNT=0 FAILED=0 UNJUDGED=0
GROUP_PIDS=()
GROUP_PID=""
WATCH_PID=""
DRIVER_DATABASES=()
HEAD_BROKER="" HEAD_SHA256=""
EXIT_STATUS=0
GO_STATUS=0 GO_OUTPUT=""

# The planted row: version 1 recorded under an identity no embedded file has, in the version table
# shape the runner creates, so the real migrate command refuses it (pgmigrate.Refusal).
PLANTED_NAME="0001_fresh_broker_check_planted.up.sql"
PLANT_SQL="create table broker_schema_migrations (version bigint primary key, applied_at timestamptz not null default now(), name text, checksum text, applied_checksum text); alter table broker_schema_migrations owner to cipher_migrate; grant select on broker_schema_migrations to cipher_serving; insert into broker_schema_migrations (version, name, checksum, applied_checksum) values (1, '$PLANTED_NAME', repeat('f', 64), repeat('f', 64))"
MIGRATIONS_DIR="$SOURCE_ROOT/packages/envoy/internal/cipher/store/migrations"
FIRST_MIGRATION="$(find "$MIGRATIONS_DIR" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | LC_ALL=C sort | head -n1)"
[ -n "$FIRST_MIGRATION" ] || refuse "the source holds no embedded broker migration"
FIRST_ID="${FIRST_MIGRATION%%_*}"
FIRST_ID="$((10#$FIRST_ID))"
# The serving gate's refusal of an empty schema (store.CheckServingVersions).
MISSING_FIRST="missing required migration $FIRST_ID ($FIRST_MIGRATION)"
EMBEDDED_COUNT="$(find "$MIGRATIONS_DIR" -maxdepth 1 -name '*.up.sql' | wc -l)"

cleanup() {
	local pid name
	if [ -n "${WATCH_PID:-}" ]; then
		kill -TERM "$WATCH_PID" 2>/dev/null || true
		wait "$WATCH_PID" 2>/dev/null || true
		WATCH_PID=""
	fi
	for pid in "${GROUP_PIDS[@]+"${GROUP_PIDS[@]}"}"; do
		stop_group "$pid" >/dev/null 2>&1 || true
	done
	for name in "${DRIVER_DATABASES[@]+"${DRIVER_DATABASES[@]}"}"; do
		admin_sql "drop database if exists $name with (force)" >/dev/null 2>&1 || true
	done
	rm -rf -- "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# --- Rows ------------------------------------------------------------------------------------------

row() { # <PASS|FAIL|UNKNOWN> <row> <detail>
	local status="$1" name="$2" detail="$3"
	if [ -n "$PASSWORD" ] && [[ "$detail" == *":$PASSWORD@"* || "$detail" == *"$DSN"* ]]; then
		detail="[a database credential was found in this row's detail and was left out]"
		status=FAIL
	fi
	ROW_COUNT=$((ROW_COUNT + 1))
	case "$status" in
	FAIL) FAILED=$((FAILED + 1)) ;;
	UNKNOWN) UNJUDGED=$((UNJUDGED + 1)) ;;
	esac
	jq -cn --arg row "$name" --arg status "$status" --arg detail "$detail" '{row:$row,status:$status,detail:$detail}' >>"$ROWS"
	printf '%s: %s %s: %s: %s\n' "$status" "$LAUNCHER" "$CONTROL" "$name" "$detail"
}

judge() { # <row> <detail> <command...>
	local name="$1" detail="$2"
	shift 2
	if "$@"; then row PASS "$name" "$detail"; else row FAIL "$name" "$detail"; fi
}

finish() {
	local status=PASS code=0 head
	if [ "$UNJUDGED" -gt 0 ] || [ "$ROW_COUNT" -eq 0 ]; then status=UNKNOWN code=3; fi
	if [ "$FAILED" -gt 0 ]; then status=FAIL code=1; fi
	head="$(git -C "$SOURCE_ROOT" rev-parse HEAD 2>/dev/null || echo unknown)"
	jq -n --arg launcher "$LAUNCHER" --arg control "$CONTROL" --arg source_root "$SOURCE_ROOT" --arg head "$head" \
		--arg broker_sha256 "$HEAD_SHA256" --arg started "$STARTED_AT" --arg ended "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
		--arg status "$status" --slurpfile rows "$ROWS" \
		'{launcher:$launcher,control:$control,source_root:$source_root,head:$head,head_broker_sha256:$broker_sha256,started_at:$started,ended_at:$ended,status:$status,rows:$rows}' \
		>"$ARTIFACTS/$LAUNCHER-$CONTROL.json" || code=1
	printf '%s: fresh-broker-check %s %s: %d rows, %d failed, %d unjudged (%s)\n' \
		"$status" "$LAUNCHER" "$CONTROL" "$ROW_COUNT" "$FAILED" "$UNJUDGED" "$ARTIFACTS/$LAUNCHER-$CONTROL.json"
	exit "$code"
}

# unjudged ends the run UNKNOWN with one row naming what was missing.
unjudged() { # <row> <detail>
	row UNKNOWN "$1" "$2"
	finish
}

# --- Database --------------------------------------------------------------------------------------

admin_sql() { pg_url_run "$DSN" psql -X -Atq -v ON_ERROR_STOP=1 -c "$1"; }
database_url() { printf '%s/%s%s' "$DSN_SERVER" "$1" "$DSN_QUERY"; }
database_gone() { [ "$(admin_sql "select count(*) from pg_database where datname = '$1'")" = 0 ]; }
databases_gone() { # <name...>: every named database is gone; an empty name is one never read
	local name
	for name in "$@"; do
		if [ -z "$name" ] || ! database_gone "$name"; then return 1; fi
	done
}
create_driver_database() { # <name>: a database of this run's own, dropped on exit
	admin_sql "create database $1" >/dev/null || return 1
	DRIVER_DATABASES+=("$1")
}
random_name() { printf 'fresh_check_%s' "$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"; }
versions_recorded() { # <database>: the version rows that record a name and an identity
	pg_url_run "$(database_url "$1")" psql -X -Atq -v ON_ERROR_STOP=1 \
		-c "select count(*) from broker_schema_migrations where name is not null and checksum is not null"
}
ci_results_databases() {
	admin_sql "select coalesce(string_agg(datname, ' ' order by datname), '') from pg_database where datname like 'ci\_results\_broker\_%'"
}

# Snapshot only identities and a private directory's name, never its capabilities.
# A serving backend must already exist: a published file alone is not startup proof.
snapshot_roles() { # <launcher work directory>
	local root="$1" dir="" candidate migration serving database migrate_login serving_login active file count=0
	[ -n "$root" ] && [ -d "$root" ] || return 1
	local candidates=("$root/capabilities" "$root"/cipher-roles.*/capabilities "$root"/cipher-roles-*/capabilities)
	for candidate in "${candidates[@]}"; do
		[ -d "$candidate" ] || continue
		dir="$candidate"
		count=$((count + 1))
	done
	[ "$count" = 1 ] || return 1
	[ "$(stat -c %a "$dir")" = 700 ] && [ "$(stat -c %a "${dir%/*}")" = 700 ] || return 1
	for file in migration-url serving-url cleanup.sql; do
		[ -s "$dir/$file" ] && [ "$(stat -c %a "$dir/$file")" = 600 ] || return 1
	done
	migration="$(cat "$dir/migration-url")" serving="$(cat "$dir/serving-url")"
	database="${serving%%\?*}"; database="${database##*/}"
	migrate_login="${migration#*://}"; migrate_login="${migrate_login%%:*}"
	serving_login="${serving#*://}"; serving_login="${serving_login%%:*}"
	[[ "$migrate_login" =~ ^cipher_fixture_migrate_[a-f0-9]+$ &&
		"$serving_login" =~ ^cipher_fixture_serving_[a-f0-9]+$ &&
		"$database" =~ ^[a-z0-9_]+$ ]] || return 1
	active="$(admin_sql "select count(*) from pg_stat_activity where datname='$database' and usename='$serving_login'")" || return 1
	[ "$active" -gt 0 ] || return 1
	[ "$(pg_url_run "$migration" psql -X -Atq -v ON_ERROR_STOP=1 -c 'select session_user')" = "$migrate_login" ] || return 1
	[ "$(pg_url_run "$serving" psql -X -Atq -v ON_ERROR_STOP=1 -c "select session_user where pg_has_role(session_user,'cipher_serving','USAGE') and not pg_has_role(session_user,'cipher_migrate','MEMBER')")" = "$serving_login" ] || return 1
	(umask 077; printf '%s\n' "${dir%/*}" "$migrate_login" "$serving_login" >"$WORK/roles-${root##*/}")
}

roles_gone() { # <launcher work directory>: this invocation's LOGINs and capability files
	local state=()
	[ -f "$WORK/roles-${1##*/}" ] || return 1
	mapfile -t state <"$WORK/roles-${1##*/}"
	[ "${#state[@]}" = 3 ] && [ ! -e "${state[0]}" ] &&
		[ "$(admin_sql "select count(*) from pg_roles where rolname in ('${state[1]}','${state[2]}')")" = 0 ]
}

# Capture short-lived owners while their suites run; each snapshot is taken once.
roles_watch() { # <TMPDIR> <launcher pid>
	local dir
	while kill -0 "$2" 2>/dev/null; do
		for dir in "$1"/dev-stack.* "$1"/ci-results-stack-* "$1"/dispatch-e2e-cipher-roles.*; do
			[ -d "$dir" ] && [ ! -f "$WORK/roles-${dir##*/}" ] || continue
			snapshot_roles "$dir" >/dev/null 2>&1 || true
		done
		sleep 0.2
	done
}

# --- Processes -------------------------------------------------------------------------------------

# start_group runs a launcher in a session of its own, so its pid is its process group's id and the
# stop reaches every process it started, a go build among them.
start_group() { # <log> <command...>
	local log="$1"
	shift
	setsid "$@" >"$log" 2>&1 &
	GROUP_PID=$!
	GROUP_PIDS+=("$GROUP_PID")
}

# stop_group sends SIGTERM to the whole group, which each launcher's own EXIT trap answers by
# stopping what it started and dropping its databases, and SIGKILL after 120 s. It answers whether
# the group ended on SIGTERM.
stop_group() { # <pid>
	local pid="$1" i kept=() other
	kill -TERM -- "-$pid" 2>/dev/null || true
	for ((i = 0; i < 240; i++)); do
		if ! kill -0 -- "-$pid" 2>/dev/null; then
			wait "$pid" 2>/dev/null
			for other in "${GROUP_PIDS[@]+"${GROUP_PIDS[@]}"}"; do [ "$other" = "$pid" ] || kept+=("$other"); done
			GROUP_PIDS=("${kept[@]+"${kept[@]}"}")
			return 0
		fi
		sleep 0.5
	done
	kill -KILL -- "-$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null
	return 1
}

group_ended() { ! kill -0 -- "-$1" 2>/dev/null; }

await_line() { # <log> <grep -E pattern> <seconds> <pid>: 0 once found; 1 once pid ended first; 2 after the seconds
	local i
	for ((i = 0; i < $3 * 2; i++)); do
		grep -qE "$2" "$1" 2>/dev/null && return 0
		if ! kill -0 "$4" 2>/dev/null; then
			grep -qE "$2" "$1" 2>/dev/null && return 0
			return 1
		fi
		sleep 0.5
	done
	return 2
}

await_exit() { # <pid> <seconds>: sets EXIT_STATUS, 124 when the process outlived the seconds
	local i
	for ((i = 0; i < $2 * 2; i++)); do
		if ! kill -0 "$1" 2>/dev/null; then
			EXIT_STATUS=0
			wait "$1" || EXIT_STATUS=$?
			return 0
		fi
		sleep 0.5
	done
	EXIT_STATUS=124
	return 1
}

# refused_exit: the awaited launcher ended, and not with 0.
refused_exit() { [ "$EXIT_STATUS" != 0 ] && [ "$EXIT_STATUS" != 124 ]; }

# --- Logs ------------------------------------------------------------------------------------------

# Each broker logs one JSON object per line; a line being written parses as nothing.
log_has_record() { # <log> <message>
	[ -s "$1" ] && jq -Rne --arg message "$2" 'any(inputs | fromjson? | objects; .message == $message)' "$1" >/dev/null 2>&1
}
log_fatal_has() { # <log> <text>
	[ -s "$1" ] && jq -Rne --arg text "$2" 'any(inputs | fromjson? | objects; .message == "broker: fatal" and ((.error // "") | contains($text)))' "$1" >/dev/null 2>&1
}
first_record_ns() { # <log>: the first record's time, in nanoseconds since the epoch
	local at
	at="$(jq -Rr 'fromjson? | objects | .time // empty' "$1" 2>/dev/null | head -n1)"
	[ -n "$at" ] && date -d "$at" +%s%N
}
# migrated_before <migrate log> <serving log>: the migrate command reported every migration applied,
# and the serving process's first record is later than the migrate command's last write.
migrated_before() {
	local migrated serving
	grep -qF 'migrate: all migrations applied' "$1" 2>/dev/null || return 1
	migrated="$(date -r "$1" +%s%N)" || return 1
	serving="$(first_record_ns "$2")" || return 1
	[ -n "$serving" ] && [ "$serving" -gt "$migrated" ]
}
# refused_missing_first <serving log>: the broker started, logged the gate's refusal naming the first
# embedded migration, and never listened.
refused_missing_first() {
	log_fatal_has "$1" "$MISSING_FIRST" && ! log_has_record "$1" "broker listening"
}
none_listened() { # <serving log...>
	local log
	for log in "$@"; do
		if log_has_record "$log" "broker listening"; then return 1; fi
	done
}
# no_serving_process <log...>: no serving broker wrote a record: its first, the stop budget, comes
# before it opens the database, and the migrate command never logs it.
no_serving_process() {
	local log
	for log in "$@"; do
		if log_has_record "$log" "broker stop budget" || log_has_record "$log" "broker listening"; then return 1; fi
	done
}
said_and_nothing_served() { # <launcher log> <its migrate-failure line> <serving log...>
	local log="$1" text="$2"
	shift 2
	grep -qF "$text" "$log" 2>/dev/null && no_serving_process "$@"
}
no_spawn_served() { # <directory of broker<n>.log>
	local logs=("$1"/broker*.log)
	[ -e "${logs[0]}" ] || return 0
	no_serving_process "${logs[@]}"
}
planted_refusal_in() { # <log>
	grep -qF 'migrations refused' "$1" 2>/dev/null && grep -qF "$PLANTED_NAME" "$1" 2>/dev/null
}
not_logged() { ! grep -qE "$2" "$1" 2>/dev/null; } # <log> <grep -E pattern>
health_ok() { # <base URL>
	[ "$(curl -s -o /dev/null --max-time 10 -w '%{http_code}' "$1/healthz")" = 200 ]
}
banner_value() { # <log> <exported name>
	sed -n "s/^  export $2=\(.*\)\$/\1/p" "$1" | tail -n1
}
logged_value() { # <log> <sed -E pattern with one group>
	sed -nE "s|$2|\1|p" "$1" | head -n1
}
# with_banner runs a command with every export a launcher's ready banner printed, as its header
# tells a second shell to.
with_banner() { # <log> <command...>
	local log="$1"
	shift
	(
		eval "$(sed -n 's/^  \(export [A-Z][A-Z_0-9]*=.*\)$/\1/p' "$log")"
		"$@"
	)
}

# --- Builds ----------------------------------------------------------------------------------------

# build_head builds the tested broker from --source-root once; it starts nothing.
build_head() {
	mkdir -p "$WORK/head" || return 1
	if ! (cd "$SOURCE_ROOT/packages/envoy" && CGO_ENABLED=0 GOWORK=off go build -trimpath -o "$WORK/head/broker" ./cmd/cipherd) >"$WORK/build.log" 2>&1; then
		unjudged "head broker build" "go build of the tested source's broker failed"
	fi
	HEAD_BROKER="$WORK/head/broker"
	HEAD_SHA256="$(sha256sum "$HEAD_BROKER" | cut -d' ' -f1)"
	row PASS "head broker" "built from $SOURCE_ROOT/packages/envoy, sha256 $HEAD_SHA256"
}
build_tools() { # <directory> <name=package>...: other binaries of the tested source, in one go build
	local dir="$1" entry packages=()
	shift
	mkdir -p "$dir" || return 1
	for entry in "$@"; do packages+=("${entry#*=}"); done
	(cd "$SOURCE_ROOT/packages/envoy" && GOWORK=off go build -o "$dir/" "${packages[@]}") >>"$WORK/build.log" 2>&1 || return 1
	# go build names each binary after its package's last path element; rename those named otherwise.
	for entry in "$@"; do
		[ "${entry%%=*}" = "${entry##*/}" ] || mv -f "$dir/${entry##*/}" "$dir/${entry%%=*}" || return 1
	done
}
stack_binaries() { # <directory>: what dev-stack.sh --binaries takes, its broker the tested build
	build_tools "$1" dev-oidc-issuer=./cmd/dev-oidc-issuer dispatch=./cmd/dispatch listener=./cmd/listener \
		agent-secrets=./cmd/cipher agent-secrets-helper=./cmd/cipher-helper natsd=./internal/testnats/cmd/natsd \
		natsprobe=./cmd/natsprobe || unjudged "stack binaries" "go build of the stack's other binaries failed"
	cp "$HEAD_BROKER" "$1/broker" || unjudged "stack binaries" "the tested broker could not be copied into the stack's binaries"
}

# --- Scratch copies --------------------------------------------------------------------------------

# make_tree copies the named paths of the source into a scratch tree, without VCS data, installed
# dependencies or build output, and links every other package, the scripts directory and the
# installed dependencies back, so a launcher of the copy builds and runs the tested source.
make_tree() { # <tree> <path...>
	local tree="$1" path entry
	shift
	mkdir -p "$tree/packages" || return 1
	for path in "$@"; do
		mkdir -p "$tree/$(dirname "$path")" || return 1
		tar -C "$SOURCE_ROOT" --exclude=.git --exclude=node_modules --exclude=.lake --exclude=test-results \
			--exclude=playwright-report --exclude=packages/envoy/out -cf - "$path" | tar -C "$tree" -xf - || return 1
	done
	for entry in "$SOURCE_ROOT"/packages/*; do
		[ -e "$tree/packages/${entry##*/}" ] || ln -s "$entry" "$tree/packages/${entry##*/}" || return 1
	done
	[ -e "$tree/scripts" ] || ln -s "$SOURCE_ROOT/scripts" "$tree/scripts" || return 1
	for entry in package.json bun.lock bunfig.toml tsconfig.json tsconfig.base.json; do
		[ ! -f "$SOURCE_ROOT/$entry" ] || cp "$SOURCE_ROOT/$entry" "$tree/$entry" || return 1
	done
	for entry in . packages/dispatch packages/envoy-client packages/cipher-client packages/contracts packages/test-fixtures packages/proof-editor; do
		if [ -d "$SOURCE_ROOT/$entry/node_modules" ] && [ -d "$tree/$entry" ] && [ ! -L "$tree/$entry" ] && [ ! -e "$tree/$entry/node_modules" ]; then
			ln -s "$SOURCE_ROOT/$entry/node_modules" "$tree/$entry/node_modules" || return 1
		fi
	done
}

# edit_launcher applies the run's control to the scratch copy of a launcher's file and keeps its
# diff. omit-migrate deletes the block from the one line start matches through the first later line
# end matches (the start line alone when end is empty); fail-migrate puts the plant line after the
# start line, or before it with "before". Either fails unless the file changed, and omit-migrate
# unless the migrate marker was there before and is gone after.
edit_launcher() { # <file> <start ERE> <end ERE or ""> <migrate marker ERE> <plant line> [before]
	local file="$1" start="$2" end="$3" marker="$4" plant="$5" where="${6:-after}" before="$WORK/edit-before" changed status
	if [ "$(grep -cE "$start" "$file")" != 1 ]; then
		row FAIL "scratch edit" "${file#"$WORK"/tree/} holds no single line matching the control's anchor"
		return 1
	fi
	cp "$file" "$before" || return 1
	if [ "$CONTROL" = omit-migrate ]; then
		if ! grep -qE "$marker" "$before"; then
			row FAIL "scratch edit" "${file#"$WORK"/tree/} holds no explicit migrate call to remove"
			return 1
		fi
		START="$start" STOP="$end" awk 'state == 0 && $0 ~ ENVIRON["START"] { state = (ENVIRON["STOP"] == "" ? 2 : 1); next }
			state == 1 { if ($0 ~ ENVIRON["STOP"]) state = 2; next } { print }' "$before" >"$file" || return 1
	else
		START="$start" PLANT="$plant" WHERE="$where" awk '$0 ~ ENVIRON["START"] && ENVIRON["WHERE"] == "before" { print ENVIRON["PLANT"] }
			{ print } $0 ~ ENVIRON["START"] && ENVIRON["WHERE"] == "after" { print ENVIRON["PLANT"] }' "$before" >"$file" || return 1
	fi
	diff -u "$before" "$file" >"$WORK/control.diff"
	status=$?
	if [ "$status" != 1 ]; then
		row FAIL "scratch edit" "the $CONTROL edit changed nothing in ${file#"$WORK"/tree/}"
		return 1
	fi
	if [ "$CONTROL" = omit-migrate ] && grep -qE "$marker" "$file"; then
		row FAIL "scratch edit" "an explicit migrate call is still in ${file#"$WORK"/tree/} after the edit"
		return 1
	fi
	changed="$(grep -cE '^[-+][^-+]' "$WORK/control.diff")"
	row PASS "scratch edit" "$CONTROL changed $changed line(s) of the scratch copy of ${file#"$WORK"/tree/}"
}

# plant_line is the plant as a line of the launcher's own, run with the launcher's own psql helper on
# the launcher's own database variable.
plant_line() { # <indent> <command that takes psql's arguments>
	printf '%s%s -X -q -v ON_ERROR_STOP=1 -c "%s"' "$1" "$2" "$PLANT_SQL"
}

# --- dev-broker ------------------------------------------------------------------------------------

DEV_BROKER_START='^echo "dev-broker: migrating the broker database\.\.\." >&2$'
WORK_DIR_MIGRATE_MARKER=' migrate >"[$]WORK_DIR/migrate\.log"'

# dev_broker_release enrols a pod of the registered service, as the stack's banner shows, and has
# its session granted and released DEMO_SERVICE_TOKEN, whose value never reaches a command line.
dev_broker_release() { # <stack log>
	local log="$1" keys="$WORK/dev-broker-keys" dir thumbprint
	dir="$(banner_value "$log" DEV_BROKER_DIR)"
	mkdir -p "$keys" || return 1
	thumbprint="$("$dir/bin/agent-secrets" keygen --out "$keys")" || return 1
	with_banner "$log" "$dir/bin/dev-airlock-stands" enroll-pod --url "$(banner_value "$log" AGENT_SECRETS_URL)" \
		--service "$(banner_value "$log" DEV_BROKER_SERVICE)" --token-file "$dir/registrar-token" \
		--pod-token-file "$dir/pod-token" --pod-uid "$(banner_value "$log" DEV_BROKER_POD_UID)" \
		--thumbprint "$thumbprint" >"$WORK/dev-broker-enrollment.json" 2>>"$WORK/dev-broker-op.log" || return 1
	jq -je '.enrollment_id | strings' "$WORK/dev-broker-enrollment.json" >"$keys/enrollment" || return 1
	AGENT_SECRETS_KEY_DIR="$keys" with_banner "$log" "$dir/bin/agent-secrets" DEMO_SERVICE_TOKEN -- \
		sh -c 'test -n "$DEMO_SERVICE_TOKEN"' >>"$WORK/dev-broker-op.log" 2>&1
}

run_dev_broker() {
	local log="$WORK/dev-broker.log" launcher="$SOURCE_ROOT/packages/envoy/scripts/dev-broker.sh" dir database result
	if [ "$CONTROL" != none ]; then
		make_tree "$WORK/tree" packages/envoy || unjudged "scratch copy" "the source could not be copied"
		launcher="$WORK/tree/packages/envoy/scripts/dev-broker.sh"
		edit_launcher "$launcher" "$DEV_BROKER_START" '^fi$' "$WORK_DIR_MIGRATE_MARKER" "$(plant_line '' 'pg_url_run "$POSTGRES_URL" psql')" || finish
	fi
	DEV_BROKER_POSTGRES_URL="$DSN" DEV_BROKER_BROKER_BIN="$HEAD_BROKER" start_group "$log" bash "$launcher"
	await_line "$log" '^dev-broker: ready\.$' 1800 "$GROUP_PID"
	result=$?
	database="$(logged_value "$log" '^dev-broker: created isolated database ([a-z0-9_]+)$')"
	dir="$(logged_value "$log" '^dev-broker: workdir (.*)$')"
	if [ "$CONTROL" = none ]; then
		[ "$result" = 0 ] || unjudged "stack ready" "dev-broker.sh did not print its ready banner (wait status $result)"
		row PASS "stack ready" "dev-broker.sh created $database and printed its banner"
		judge "prepared LOGIN separation" "private M/S capabilities authenticate as distinct LOGINs; serving has a live S backend" snapshot_roles "$dir"
		judge "migrate before serving" "the selected broker's migrate reported every migration applied before the broker's first record" \
			migrated_before "$dir/migrate.log" "$dir/broker.log"
		judge "health" "GET /healthz at the broker answered 200" health_ok "$(banner_value "$log" AGENT_SECRETS_URL)"
		judge "enrolment, grant and release" "a pod of the registered service enrolled and was granted and released DEMO_SERVICE_TOKEN" \
			dev_broker_release "$log"
	else
		[ "$result" != 0 ] || row FAIL "no stack" "dev-broker.sh printed its ready banner"
		await_exit "$GROUP_PID" 300
		judge "launcher refused" "dev-broker.sh exited $EXIT_STATUS without a ready banner" refused_exit
		if [ "$CONTROL" = omit-migrate ]; then
			judge "no migrate ran" "no migrate log in the run's work directory" test ! -e "$dir/migrate.log"
			judge "refused before listening" "the broker's fatal line names '$MISSING_FIRST' and it never listened" refused_missing_first "$dir/broker.log"
		else
			judge "real migrate refused" "the selected broker's migrate refused the planted version 1 identity" planted_refusal_in "$dir/migrate.log"
			judge "no serving process" "dev-broker.sh said no broker started and no broker wrote a record" \
				said_and_nothing_served "$log" "dev-broker: migration failed; no broker started" "$dir/broker.log"
		fi
	fi
	judge "cleanup" "every process of the launcher's group stopped on SIGTERM" stop_group "$GROUP_PID"
	judge "database dropped" "the launcher dropped its database ${database:-(none read)}" databases_gone "$database"
	if [ "$CONTROL" = none ]; then
		judge "LOGIN and file cleanup" "this invocation's M/S LOGINs and private capability directory are gone" roles_gone "$dir"
	fi
}

# --- dev-airlock -----------------------------------------------------------------------------------

STACK_START='^  if \[ "[$]BROKER_DATABASE_MIGRATED" != true \]; then$'

airlock_proxied_grant() { # <stack log>: S receives the stored demo value through the proxy
	with_banner "$1" airlock_proxied_grant_in "$WORK/airlock-op.log"
}
airlock_proxied_grant_in() { # <log>: run under the airlock banner's exports
	local header value
	agent-secrets AIRLOCK_DEMO_TOKEN -- sh -c 'printf "Authorization: Bearer %s" "$AIRLOCK_DEMO_TOKEN" | curl -fsS -H @- "$1/ok" >/dev/null' \
		child "$AIRLOCK_S_URL" >>"$1" 2>&1 || return 1
	header="$(curl -fsS "$AIRLOCK_S_RECORDS" | jq -r '.[-1].header.Authorization[0] // ""')"
	value="$(jq -r '.secrets[] | select(.name | endswith("airlock-demo-token")) | .value' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	[ -n "$value" ] && [ "$header" = "Bearer $value" ]
}

airlock_run() { # <launcher> [--one-broker]
	local launcher="$1" log="$WORK/dev-airlock$#.log" form="two replicas" want=2 result dir database base n api broker_log
	shift
	if [ "$#" != 0 ]; then form="one replica" want=1; fi
	DEV_BROKER_POSTGRES_URL="$DSN" DEV_BROKER_BROKER_BIN="$HEAD_BROKER" start_group "$log" bash "$launcher" "$@"
	await_line "$log" '^dev-airlock: ready\.$' 1800 "$GROUP_PID"
	result=$?
	dir="$(logged_value "$log" '^dev-airlock: workdir (.*)$')"
	database="$(logged_value "$log" '^dev-airlock: created isolated database ([a-z0-9_]+)$')"
	base="$(logged_value "$log" '^dev-broker: created isolated database ([a-z0-9_]+)$')"
	if [ "$CONTROL" = none ]; then
		[ "$result" = 0 ] || unjudged "stack ready ($form)" "dev-airlock.sh did not print its ready banner (wait status $result)"
		row PASS "stack ready ($form)" "dev-airlock.sh created $database beside dev-broker.sh's $base"
		judge "airlock LOGIN separation ($form)" "the airlock database has its own private M/S pair and a live S backend" snapshot_roles "$dir"
		judge "nested LOGIN separation ($form)" "the nested broker database has a separate private M/S pair and a live S backend" \
			snapshot_roles "$(banner_value "$log" DEV_BROKER_DIR)"
		judge "health ($form)" "GET /healthz at the API front answered 200" health_ok "$(banner_value "$log" AGENT_SECRETS_URL)"
		n=0
		while IFS= read -r api; do
			n=$((n + 1))
			broker_log="$(sed -n "s/^  broker $n:.*, pid [0-9]*, log \(.*\)\$/\1/p" "$log")"
			judge "replica $n migrate before serving ($form)" "the airlock database's migrate completed before replica $n's first record" \
				migrated_before "$dir/migrate.log" "$broker_log"
			judge "replica $n health ($form)" "GET /healthz at replica $n's own API address answered 200" health_ok "http://$api"
		done < <(sed -n 's/^  broker [0-9]*: *api \([^,]*\),.*/\1/p' "$log")
		judge "replica count ($form)" "the banner names $n replica(s)" test "$n" = "$want"
		judge "proxied grant ($form)" "the enrolled session's AIRLOCK_DEMO_TOKEN reached S through the proxy as the stored value" \
			airlock_proxied_grant "$log"
	else
		[ "$result" != 0 ] || row FAIL "no stack" "dev-airlock.sh printed its ready banner"
		await_exit "$GROUP_PID" 300
		judge "nested dev-broker migrated and served" "dev-broker.sh printed its own ready banner before the airlock database's migration" \
			grep -qE '^dev-broker: ready\.$' "$log"
		judge "launcher refused" "dev-airlock.sh exited $EXIT_STATUS without a ready banner" refused_exit
		if [ "$CONTROL" = omit-migrate ]; then
			judge "no migrate ran" "no airlock migrate log" test ! -e "$dir/migrate.log"
			judge "replica 1 refused before listening" "its fatal line names '$MISSING_FIRST' and it never listened" refused_missing_first "$dir/broker1.log"
			judge "no replica listened" "neither replica logged its listening line" none_listened "$dir/broker1.log" "$dir/broker2.log"
		else
			judge "real migrate refused" "the airlock database's migrate refused the planted version 1 identity" planted_refusal_in "$dir/migrate.log"
			judge "no serving process" "dev-airlock.sh said no airlock broker started and neither replica wrote a record" \
				said_and_nothing_served "$log" "dev-airlock: migration failed; no airlock broker started" "$dir/broker1.log" "$dir/broker2.log"
		fi
	fi
	judge "cleanup ($form)" "every process of the launcher's group stopped on SIGTERM" stop_group "$GROUP_PID"
	judge "databases dropped ($form)" "the launchers dropped ${database:-(none read)} and ${base:-(none read)}" databases_gone "$base" "$database"
	if [ "$CONTROL" = none ]; then
		judge "airlock LOGIN and file cleanup ($form)" "the airlock's unique LOGINs and capabilities are gone" roles_gone "$dir"
		judge "nested LOGIN and file cleanup ($form)" "the nested owner's unique LOGINs and capabilities are gone" \
			roles_gone "$(banner_value "$log" DEV_BROKER_DIR)"
	fi
}

run_dev_airlock() {
	local launcher="$SOURCE_ROOT/packages/envoy/scripts/dev-airlock.sh"
	if [ "$CONTROL" = none ]; then
		airlock_run "$launcher" --one-broker
		airlock_run "$launcher"
		return
	fi
	make_tree "$WORK/tree" packages/envoy || unjudged "scratch copy" "the source could not be copied"
	launcher="$WORK/tree/packages/envoy/scripts/dev-airlock.sh"
	edit_launcher "$launcher" "$STACK_START" '^  fi$' "$WORK_DIR_MIGRATE_MARKER" "$(plant_line '    ' 'pg_url_run "$POSTGRES_URL" psql')" || finish
	airlock_run "$launcher"
}

# --- dev-stack, callout and approve ----------------------------------------------------------------

DEV_STACK_MARKER='/broker" migrate\)'

stack_tree() { # sets STACK_SCRIPTS, the scripts directory the run starts from
	STACK_SCRIPTS="$SOURCE_ROOT/packages/envoy/scripts"
	[ "$CONTROL" != none ] || return 0
	make_tree "$WORK/tree" packages/envoy || unjudged "scratch copy" "the source could not be copied"
	STACK_SCRIPTS="$WORK/tree/packages/envoy/scripts"
	edit_launcher "$STACK_SCRIPTS/dev-stack.sh" "$STACK_START" '^  fi$' "$DEV_STACK_MARKER" \
		"$(plant_line '    ' 'pg_url_run "$BROKER_DATABASE_URL" psql')" || finish
}

# stack_refused judges one control's dev-stack.sh run from its work directory, and from the stack's
# own output when the caller has it.
stack_refused() { # <dev-stack work directory> <stack output or ""> <serving log...>
	local dir="$1" log="$2"
	shift 2
	if [ -n "$log" ]; then
		judge "no stack" "dev-stack.sh printed no ready banner" not_logged "$log" '^dev-stack: ready\.'
	fi
	if [ "$CONTROL" = omit-migrate ]; then
		judge "no migrate ran" "no broker migrate log in the run's logs" test ! -e "$dir/logs/broker-migrate.log"
		judge "refused before listening" "the first replica's fatal line names '$MISSING_FIRST' and it never listened" refused_missing_first "$dir/logs/broker.log"
		judge "no second replica" "no second replica wrote a record" no_serving_process "$dir/logs/broker-2.log"
	else
		judge "real migrate refused" "the stack's migrate refused the planted version 1 identity" planted_refusal_in "$dir/logs/broker-migrate.log"
		if [ -n "$log" ]; then
			judge "no serving process" "dev-stack.sh said no broker started and no replica wrote a record" \
				said_and_nothing_served "$log" "dev-stack: migration failed; no broker started" "$@"
		else
			judge "no serving process" "no replica wrote a record" no_serving_process "$@"
		fi
	fi
}

stack_dropped() { # <dev-stack work directory>: its two databases, named from its directory's suffix
	local suffix="${1##*.}"
	suffix="${suffix,,}"
	judge "databases dropped" "dev-stack.sh dropped dev_stack_broker_$suffix and dev_stack_dispatch_$suffix" \
		databases_gone "dev_stack_broker_$suffix" "dev_stack_dispatch_$suffix"
}

dev_stack_trade() { # <stack log>: the exchange pod's token trade, introspected as the caller "dispatch"
	local log="$1" box="$WORK/trade-box" session
	session="$(sed -n 's/^EXCHANGE_SESSION="\(.*\)"$/\1/p' "$STACK_SCRIPTS/dev-stack.sh" | head -n1)"
	mkdir -p "$box/signins" || return 1
	env -i PATH="$PATH" HOME="$box" AGENT_SECRETS_URL="$(banner_value "$log" AGENT_SECRETS_URL)" \
		AGENT_SECRETS_KEY_DIR= AGENT_SECRETS_SIGNIN_DIR="$box/signins" AGENT_SECRETS_HELPER_SOCK= \
		AGENT_SECRETS_MACHINE_IDENTITY=kubernetes AGENT_SECRETS_MACHINE_TOKEN_FILE="$(banner_value "$log" DEV_STACK_EXCHANGE_TOKEN_FILE)" \
		AGENT_SECRETS_SESSION="$session" AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$(banner_value "$log" AGENT_SECRETS_ACCOUNT_TOKEN_FILE)" \
		bun "$SOURCE_ROOT/packages/cipher-client/scripts/print-trade.ts" >"$WORK/trade.json" 2>>"$WORK/trade.err" &&
		jq -e '.active == true' "$WORK/trade.json" >/dev/null
}
run_callout_check() { # <stack log>: callout-check.sh against the running stack, as its header runs it
	with_banner "$1" bash "$STACK_SCRIPTS/callout-check.sh" >"$WORK/callout-check.log" 2>&1
}

run_dev_stack() { # [--callout]
	local log="$WORK/dev-stack.log" result dir n stack_bin="$WORK/stack-bin"
	command -v python3 >/dev/null 2>&1 || unjudged "prerequisites" "dev-stack.sh needs python3 for its held ports"
	if [ "$CONTROL" = none ] && [ "$#" = 0 ]; then
		command -v bun >/dev/null 2>&1 || unjudged "prerequisites" "the representative trade (print-trade.ts) needs bun"
	fi
	stack_tree
	stack_binaries "$stack_bin"
	LEGION_TEST_PG_DSN="$DSN" start_group "$log" bash "$STACK_SCRIPTS/dev-stack.sh" --binaries "$stack_bin" "$@"
	await_line "$log" '^dev-stack: ready\.$' 900 "$GROUP_PID"
	result=$?
	dir="$(logged_value "$log" '^dev-stack: workdir (.*)$')"
	if [ "$CONTROL" = none ]; then
		[ "$result" = 0 ] || unjudged "stack ready" "dev-stack.sh $* did not print its ready banner (wait status $result)"
		row PASS "stack ready" "dev-stack.sh $* printed its banner"
		judge "prepared LOGIN separation" "the broker database has private M/S capabilities and a live S backend" snapshot_roles "$dir"
		judge "migrate before serving" "the stack's migrate completed before the first replica's first record" \
			migrated_before "$dir/logs/broker-migrate.log" "$dir/logs/broker.log"
		judge "broker health" "GET /healthz at the broker answered 200" health_ok "$(banner_value "$log" AGENT_SECRETS_URL)"
		judge "dispatch health" "GET /healthz at Dispatch answered 200" health_ok "$(banner_value "$log" DISPATCH_URL)"
		if [ "$#" = 0 ]; then
			judge "token trade" "the exchange pod's trade at the broker was introspected active" dev_stack_trade "$log"
		else
			judge "second replica migrate before serving" "the stack's migrate completed before the second replica's first record" \
				migrated_before "$dir/logs/broker-migrate.log" "$dir/logs/broker-2.log"
			n="$(sed -n 's/^  export DEV_STACK_BROKER_PIDS="\(.*\)"$/\1/p' "$log" | wc -w)"
			judge "replica count" "the banner names $n serving replicas" test "$n" = 2
			judge "callout-check" "callout-check.sh's every assertion passed on this stack, its replica-loss row included" run_callout_check "$log"
		fi
	else
		[ "$result" != 0 ] || row FAIL "no stack" "dev-stack.sh printed its ready banner"
		await_exit "$GROUP_PID" 300
		judge "launcher refused" "dev-stack.sh exited $EXIT_STATUS" refused_exit
		stack_refused "$dir" "$log" "$dir/logs/broker.log" "$dir/logs/broker-2.log"
	fi
	judge "cleanup" "every process of the launcher's group stopped on SIGTERM" stop_group "$GROUP_PID"
	stack_dropped "$dir"
	if [ "$CONTROL" = none ]; then
		judge "LOGIN and file cleanup" "the broker's M/S LOGINs and private capability directory are gone" roles_gone "$dir"
	fi
}

run_approve() {
	local log="$WORK/approve.log" tmp="$WORK/approve-tmp" dir stacks=0 tool
	for tool in bun openssl patch python3; do
		command -v "$tool" >/dev/null 2>&1 || unjudged "prerequisites" "approve-check.sh needs $tool"
	done
	stack_tree
	mkdir -p "$tmp" || return 1
	TMPDIR="$tmp" LEGION_TEST_PG_DSN="$DSN" start_group "$log" bash "$STACK_SCRIPTS/approve-check.sh"
	roles_watch "$tmp" "$GROUP_PID" &
	WATCH_PID=$!
	await_exit "$GROUP_PID" 5400
	[ "$EXIT_STATUS" != 124 ] || kill -TERM "$WATCH_PID" 2>/dev/null || true
	wait "$WATCH_PID" 2>/dev/null || true
	WATCH_PID=""
	if [ "$CONTROL" = none ]; then
		judge "approval flow" "approve-check.sh exited $EXIT_STATUS: every step, the planted-token control included" test "$EXIT_STATUS" = 0
		for dir in "$tmp"/dev-stack.*; do
			[ -d "$dir" ] || continue
			stacks=$((stacks + 1))
			judge "stack $stacks migrate before serving" "dev-stack.sh's migrate in ${dir##*/} completed before its broker's first record" \
				migrated_before "$dir/logs/broker-migrate.log" "$dir/logs/broker.log"
			stack_dropped "$dir"
			judge "stack $stacks LOGIN and file cleanup" "the observed M/S pair of ${dir##*/} and its capability directory are gone" roles_gone "$dir"
		done
		judge "stacks" "approve-check.sh started $stacks dev-stack.sh run(s) through start_stack" test "$stacks" -ge 4
	else
		judge "check refused" "approve-check.sh exited $EXIT_STATUS without passing" refused_exit
		dir="$(find "$tmp" -maxdepth 1 -name 'dev-stack.*' -type d | head -n1)"
		[ -n "$dir" ] || unjudged "first stack" "approve-check.sh started no dev-stack.sh run"
		stack_refused "$dir" "" "$dir/logs/broker.log" "$dir/logs/broker-2.log"
		stack_dropped "$dir"
	fi
	judge "cleanup" "every process of the check's group ended" group_ended "$GROUP_PID"
}

# --- dispatch-e2e ----------------------------------------------------------------------------------

RUN_BROKER_MIGRATE='^  BROKER_DATABASE_URL="[$]migration_database_url" "[$]work/broker" migrate &$'

run_dispatch_e2e() {
	local name database tree out issuer_log="$WORK/issuer.log" broker_log="$WORK/run-broker.log" issuer_port issuer_pid tmp="$WORK/dispatch-tmp" pid status dir owners=0
	command -v bun >/dev/null 2>&1 || unjudged "prerequisites" "the Dispatch browser suite needs bun"
	name="$(random_name)"
	database="${name}_broker"
	create_driver_database "$name" || unjudged "dispatch database" "could not create this run's Dispatch database"
	DRIVER_DATABASES+=("$database")
	if [ "$CONTROL" = none ]; then
		mkdir -p "$tmp" || return 1
		TMPDIR="$tmp" DATABASE_URL="$(database_url "$name")" start_group "$WORK/dispatch-e2e.log" \
			bash -c 'cd "$1" && exec bun run e2e -- --project=chromium --workers=1 e2e/broker-approval.e2e.ts' _ "$SOURCE_ROOT/packages/dispatch"
		pid=$GROUP_PID
		roles_watch "$tmp" "$pid" &
		WATCH_PID=$!
		status=0
		wait "$pid" || status=$?
		wait "$WATCH_PID" 2>/dev/null || true
		WATCH_PID=""
		judge "real approval operation" "e2e/broker-approval.e2e.ts passed against run-broker.sh's real broker" test "$status" = 0
		for dir in "$WORK"/roles-dispatch-e2e-cipher-roles.*; do
			[ -f "$dir" ] || continue
			owners=$((owners + 1))
			judge "owner $owners LOGIN and file cleanup" "the observed M/S pair and per-invocation capability directory are gone" roles_gone "$tmp/${dir##*/roles-}"
		done
		judge "observed broker owners" "observed $owners prepared owner(s) while the browser suite served" test "$owners" -gt 0
		judge "explicit migration recorded" "the broker database run-broker.sh recreated records all $EMBEDDED_COUNT embedded versions with identities, which serving never writes" \
			test "$(versions_recorded "$database" 2>/dev/null)" = "$EMBEDDED_COUNT"
		return
	fi
	tree="$WORK/tree"
	make_tree "$tree" packages/dispatch/e2e packages/envoy/scripts/lib \
		packages/envoy/scripts/bootstrap-cipher-roles-fixture.sh \
		packages/envoy/internal/cipher/store/roles_generate.py \
		packages/envoy/internal/cipher/store/roles_policy.json \
		packages/envoy/internal/cipher/store/roles_objects.sql \
		packages/envoy/internal/cipher/store/roles_catalog.sql \
		packages/envoy/internal/cipher/store/roles_migration.sql \
		packages/envoy/internal/cipher/store/migrations || unjudged "scratch copy" "the source could not be copied"
	out="$tree/packages/envoy/out/dispatch-e2e-broker"
	build_tools "$out" dev-oidc-issuer=./cmd/dev-oidc-issuer requestseed=./internal/cipher/ciphertest/requestseed ||
		unjudged "harness binaries" "go build of dev-oidc-issuer and requestseed failed"
	cp "$HEAD_BROKER" "$out/broker" || unjudged "harness binaries" "the tested broker could not be copied into the harness directory"
	edit_launcher "$tree/packages/dispatch/e2e/run-broker.sh" "$RUN_BROKER_MIGRATE" '^  # End broker migration$' "$RUN_BROKER_MIGRATE" \
		"$(plant_line '  ' 'pg_url_run "$broker_database_url" psql_without_hostaddr')" before || finish
	DATABASE_URL="$(database_url "$name")" DISPATCH_E2E_BROKER_BIN_DIR="$out" start_group "$issuer_log" bash "$tree/packages/dispatch/e2e/run-broker.sh" issuer
	issuer_pid="$GROUP_PID"
	await_line "$issuer_log" 'issuer listening url=http://127\.0\.0\.1:[0-9]+' 120 "$issuer_pid" || unjudged "issuer" "run-broker.sh issuer reported no URL"
	issuer_port="$(logged_value "$issuer_log" '.*issuer listening url=http://127\.0\.0\.1:([0-9]+).*')"
	DATABASE_URL="$(database_url "$name")" DISPATCH_E2E_BROKER_BIN_DIR="$out" DEV_OIDC_ISSUER_PORT="$issuer_port" \
		start_group "$broker_log" bash "$tree/packages/dispatch/e2e/run-broker.sh" broker
	await_exit "$GROUP_PID" 300
	judge "launcher refused" "run-broker.sh broker exited $EXIT_STATUS" refused_exit
	if [ "$CONTROL" = omit-migrate ]; then
		judge "refused before listening" "the exec'd broker's fatal line names '$MISSING_FIRST' and it never listened" refused_missing_first "$broker_log"
	else
		judge "real migrate refused" "the prebuilt broker's migrate refused the planted version 1 identity" planted_refusal_in "$broker_log"
		judge "no serving process" "run-broker.sh never exec'd the serving broker" no_serving_process "$broker_log"
	fi
	judge "broker half ended" "run-broker.sh broker's group ended" group_ended "$GROUP_PID"
	judge "cleanup" "the issuer half stopped on SIGTERM" stop_group "$issuer_pid"
}

# --- ci-results ------------------------------------------------------------------------------------

CI_RESULTS_START='^    migration = spawnLogged\($'
CI_RESULTS_MARKER='"cipherd"\), "migrate"\]'
CI_RESULTS_TEST="a CI job's pass is stored at the commit it tested, under the job its check run names"

# ci_results_watch keeps a copy of the stack's migrate and broker logs, with their times, while the
# suite runs: the suite removes its stack directory when it ends.
ci_results_watch() { # <tmp> <copy> <pid>
	local file dir
	mkdir -p "$2" || return 1
	while kill -0 "$3" 2>/dev/null; do
		for file in "$1"/ci-results-stack-*/migrate.log "$1"/ci-results-stack-*/broker*.log; do
			[ ! -f "$file" ] || cp -pu "$file" "$2/" 2>/dev/null
			dir="${file%/*}"
			if [ "$CONTROL" = none ] && [ ! -f "$WORK/roles-${dir##*/}" ] && [[ "${file##*/}" == broker*.log ]] && log_has_record "$file" "broker listening"; then
				snapshot_roles "$dir" >/dev/null 2>&1 || true
			fi
		done
		sleep 0.2
	done
}

run_ci_results() {
	local root="$SOURCE_ROOT" tmp="$WORK/ci-results-tmp" copy="$WORK/ci-results-logs" pid status n log databases
	command -v bun >/dev/null 2>&1 || unjudged "prerequisites" "the CI results suite needs bun"
	if [ "$CONTROL" != none ]; then
		make_tree "$WORK/tree" packages/envoy-client || unjudged "scratch copy" "the source could not be copied"
		root="$WORK/tree"
		edit_launcher "$root/packages/envoy-client/test/ci-results-stack.ts" "$CI_RESULTS_START" '^    }$' "$CI_RESULTS_MARKER" \
			"    { const plant = new SQL(databaseUrl.toString()); await plant.unsafe(\"$PLANT_SQL\"); await plant.close(); }" before || finish
	fi
	databases="$(ci_results_databases)" || unjudged "database" "could not list the server's CI results databases"
	mkdir -p "$tmp" "$copy" || return 1
	TMPDIR="$tmp" LEGION_E2E_DISPATCH_STACK=1 DISPATCH_TEST_DATABASE_URL="$DSN" \
		start_group "$WORK/ci-results.log" bash -c 'cd "$1" && exec bun test src/__tests__/ci-results.live.test.ts -t "$2"' _ "$root/packages/envoy-client" "$CI_RESULTS_TEST"
	pid=$GROUP_PID
	ci_results_watch "$tmp" "$copy" "$pid" &
	WATCH_PID=$!
	wait "$pid"
	status=$?
	wait "$WATCH_PID" 2>/dev/null || true
	WATCH_PID=""
	stop_group "$pid" >/dev/null 2>&1 || true
	if [ "$CONTROL" = none ]; then
		judge "stored CI result" "the named live row passed: every replica served and the result was stored through the proxy" test "$status" = 0
		n=0
		for log in "$copy"/broker*.log; do
			[ -f "$log" ] || continue
			n=$((n + 1))
			judge "${log##*/} migrate before serving" "the stack's one migrate completed before ${log##*/}'s first record" \
				migrated_before "$copy/migrate.log" "$log"
		done
		judge "replicas" "$n serving replica log(s), BROKER_COUNT is 2" test "$n" = 2
	else
		judge "stack refused" "the named live row failed (bun exited $status)" test "$status" != 0
		if [ "$CONTROL" = omit-migrate ]; then
			judge "no migrate ran" "no migrate log was written" test ! -e "$copy/migrate.log"
			judge "refused before listening" "broker1's fatal line names '$MISSING_FIRST' and it never listened" refused_missing_first "$copy/broker1.log"
		else
			judge "real migrate refused" "the stack's migrate refused the planted version 1 identity" planted_refusal_in "$copy/migrate.log"
			judge "no serving process" "none of the BROKER_COUNT spawns wrote a record" no_spawn_served "$copy"
		fi
	fi
	judge "database dropped" "no CI results broker database outlived the suite" test "$(ci_results_databases)" = "$databases"
	if [ "$CONTROL" = none ]; then
		local state observed=0
		for state in "$WORK"/roles-ci-results-stack-*; do
			[ -f "$state" ] || continue
			observed=$((observed + 1))
			judge "owner $observed LOGIN and file cleanup" "the observed CI results M/S pair and private capability directory are gone" \
				roles_gone "$tmp/${state##*/roles-}"
		done
		judge "observed broker owners" "observed $observed prepared CI results owner(s)" test "$observed" -gt 0
	fi
}

# --- fleet, solo and restricted-member -------------------------------------------------------------

go_test_action() { jq -se --arg t "$2" --arg a "$3" 'any(.[]; .Test == $t and .Action == $a)' "$1" >/dev/null 2>&1; } # <events> <test> <action>
go_passed() { # <events> <test...>
	local events="$1" name
	shift
	[ "$GO_STATUS" = 0 ] || return 1
	for name in "$@"; do go_test_action "$events" "$name" pass || return 1; done
}
output_has() { # <text...>
	local text
	for text in "$@"; do grep -qF -- "$text" <<<"$GO_OUTPUT" || return 1; done
}
go_refused_missing() { output_has "the broker exited without ever logging" "$MISSING_FIRST"; }
go_migrate_refused() { # <fixture's migrate-failure text>
	output_has "$1" "migrations refused" "$PLANTED_NAME" && ! grep -qF "the broker exited without ever logging" <<<"$GO_OUTPUT"
}

# go_plant_file writes the scratch fixture helper that plants the incompatible row through pgx.
go_plant_file() { # <file> <build tag or "">
	{
		[ -z "$2" ] || printf '//go:build %s\n\n' "$2"
		printf '%s\n' "package main" "" 'import ("context"; "testing"; "github.com/jackc/pgx/v5")' "" \
			'// freshBrokerCheckPlant is fresh-broker-check.sh scratch code: it plants an incompatible' \
			'// recorded identity of version 1 in the fixture database before its explicit migrate.' \
			'func freshBrokerCheckPlant(t *testing.T, databaseURL string) {' \
			'	conn, err := pgx.Connect(context.Background(), databaseURL)' \
			'	if err != nil { t.Fatal("fresh-broker-check: connect to plant the incompatible version row") }' \
			'	defer conn.Close(context.Background())' \
			"	if _, err := conn.Exec(context.Background(), \`$PLANT_SQL\`); err != nil { t.Fatalf(\"fresh-broker-check: plant: %v\", err) }" \
			'}'
	} >"$1"
}

# go_launcher <file> <migrate block ERE> <plant call> <tags> <-run pattern> <tests that pass> <test that fails> <failure text>
go_launcher() {
	local file="$1" start="$2" plant="$3" tags="$4" run="$5" passing="$6" failing="$7" text="$8"
	local module="$SOURCE_ROOT/packages/envoy" events="$WORK/go-test.jsonl" args
	args=(test -json -count=1 -timeout 45m -run "$run")
	[ -z "$tags" ] || args+=(-tags "$tags")
	if [ "$CONTROL" != none ]; then
		make_tree "$WORK/tree" packages/envoy || unjudged "scratch copy" "the source could not be copied"
		module="$WORK/tree/packages/envoy"
		edit_launcher "$module/cmd/cipherd/$file" "$start" '^	}$' "$start" "$plant" before || finish
		[ "$CONTROL" != fail-migrate ] || go_plant_file "$module/cmd/cipherd/fresh_broker_check_plant_test.go" "$tags" || return 1
	fi
	(cd "$module" && BROKER_TEST_DATABASE_URL="$DSN" GOWORK=off env -u AUDIT_BINARIES go "${args[@]}" ./cmd/cipherd) >"$events" 2>"$WORK/go-test.err"
	GO_STATUS=$?
	GO_OUTPUT="$(jq -r 'select(.Output != null) | .Output' "$events" 2>/dev/null)"
	if [ "$CONTROL" = none ]; then
		# shellcheck disable=SC2086 # passing is a list of test names
		judge "named tests" "$run passed: each serving process followed the explicit migrate and listened, which head allows only on a schema recording every embedded version" \
			go_passed "$events" $passing
	else
		judge "named test failed" "$failing failed (go test exited $GO_STATUS)" go_test_action "$events" "$failing" fail
		if [ "$CONTROL" = omit-migrate ]; then
			judge "refused before listening" "the broker exited without listening and its fatal line names '$MISSING_FIRST'" go_refused_missing
		else
			judge "real migrate refused, nothing served" "the fixture stopped at '$text' with the real refusal of the planted identity" go_migrate_refused "$text"
		fi
	fi
}

run_fleet() {
	local run='^TestABrokerFleetDerivesItsRereadRate$' passing=TestABrokerFleetDerivesItsRereadRate
	if [ "$CONTROL" = none ]; then
		run='^(TestTwoBrokers|TestABrokerFleetDerivesItsRereadRate)$' passing="TestTwoBrokers TestABrokerFleetDerivesItsRereadRate"
	fi
	go_launcher multiprocess_test.go '^	if out, err := migrationCommand\(t, binary, storetest\.MigrationURL\(t, fleet\.DatabaseURL\), migrateCommand\)' \
		'	freshBrokerCheckPlant(t, storetest.AdminURL(t, fleet.DatabaseURL))' multiprocess "$run" "$passing" TestABrokerFleetDerivesItsRereadRate \
		"explicit migrate before the fleet serves"
}

run_solo() {
	local subtest=TestTwoBrokers/6_ADrainingProcessFailsReadinessAndServesOn
	go_launcher multiprocess_test.go '^	if out, err := migrationCommand\(t, binary, fixture\.MigrationURL, migrateCommand\)' \
		'	freshBrokerCheckPlant(t, fixture.AdminURL)' multiprocess '^TestTwoBrokers$/^6_ADrainingProcessFailsReadinessAndServesOn$' \
		"$subtest" "$subtest" "explicit migrate before the solo broker serves"
}

run_restricted_member() {
	go_launcher restricted_member_test.go '^	if out, err := migrationCommand\(t, buildBroker\(t\), fixture\.MigrationURL, migrateCommand\)' \
		'	freshBrokerCheckPlant(t, fixture.AdminURL)' "" '^TestARestrictedMembersMachineLoginEnrollsNothing$' \
		TestARestrictedMembersMachineLoginEnrollsNothing TestARestrictedMembersMachineLoginEnrollsNothing \
		"explicit migrate before either serving process"
}

# --- media -----------------------------------------------------------------------------------------

RIG_START='^note "migrating the broker database"$'
RIG_MARKER='/bin/broker" migrate\)'

media_prerequisites() {
	local tool browsers
	for tool in go bun python3 psql curl openssl sudo unshare setpriv; do
		command -v "$tool" >/dev/null 2>&1 || unjudged "prerequisites" "the media rig needs $tool on PATH; run this row on the authorized grade route"
	done
	sudo -n true 2>/dev/null || unjudged "prerequisites" "the media rig's helper needs passwordless sudo"
	browsers="${PLAYWRIGHT_BROWSERS_PATH:-$HOME/.cache/ms-playwright}"
	compgen -G "$browsers/chromium*" >/dev/null || unjudged "prerequisites" "Playwright's Chromium is not installed under $browsers"
	[[ "$DSN_SERVER" =~ (@|//)(localhost|127\.[0-9.]+|\[::1\])(:[0-9]+)?$ ]] ||
		unjudged "prerequisites" "the media rig takes a database on this machine (a loopback host)"
	row PASS "prerequisites" "sudo -n, unshare, setpriv, Chromium and a loopback database are present"
}

run_media() {
	local tree="$WORK/tree" tmp="$WORK/media-tmp" name dir suffix log="$WORK/media.log"
	media_prerequisites
	make_tree "$tree" docs/site/media/broker docs/site/public/media packages/envoy packages/dispatch ||
		unjudged "scratch copy" "the source could not be copied"
	if [ "$CONTROL" != none ]; then
		edit_launcher "$tree/docs/site/media/broker/rig.sh" "$RIG_START" '^fi$' "$RIG_MARKER" \
			"$(plant_line '' 'pg_url_run "$broker_database_url" psql')" || finish
	fi
	name="$(random_name)"
	create_driver_database "$name" || unjudged "dispatch database" "could not create this run's Dispatch database"
	mkdir -p "$tmp" || return 1
	if [ "$CONTROL" = none ]; then
		TMPDIR="$tmp" DATABASE_URL="$(database_url "$name")" start_group "$log" bash "$tree/docs/site/media/broker/screenshots.sh"
	else
		TMPDIR="$tmp" DATABASE_URL="$(database_url "$name")" start_group "$log" bash "$tree/docs/site/media/broker/rig.sh" -- true
	fi
	if [ "$CONTROL" = none ]; then
		await_line "$log" '^rig: ready\.$' 3600 "$GROUP_PID" || true
		dir="$(find "$tmp" -maxdepth 1 -name 'legion-docs-broker.*' -type d | head -n1)"
		judge "prepared LOGIN separation" "the media broker has private M/S capabilities and a live S backend" snapshot_roles "$dir"
	fi
	await_exit "$GROUP_PID" 3600
	dir="$(find "$tmp" -maxdepth 1 -name 'legion-docs-broker.*' -type d | head -n1)"
	[ -n "$dir" ] || unjudged "rig" "the rig made no work directory (exit $EXIT_STATUS)"
	if [ "$CONTROL" = none ]; then
		judge "login, approval and release" "screenshots.sh's flow passed (exit $EXIT_STATUS)" test "$EXIT_STATUS" = 0
		judge "migrate before serving" "the rig's migrate completed before the broker's first record" migrated_before "$dir/logs/migrate.log" "$dir/logs/broker.log"
	else
		judge "rig refused" "rig.sh exited $EXIT_STATUS" refused_exit
		if [ "$CONTROL" = omit-migrate ]; then
			judge "refused before listening" "the broker's fatal line names '$MISSING_FIRST' and it never listened" refused_missing_first "$dir/logs/broker.log"
		else
			judge "real migrate refused" "the rig's migrate refused the planted version 1 identity" planted_refusal_in "$dir/logs/migrate.log"
			judge "no serving process" "rig.sh said no broker started and no broker wrote a record" \
				said_and_nothing_served "$log" "broker migration failed; no broker started" "$dir/logs/broker.log"
		fi
	fi
	judge "cleanup" "every process of the rig's group ended" group_ended "$GROUP_PID"
	suffix="${dir##*.}"
	judge "database dropped" "the rig dropped docs_broker_${suffix,,}" databases_gone "docs_broker_${suffix,,}"
	if [ "$CONTROL" = none ]; then
		judge "LOGIN and file cleanup" "the media broker's M/S LOGINs and capability directory are gone" roles_gone "$dir"
	fi
}

# --- main ------------------------------------------------------------------------------------------

admin_sql 'select 1' >/dev/null 2>&1 || unjudged "database" "the PostgreSQL server the DSN names did not answer"
build_head
case "$LAUNCHER" in
dev-broker) run_dev_broker ;;
dev-airlock) run_dev_airlock ;;
dev-stack) run_dev_stack ;;
callout) run_dev_stack --callout ;;
dispatch-e2e) run_dispatch_e2e ;;
ci-results) run_ci_results ;;
fleet) run_fleet ;;
solo) run_solo ;;
restricted-member) run_restricted_member ;;
media) run_media ;;
approve) run_approve ;;
esac
finish
