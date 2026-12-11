# shellcheck shell=bash
# The three readers a proof that writes a PostgreSQL server reads its caller's DSN with: which host
# libpq reads from that DSN, that host where Go's net/url reads it from the DSN too
# (require_loopback_url, for a proof that hands the DSN itself to net/url), and the connection
# string that gives the run its own database on that host. lib/loopback-dsn.py answers all three,
# and this file addresses it beside itself, so it needs nothing of its caller's. Two more helpers
# sit beside them: empty_public_schema empties the database a run was given, so that a server
# migrates it from nothing, and psql_env runs psql on the DSN a variable holds. lib/rig.sh sources
# this file, and other callers source it on their own, such as
# scripts/e2e/envoy-session-delivery.sh, which keeps an await_port_file and a keep_port of its own,
# written for its own pid map. scripts/e2e/docs/lib/loopback-dsn.md's lib/loopback-dsn.sh section
# says how each call site has this file.
# Sourced, never run.
#
# Every function here that holds a DSN or a connection string turns the shell's xtrace off for
# itself (`local -`), as lib/process-tree.sh's names_dir does for its environment read, so
# a run under `bash -x` traces no password from inside them. A caller's own line that passes a DSN
# still carries it into the trace. So a caller whose DSN is the value of NAME itself, `"$NAME"` at
# the call, passes NAME alone, to require_loopback_env, require_loopback_url_env,
# run_database_url_env or psql_env. A caller that keeps the DSN or a connection string in a
# variable of its own traces it wherever it expands that variable, unless the shell's xtrace is
# off there: envoy-session-delivery.sh and dispatch-session-settings.sh hand Dispatch the string
# run_database_url_env gave them from a subshell that turns xtrace off first.

