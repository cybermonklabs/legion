#!/usr/bin/env bash
# server-identity_test.sh: server-identity.sh on the PostgreSQL server of DISPATCH_TEST_DATABASE_URL, as the role of that URL,
# and as roles that may not read all that it reads. A list that the script may not read gives no answer, never a digest of
# fewer rows: a digest of fewer rows can stay the same while the server changes, and a unit is then kept wrongly.
# It makes two roles and a database on the server, and drops them at its end. Run it from packages/envoy:
#   bash internal/testpg/server-identity_test.sh
set -uo pipefail
url=${DISPATCH_TEST_DATABASE_URL:?DISPATCH_TEST_DATABASE_URL is not given}
here=$(cd "$(dirname "$0")" && pwd)
export PGAPPNAME=server-identity-test PGCONNECT_TIMEOUT=5
q() { psql -XAtq -v ON_ERROR_STOP=1 "$url" -c "$1" </dev/null; }
tmp=$(mktemp -d)
n=$$ password=made-up-password-$$
plain=server_identity_test_plain_$n reader=server_identity_test_reader_$n locked=identity_test_locked_$n
# shellcheck disable=SC2329 # the trap below runs it
cleanup() {
	q "drop database if exists $locked" >/dev/null 2>&1
	q "drop role if exists $plain" >/dev/null 2>&1
	q "drop role if exists $reader" >/dev/null 2>&1
	rm -rf "$tmp"
}
trap cleanup EXIT
failed=0
fail() {
	echo "FAIL: $*"
	failed=1
}
pass() { echo "PASS: $*"; }

# The URL of the same server and database for another role.
as() {
	python3 -I -c 'import sys, urllib.parse as u
p = u.urlsplit(sys.argv[1])
host = p.netloc.rsplit(chr(64), 1)[-1]
print(u.urlunsplit(p._replace(netloc=sys.argv[2] + ":" + sys.argv[3] + chr(64) + host)))' "$url" "$1" "$password"
}

# run NAME URL: runs the script for that URL; its output is in $tmp/NAME.out and .err, and its exit code is printed.
run() {
	DISPATCH_TEST_DATABASE_URL=$2 bash "$here/server-identity.sh" >"$tmp/$1.out" 2>"$tmp/$1.err"
	echo $?
}

# Whether the output has each line that the script prints for a server, and a line for each database.
whole() {
	local kind
	for kind in version started settings roles members 'role settings' extensions tablespaces databases 'database postgres'; do
		grep -q "^$kind " "$tmp/$1.out" || return 1
	done
}

echo "server: $(q 'show server_version')"

# 1. The control: the role of the URL may read all.
code=$(run own "$url")
if [ "$code" = 0 ] && whole own; then pass "the role of the URL gets an answer with each line"; else
	fail "the role of the URL: exit $code"
	sed 's/^/    /' "$tmp/own.out" "$tmp/own.err"
fi

# 2. A role that may log in and nothing more sees fewer settings, and no error says so.
q "create role $plain login password '$password'" >/dev/null || exit 2
code=$(run plain "$(as "$plain")")
if [ "$code" != 0 ] && ! grep -q '^settings ' "$tmp/plain.out" && grep -q pg_read_all_settings "$tmp/plain.err"; then
	pass "a role that may not read all settings gets no answer, and the error names pg_read_all_settings"
else
	fail "a role that may not read all settings: exit $code"
	sed 's/^/    /' "$tmp/plain.out" "$tmp/plain.err"
fi

# 3. A role that may read all settings and all data, and then a database that it may not connect to.
q "create role $reader login password '$password' in role pg_read_all_settings, pg_read_all_data" >/dev/null || exit 2
code=$(run reader "$(as "$reader")")
if [ "$code" = 0 ] && whole reader; then pass "the control: a role with pg_read_all_settings and pg_read_all_data gets an answer"; else
	fail "the control: a role with pg_read_all_settings and pg_read_all_data: exit $code"
	sed 's/^/    /' "$tmp/reader.out" "$tmp/reader.err"
fi
q "create database $locked" >/dev/null && q "revoke connect on database $locked from public" >/dev/null || exit 2
code=$(run locked "$(as "$reader")")
if [ "$code" != 0 ] && ! grep -q "^database $locked " "$tmp/locked.out"; then
	pass "a database that the role may not connect to gives no answer"
else
	fail "a database that the role may not connect to: exit $code"
	sed 's/^/    /' "$tmp/locked.out" "$tmp/locked.err"
fi

# What the script printed is no password, whatever happened.
if grep -rq -- "$password" "$tmp"; then fail "the password stands in what the script printed"; else pass "no password in what the script printed"; fi
exit $failed
