#!/usr/bin/env bash
# server-identity.sh: what a test can find on the PostgreSQL server of DISPATCH_TEST_DATABASE_URL that it did not make itself.
# The incremental engine runs it for --answers (answers.json beside it; tools/incremental/engine/README.md) before the first
# test and after the last. A record of a test that talked with the server holds only while this says the same. Each line is a
# digest or a number, never the text: a role or a setting can hold what belongs in no record.
#
# Not here, since it is another one each time and no result may rest on it: the server's clock, its counters (pg_stat_*), the
# next values of its sequences and object numbers, and the databases that a test makes for itself and drops again
# (dispatch_test_run_*, dispatch_template_run_*, broker_test_*, dispatch_textsearch_boot_*).
#
# The role of the URL needs rights to read all of that (README.md beside it). Where it lacks one, or a query fails, the script
# ends with an error and prints no digest for that list: a digest of fewer rows is no answer.
set -euo pipefail
shopt -s inherit_errexit
url=${DISPATCH_TEST_DATABASE_URL:?DISPATCH_TEST_DATABASE_URL is not given}
export PGAPPNAME=server-identity PGCONNECT_TIMEOUT=5
q() { psql -XAtq -v ON_ERROR_STOP=1 "$url" -c "$1" </dev/null; }
on() { sed -E "s#/[^/?]+(\?|\$)#/$1\1#" <<<"$url"; }
digest() { sha256sum | cut -c1-16; }
# The digest of what a query gives. Each is assigned before it is printed, so that a failed query ends the script: set -e
# does not see a command that fails inside the arguments of echo.
list() { q "$1" | digest; }
# pg_dump writes a random key in \restrict lines, and its own version in a comment.
content() { pg_dump "$1" </dev/null | grep -v -e '^-- Dumped' -e '^\\restrict' -e '^\\unrestrict' | digest; }

# pg_settings shows fewer rows to a role without pg_read_all_settings, and says nothing of it.
rights=$(q "select pg_has_role('pg_read_all_settings', 'usage') and pg_has_role('pg_read_all_data', 'usage')")
if [ "$rights" != t ]; then
	echo "server-identity.sh: the role of DISPATCH_TEST_DATABASE_URL needs pg_read_all_settings and pg_read_all_data, or to be a superuser" >&2
	exit 1
fi
number=$(q 'show server_version_num')
version=$(list 'select version()')
echo "version $number $version"
# A restart, and a reload of the settings, also where a setting was set and set back.
started=$(q 'select extract(epoch from pg_postmaster_start_time())')
read_at=$(q 'select extract(epoch from pg_conf_load_time())')
echo "started $started settings read $read_at"
settings=$(list "select name || '=' || setting from pg_settings where source not in ('default', 'override', 'session', 'client') order by 1")
echo "settings $settings"
roles=$(list "select concat_ws(' ', rolname, rolsuper, rolinherit, rolcreaterole, rolcreatedb, rolcanlogin, rolreplication, rolbypassrls, rolconnlimit, rolvaliduntil) from pg_roles order by 1")
echo "roles $roles"
members=$(list "select concat_ws(' ', r.rolname, g.rolname, m.admin_option) from pg_auth_members m join pg_roles r on r.oid = m.member join pg_roles g on g.oid = m.roleid order by 1")
echo "members $members"
role_settings=$(list "select concat_ws(' ', coalesce(d.datname, '*'), coalesce(r.rolname, '*'), array_to_string(s.setconfig, ',')) from pg_db_role_setting s left join pg_database d on d.oid = s.setdatabase left join pg_roles r on r.oid = s.setrole order by 1")
echo "role settings $role_settings"
extensions=$(list "select name || ' ' || coalesce(default_version, '') from pg_available_extensions order by 1")
echo "extensions $extensions"
tablespaces=$(list 'select spcname from pg_tablespace order by 1')
echo "tablespaces $tablespaces"
tests="datname like 'dispatch\_test\_run\_%' or datname like 'dispatch\_template\_run\_%' or datname like 'broker\_test\_%'
	or datname like 'dispatch\_textsearch\_boot\_%' or datname like 'server\_identity\_%'"
listed=$(q "select concat_ws(' ', datname, datallowconn, datistemplate, pg_encoding_to_char(encoding), datcollate, datctype)
	from pg_database where datname <> 'template0' and not ($tests) order by datname")
if [ -z "$listed" ]; then
	echo "server-identity.sh: the server lists no database" >&2
	exit 1
fi
mapfile -t databases <<<"$listed"
all=$(printf '%s\n' "${databases[@]}" | digest)
echo "databases ${#databases[@]} $all"
probe=server_identity_$$
trap 'q "drop database if exists $probe" >/dev/null 2>&1 || true' EXIT
for line in "${databases[@]}"; do
	read -r name allowed _ <<<"$line"
	if [ "$allowed" = t ]; then
		dump=$(content "$(on "$name")")
	else
		# A template that takes no connection is read through a copy of its files.
		q "create database $probe template \"$name\" strategy file_copy"
		dump=$(content "$(on "$probe")")
		q "drop database $probe"
	fi
	echo "database $name $dump"
done