# require_loopback_dsn VAR NAME DSN WHAT assigns VAR the host libpq reads from DSN, which is
# 127.0.0.1, localhost or ::1, and returns 0. For a DSN the guard refuses it assigns VAR the
# guard's own refusal line and returns 1, so each proof ends the run in its own words:
#
#   require_loopback_dsn db_host NAME "$dsn" "this run creates and drops a database there" ||
#     fail "$db_host"
#
# NAME is the environment variable the caller read DSN from, and it starts that line. WHAT is
# what the run does on that server, in a few words.
#
# Every proof that writes a server its caller's DSN names reads that DSN with this guard before it
# starts anything, because the server must be this machine's: directly, through
# require_loopback_env, or through require_loopback_url, require_loopback_url_env,
# run_database_url or run_database_url_env, which begin with this guard's own check. The
# lib/loopback-dsn.py section of scripts/e2e/docs/lib/loopback-dsn.md lists the call sites.
#
# libpq's own parser answers which host the DSN names, because libpq and a URL parser read
# different text as the host. libpq ends the user name at the first `@` and starts no query
# inside it, so it reads the host of `postgres://u@localhost:5432@10.1.2.3/db` as localhost,
# with the port `5432@10.1.2.3`, and the host of `postgres://evil.example?@localhost/db` as
# localhost as well. A WHATWG URL ends the user name at the last `@` and starts the query at the
# first `?`, so it reads the hosts 10.1.2.3 and evil.example, and a run that connects with its
# reading writes another machine. lib/loopback-dsn.py holds the answer, and its own section of
# scripts/e2e/docs/lib/loopback-dsn.md says what it reads and what it refuses.
#
# So the client the run connects with must be this one. A proof that reads the DSN with a second
# parser decides the host twice, and the host it connects to is the second answer. A connection
# through psql uses libpq. The connection string run_database_url below rebuilds is read back by
# libpq inside the helper.
#
# Four proofs give Dispatch the caller's raw DSN, which it reads a second time with pgx:
# dispatch-two-builds.sh and dispatch-search-two-builds.sh (through lib/two-builds.sh),
# verification-results.sh and dispatch-claimant-delivery.sh. Dispatch opens its pool with
# pgxpool.ParseConfig (packages/envoy/internal/dispatch/store/store.go).
# These calls require pgx to read the same host as libpq, rather than a URL parser's different
# interpretation. All four also run Dispatch with DISPATCH_DEV_SIGNIN=1. Its boot reads the host
# again with pgx and refuses one that is not loopback
# (loopbackDatabase, packages/envoy/cmd/dispatch/boot_config_features.go).
#
# packages/envoy/go.mod and packages/daemon/go.mod are the sources for the pinned pgx version,
# with checksums in their go.sum files. A pin change affects the parser-compatibility assumption
# of these raw-DSN proofs and the binary's rewrite check described below.
# Whoever changes the pin must exercise the URI and loopback cases in lib/loopback-dsn.test.ts
# and packages/daemon/internal/testpg/testdb/testdb_test.go again.
# The shell cases cover libpq's host reading and connection-string rebuilds.
# The Go cases cover rewrites that change the connection pgx reads.
# scripts/e2e/docs/lib/loopback-dsn.md and packages/daemon/internal/testpg/testdb/testdb_test.go
# point here rather than repeat this rationale.
#
# The test binary lib/live-daemon-proof.sh runs rewrites that DSN itself, and this guard reaches
# no further than the shell. That rewrite, and the check that keeps it on the host this guard
# read, are written once, on DatabaseURL in packages/daemon/internal/testpg/testdb/testdb.go. The
# two frames divide this way: this guard reads the caller's DSN with libpq in the shell, before
# anything starts, and the binary reads every DSN it builds from that one back with pgx inside
# itself.
#
# Two proofs, dispatch-served-addresses.sh and dispatch-broker.sh, hand the DSN itself to Go's
# net/url, which reads both DSNs above as a WHATWG URL does: require_loopback_url below says what
# it refuses for them.
#
# The call runs after the caller's own tool check, because it is python3 that runs the guard.
# The caller clears PGHOSTADDR, PGSERVICE and PGSERVICEFILE before its first connection, in its
# sweep of the environment or in an unset of its own: this guard reads the DSN alone, psql reads
# PGHOSTADDR, and PGSERVICE with PGSERVICEFILE name an entry of ~/.pg_service.conf that can set
# hostaddr. Measured with an exported entry that sets hostaddr=127.0.0.2: psql connected to
# 127.0.0.2, and the guard printed 127.0.0.1 for the same DSN.
require_loopback_dsn() {
  local -
  set +x
  _loopback_dsn "$1" "$2" "$3" "$4"
}

# require_loopback_env VAR NAME WHAT is require_loopback_dsn on the DSN the variable NAME holds,
# read here rather than at the call: a caller's `require_loopback_dsn VAR NAME "$NAME" WHAT` line
# carries the DSN, which a run under `bash -x` writes into its transcript, while this call carries
# the variable's name alone. The lib/loopback-dsn.py section of scripts/e2e/docs/lib/loopback-dsn.md names its
# callers.
require_loopback_env() {
  local -
  set +x
  require_loopback_dsn "$1" "$2" "${!2-}" "$3"
}

# require_loopback_url VAR NAME DSN WHAT is require_loopback_dsn for a caller that hands DSN
# itself to a program that reads it with Go's net/url: it assigns VAR the host libpq reads, or its
# refusal line, with require_loopback_dsn's status. Past that guard's refusals it refuses a DSN
# from which net/url reads another server than libpq: one that is no postgres:// or postgresql://
# URL, one that holds a `#`, one whose user information libpq and net/url end at different `@`s,
# one whose user information holds a character net/url refuses there, and one whose authority
# names another host or port than libpq reads. lib/loopback-dsn.py's docstring, at `--url`, says
# what net/url reads otherwise and why the host alone is not enough.
#
# Its callers hand that DSN to Go tests, as DISPATCH_TEST_DATABASE_URL or
# BROKER_TEST_DATABASE_URL, which read it with url.Parse (serverFromEnv and openAdmin in
# packages/envoy/internal/dispatch/store/storetest, and makeTemplate in
# packages/envoy/internal/cipher/store/storetest), give it a path and parameters of their own,
# and open pgx on the URL net/url writes back, which names the host net/url read: for
# `postgres://u@localhost:5432@10.1.2.3/db`, which require_loopback_dsn takes as localhost, that
# URL names the host 10.1.2.3, with all the text before the last `@` as its user name. It refuses
# rather than rebuilds: those tests read a URL alone, so run_database_url's keyword/value string is
# no answer for them, and a DSN it takes reaches them as the text the guard read. The
# lib/loopback-dsn.py section of scripts/e2e/docs/lib/loopback-dsn.md names its callers.
require_loopback_url() {
  local -
  set +x
  _loopback_dsn "$1" "$2" "$3" "$4" --url
}

# require_loopback_url_env VAR NAME WHAT is require_loopback_url on the DSN the variable NAME
# holds, read here rather than at the call, for the reason require_loopback_env above gives.
# The lib/loopback-dsn.py section of scripts/e2e/docs/lib/loopback-dsn.md names its callers.
require_loopback_url_env() {
  local -
  set +x
  require_loopback_url "$1" "$2" "${!2-}" "$3"
}

# run_database_url VAR NAME DSN DATABASE WHAT assigns VAR the connection string that names the
# run's own database DATABASE on the server DSN names, so nothing the run starts writes the
# database the caller's DSN itself names, and returns 0. For a DSN the helper refuses it assigns
# VAR the helper's own refusal line and returns 1, the contract require_loopback_dsn above has,
# so the caller chooses how the run ends:
#
#   run_database_url database_url NAME "$dsn" "$database" "this run creates and drops a database
#     there" || fail "$database_url"
#
# NAME is the environment variable the caller read DSN from, and it starts the refusal. WHAT is
# what the run does on that server, in a few words.
#
# This mode refuses every DSN the guard refuses, and a value the rebuilt string cannot carry as
# well. envoy-session-delivery.sh and dispatch-session-settings.sh therefore call it in their
# setup step as their one read of the DSN, before the builds, the services and the `create
# database`, so a refused input ends the run where the run's other refusals are. The database's
# name is only the shell's pid and random bytes, so each has it that early. Other callers name a
# database per run or per attempt, and call this where that name is made.
#
# lib/loopback-dsn.py does the work: it rebuilds the connection string from the keywords libpq
# reads of DSN, rather than appending a `?dbname=` to the DSN's own text. Its docstring and
# scripts/e2e/docs/lib/loopback-dsn.md's lib/loopback-dsn.py section say what it refuses and why it rebuilds.
# A keyword the DSN sets in its query outranks the same keyword in its path for libpq and for
# pgx, so `?dbname=other` names the database a text join of server, database and parameters
# would leave in place. The rebuilt string carries one dbname, which is DATABASE.
#
# require_loopback_dsn above says why the caller clears PGHOSTADDR, PGSERVICE and PGSERVICEFILE
# first. The refusal line names the host, the hostaddr or the service libpq read, or the keyword
# whose value the string cannot carry, and no other part of the DSN.
run_database_url() {
  local -
  set +x
  _loopback_dsn "$1" "$2" "$3" "$5" --dbname "$4"
}

# run_database_url_env VAR NAME DATABASE WHAT is run_database_url on the DSN the variable NAME
# holds, read here rather than at the call, for the reason require_loopback_env above gives.
# The lib/loopback-dsn.py section of scripts/e2e/docs/lib/loopback-dsn.md names its callers.
run_database_url_env() {
  local -
  set +x
  run_database_url "$1" "$2" "${!2-}" "$3" "$4"
}

# psql_env NAME ARG… runs psql on the DSN the variable NAME holds, with ARG… after it, and
# returns psql's status. The DSN is read here rather than at the call, for the reason
# require_loopback_env above gives. The lib/loopback-dsn.sh section of scripts/e2e/docs/lib/loopback-dsn.md names
# its callers.
psql_env() {
  local -
  set +x
  psql "${!1}" "${@:2}"
}

# empty_public_schema URL empties the public schema of the database URL names, so that a server
# migrates it from nothing, and returns psql's status, so the caller ends the run in its own words:
#
#   empty_public_schema "$database_url" || fail "could not empty the database's public schema"
#
# Every table, view, sequence, routine and type of the public schema goes, and the extensions it
# holds stay. A table takes the sequences it owns with it; a sequence a migration creates on its own,
# such as 20261129073743_pull_request_window_facts's merge_window_queue_requests, would otherwise
# stay and refuse the next run's migration with "relation ... already exists".
# `vector` is installed by the cluster's master role (0072_embeddings_core.up.sql says so, and
# takes it as given with `create extension if not exists`), which the role a run connects as need
# not be, so dropping the schema would leave a database no build can migrate. A Legion pod's test
# server is one such case: every database made from its template1 holds `vector`, and its login
# may not create it again. The lib/loopback-dsn.sh section of scripts/e2e/docs/lib/loopback-dsn.md names its callers.
empty_public_schema() {
  local -
  set +x
  local reset_sql="do \$\$
declare object record;
begin
  for object in select table_name, table_type from information_schema.tables where table_schema = 'public' loop
    if object.table_type = 'VIEW' then
      execute format('drop view if exists public.%I cascade', object.table_name);
    else
      execute format('drop table if exists public.%I cascade', object.table_name);
    end if;
  end loop;
  for object in
    select c.oid::regclass as name from pg_class c join pg_namespace n on n.oid = c.relnamespace
    where n.nspname = 'public' and c.relkind = 'S'
      and not exists (select 1 from pg_depend d where d.objid = c.oid and d.deptype = 'e')
  loop
    execute format('drop sequence if exists %s cascade', object.name);
  end loop;
  for object in
    select p.oid::regprocedure as signature from pg_proc p join pg_namespace n on n.oid = p.pronamespace
    where n.nspname = 'public' and not exists (select 1 from pg_depend d where d.objid = p.oid and d.deptype = 'e')
  loop
    execute format('drop routine if exists %s cascade', object.signature);
  end loop;
  for object in
    select t.oid::regtype as name from pg_type t join pg_namespace n on n.oid = t.typnamespace
    where n.nspname = 'public' and t.typtype in ('e', 'c', 'd')
      and not exists (select 1 from pg_depend d where d.objid = t.oid and d.deptype = 'e')
      and not exists (select 1 from pg_class c where c.oid = t.typrelid and c.relkind <> 'c')
  loop
    execute format('drop type if exists %s cascade', object.name);
  end loop;
end
\$\$;"
  psql "$1" -X -q -v ON_ERROR_STOP=1 -c 'set client_min_messages = warning' \
    -c "$reset_sql" >/dev/null
}

# _loopback_dsn VAR NAME DSN WHAT [--dbname DATABASE | --url] assigns VAR what
# lib/loopback-dsn.py printed for the DSN, which is the host, the rebuilt connection string or the
# one refusal line, and returns that helper's own status. require_loopback_dsn,
# require_loopback_url and run_database_url share this one call to it. The locals' names are ones
# no caller passes: printf -v would otherwise assign the local.
#
# The DSN goes to the helper through the environment of this command substitution's own subshell.
# `env NAME=$DSN python3 …` would put the password in env(1)'s argument list, which
# /proc/<pid>/cmdline holds until it execs. The helper is addressed beside this file, so a proof
# that sources this file needs no variable of its own for the checkout.
_loopback_dsn() {
  local -
  set +x
  local _answer_var=$1 _name=$2 _dsn=$3 _answer _status=0
  shift 3
  _answer=$(export "$_name=$_dsn"; python3 "${BASH_SOURCE[0]%/*}/loopback-dsn.py" \
    "$_name" "$@" 2>&1) || _status=1
  printf -v "$_answer_var" '%s' "$_answer"
  return "$_status"
}
