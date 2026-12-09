#!/usr/bin/env bash
# packages/envoy/loadtest/vm/vm.test.sh
#
# Tests vm.sh's credential and private-name guards without a deployment or a network.
# The stand-ins record arguments, file contents and modes so the cases detect disclosure of
# tokens, passwords and private keys, unsafe SSH trust, and credentials left behind after use.
# Each part runs its own setup; --parts lists the retained protection groups.
set -euo pipefail
# Nothing here is read from this test's own standard input, and the fake ssh reads a pipe it is
# given as ssh does, so the suite runs with /dev/null under it: whatever the caller's standard
# input is, no ssh of a case waits on it.
exec </dev/null

# The parts, in the order --parts prints them: each is a run of whole groups below, in the file's
# order, held by its function part_<name> (each - an _), which runs after the shared setup.
readonly -a parts=(check-reset tunnel oslogin example defects-credentials modes-store pg-interrupt)

# refuse_command_line WHY: the command line names no part of this harness. It says WHY, names every
# part and the loop that runs them all, and exits 2 before the setup below has made anything.
refuse_command_line() {
  {
    printf 'vm.test.sh: %s\n' "$1"
    printf 'Run one part, from packages/envoy: bash loadtest/vm/vm.test.sh <part>. The parts:\n'
    printf '  %s\n' "${parts[@]}"
    printf 'Run every part, each alone, failing when any part fails (in a subshell or a script):\n'
    # shellcheck disable=SC2016 # the loop is printed for the reader's shell to expand
    printf '  %s\n' 'rc=0; for p in $(bash loadtest/vm/vm.test.sh --parts); do bash loadtest/vm/vm.test.sh "$p" || rc=1; done; exit "$rc"'
  } >&2
  exit 2
}
if (($# == 1)) && [ "$1" = --parts ]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
(($# > 0)) || refuse_command_line 'name the part to run'
(($# == 1)) || refuse_command_line "name one part, not $# arguments"
part=
for known in "${parts[@]}"; do
  [ "$known" != "$1" ] || part=$1
done
[ -n "$part" ] || refuse_command_line "no part is named '$1'"
readonly part

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly vm=$here/vm.sh
# The real sleep, caught before the fake one goes on PATH: the fake sampler naps with it, so a
# fake sleep that returns at once never turns its wait into a spin.
REAL_SLEEP=$(command -v sleep)
readonly REAL_SLEEP
# The real rm is used by this test's cleanup.
REAL_RM=$(command -v rm)
readonly REAL_RM
tmp=$(mktemp -d "${TMPDIR:-/tmp}/vm-test.XXXXXX")
readonly tmp
readonly fake=$tmp/fake bin=$tmp/bin
export FAKE_DIR=$fake
export LOADTEST_VM_ROOT=$tmp/root

# A case that fails while a step runs leaves the fake sampler, which vm.sh ends itself when the
# step ends. Both fake loadgens -- this test's $bin one and the copy up put on the load machine
# -- are under $tmp, and this test's own process is not, so the pattern reaches neither it nor
# anything of another run.
cleanup() {
  pkill -f "$tmp/" 2>/dev/null || true
  "$REAL_RM" -rf -- "$tmp"
}
trap cleanup EXIT

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  if [ -f "$tmp/out" ]; then
    printf -- '--- last output:\n' >&2
    cat "$tmp/out" >&2
  fi
  exit 1
}
pass() { printf 'PASS: %s\n' "$*"; }

mkdir -p "$fake" "$bin" "$tmp/root"

# ---- the fakes -------------------------------------------------------------------------------

# Each fake names its interpreter by path, the bash that runs this test, rather than through
# `/usr/bin/env bash`: env would be one program more on every call of a fake, and an up makes well
# over a hundred of them. For the same reason the fakes read the files an up and a step have them
# read most -- their answers, their counters, their tables -- with bash's own read and loops rather
# than a cat, an awk or a grep, and make a directory only when it is missing. A fake written from a
# quoted heredoc has its interpreter line written first.

printf '#!%s\n' "$BASH" >"$bin/ssh"
cat >>"$bin/ssh" <<'EOF'
# The fake ssh: records the call and runs the command here, so a machine's file system is this
# test's own directories. vm.sh runs `ssh <options> <user@host> <one word>` and the options
# carry the run's own OS Login key and the run's own known_hosts file, so the target is the
# first argument that is not an option or an option's value; the whole argv goes to ssh.log,
# which is where the OS Login cases read the user, the key and the host-key options back from.
#
# What follows the target is one word, because ssh has no argument vector: it joins what it is
# given with spaces and the machine's login shell splits the result again. This fake does both
# -- it joins the rest with spaces and parses that the way that shell would -- so an argument
# vm.sh quoted with remote_argv arrives here as the one argument it quoted, and a case that
# reads a remote command's arguments reads what the machine would have run. The parsed command
# goes to actions.log, and the target reaches it in FAKE_SSH_TARGET, which the fake docker uses
# to keep a container registry per machine.
#
# ssh also reads its own standard input to the end and sends it to the remote command, whether
# or not that command reads it, which is why an ssh inside a `while read` fed by a pipe
# swallows the rest of that pipe. This fake reads a pipe the same way, so a list streamed into
# a loop around a remote command is lost here as it was lost on the deployment. A file -- what
# put_file gives it -- and the /dev/null this test runs under are handed over untouched, as ssh
# hands them over.
#
# The remote command runs in a session of its own, which is the other half of what ssh is: the
# command is sshd's child on the far machine and not the client's, so a signal to the client --
# or the client's own death -- reaches it never. `setsid -f -w` is that here: the pid this fake
# leaves behind is the waiter's, killing it leaves the command running exactly as killing an ssh
# leaves a `loadgen run` running on the load machine (dispatch://INFRA-988), and -w keeps the
# command's own exit status as ssh keeps it. A driver that means to stop remote work has to say
# so over a second connection, and the cases below hold it to that.
set -u
printf '%s\n' "$*" >>"$FAKE_DIR/ssh.log"
target=""
while [ $# -gt 0 ]; do
  case $1 in
    -F | -i | -o | -l | -p | -L) shift 2 ;;
    -*) shift ;;
    *) target=$1; shift; break ;;
  esac
done
# How many words ssh was given after the target, one line per call: it joins them with spaces
# whatever their number, so a caller that means one argument must hand it one word.
printf '%s\n' "$#" >>"$FAKE_DIR/ssh.words"
eval "set -- $*"
printf 'ssh\t%s\t%s\n' "$target" "$*" >>"$FAKE_DIR/actions.log"
export FAKE_SSH_TARGET=$target
if [ -p /dev/stdin ]; then
  cat | setsid -f -w "$@"
  exit $?
fi
exec setsid -f -w "$@"
EOF

printf '#!%s\n' "$BASH" >"$bin/docker"
cat >>"$bin/docker" <<'EOF'
# The fake docker: one registry per ssh target under FAKE_DIR/docker. `run` records what docker
# itself would record of the arguments it was given -- NanoCpus, Memory, the image, the network
# mode and the entrypoint -- and `inspect` answers the five formats vm.sh reads. A container is
# `running` from the moment it is started; a case that wants a Dispatch that died writes
# `exited` into its .state file and its last words into its .log, which `logs` prints, as the
# deployment's own Dispatch did when it refused to start.
set -u
# print_file FILE: FILE's bytes, as cat prints them, by the read builtin, which reads to the end
# of the file and answers 1 there.
print_file() {
  local answer
  IFS= read -r -d '' answer <"$1"
  printf '%s' "$answer"
}
target=${FAKE_SSH_TARGET:-local}
printf 'docker\t%s\t%s\n' "$target" "$*" >>"$FAKE_DIR/actions.log"
printf '%s %s\n' "$target" "$*" >>"$FAKE_DIR/docker.log"
dir=$FAKE_DIR/docker/$target
[ -d "$dir" ] || mkdir -p "$dir"
verb=${1:-}
shift || true
case $verb in
  rm)
    name=${!#}
    [ -f "$dir/$name.main" ] || exit 1
    rm -f -- "$dir/$name".*
    printf '%s\n' "$name"
    ;;
  run)
    name="" cpus=- memory=- network=default entrypoint='<no value>' envfile="" image=""
    while [ $# -gt 0 ]; do
      case $1 in
        --name) name=$2; shift 2 ;;
        --cpus) cpus=$2; shift 2 ;;
        --memory) memory=$2; shift 2 ;;
        --network) network=$2; shift 2 ;;
        --entrypoint) entrypoint=$2; shift 2 ;;
        --env-file) envfile=$2; shift 2 ;;
        --publish | --volume | --restart) shift 2 ;;
        --detach) shift ;;
        *) image=$1; shift; break ;;
      esac
    done
    [ -n "$name" ] || { echo 'docker run without --name' >&2; exit 2; }
    [ -n "$image" ] || { echo 'docker run without an image' >&2; exit 2; }
    # NanoCpus is --cpus in billionths of a CPU, exactly, as docker reads it: a decimal with at
    # most nine digits after the point, and 0 for a container run without --cpus.
    if [ "$cpus" = - ]; then
      nano=0
    elif [[ $cpus =~ ^([0-9]+)(\.([0-9]{1,9}))?$ ]]; then
      fraction=${BASH_REMATCH[3]}000000000
      nano=$((10#${BASH_REMATCH[1]} * 1000000000 + 10#${fraction:0:9}))
    else
      echo "docker run: cpus $cpus" >&2
      exit 2
    fi
    case $memory in
      -) bytes=0 ;;
      *m) bytes=$(( ${memory%m} * 1024 * 1024 )) ;;
      *g) bytes=$(( ${memory%g} * 1024 * 1024 * 1024 )) ;;
      *) echo "docker run: memory $memory" >&2; exit 2 ;;
    esac
    printf '/%s %s %s %s\n' "$name" "$nano" "$bytes" "$image" >"$dir/$name.main"
    printf '%s\n' "$network" >"$dir/$name.net"
    printf '%s\n' "$entrypoint" >"$dir/$name.entrypoint"
    printf 'running\n' >"$dir/$name.state"
    : >"$dir/$name.env"
    [ -z "$envfile" ] || cat -- "$envfile" >"$dir/$name.env"
    id=$(printf '%s%s' "$target" "$name" | sha256sum)
    id=${id%% *}
    printf '%s\n' "$id" >"$dir/$name.id"
    printf '%s\n' "$id"
    ;;
  inspect)
    fmt="" name=""
    while [ $# -gt 0 ]; do
      case $1 in
        -f) fmt=$2; shift 2 ;;
        *) name=$1; shift ;;
      esac
    done
    case $fmt in
      '{{.Name}} {{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.Config.Image}}') file=$dir/$name.main ;;
      '{{.HostConfig.NetworkMode}}') file=$dir/$name.net ;;
      '{{.State.Status}}') file=$dir/$name.state ;;
      '{{range .Config.Env}}{{println .}}{{end}}') file=$dir/$name.env ;;
      '{{.Id}}') file=$dir/$name.id ;;
      *) echo "fake docker: no answer for format $fmt" >&2; exit 2 ;;
    esac
    [ -f "$file" ] || { echo "Error: No such object: $name" >&2; exit 1; }
    print_file "$file"
    ;;
  logs)
    name=${!#}
    [ -f "$dir/$name.main" ] || { echo "Error: No such object: $name" >&2; exit 1; }
    [ ! -f "$dir/$name.log" ] || print_file "$dir/$name.log"
    ;;
  *)
    echo "fake docker: no subcommand $verb" >&2
    exit 2
    ;;
esac
exit 0
EOF

cat >"$bin/curl" <<EOF
#!$BASH
REAL_SLEEP=$REAL_SLEEP
EOF
cat >>"$bin/curl" <<'EOF'
# The fake curl: the URL is the last argument of every call vm.sh makes. The whole argv goes to
# curl.argv as well, which is where the OS Login cases prove that no minted token reached a
# command line: vm.sh gives curl the Authorization header over its standard input.
set -u
# print_file FILE: FILE's bytes, as cat prints them, by the read builtin, which reads to the end
# of the file and answers 1 there.
print_file() {
  local answer
  IFS= read -r -d '' answer <"$1"
  printf '%s' "$answer"
}
url=${!#}
printf 'curl\t%s\n' "$url" >>"$FAKE_DIR/actions.log"
printf '%s\n' "$*" >>"$FAKE_DIR/curl.argv"
case $url in
  *metadata*) printf '{"access_token": "fake-token", "expires_in": 3600}\n' ;;
  *generateAccessToken)
    [ ! -f "$FAKE_DIR/mint-refuses" ] ||
      { printf 'curl: (22) The requested URL returned error: 403\n' >&2; exit 22; }
    printf '{"accessToken": "minted-token", "expireTime": "2026-11-05T02:00:00Z"}\n'
    ;;
  *importSshPublicKey*)
    [ ! -f "$FAKE_DIR/import-refuses" ] ||
      { printf 'curl: (22) The requested URL returned error: 400\n' >&2; exit 22; }
    printf '%s\n' "$*" >>"$FAKE_DIR/import.log"
    printf '{"loginProfile": {"posixAccounts": []}}\n'
    ;;
  *loginProfile*)
    [ ! -f "$FAKE_DIR/profile-refuses" ] ||
      { printf 'curl: (22) The requested URL returned error: 404\n' >&2; exit 22; }
    print_file "$FAKE_DIR/loginprofile.json"
    ;;
  *sqladmin*) print_file "$FAKE_DIR/cloudsql.json" ;;
  *compute*/instances/*)
    name=${url##*/}
    n=0
    [ ! -f "$FAKE_DIR/compute-reads" ] || read -r n <"$FAKE_DIR/compute-reads"
    n=$((n + 1))
    printf '%s\n' "$n" >"$FAKE_DIR/compute-reads"
    stop_after=""
    [ ! -f "$FAKE_DIR/compute-stop-after" ] || read -r stop_after <"$FAKE_DIR/compute-stop-after"
    if [ -n "$stop_after" ] && [ "$n" -gt "$stop_after" ]; then
      jq '.status = "TERMINATED"' "$FAKE_DIR/compute-$name.json"
    else
      print_file "$FAKE_DIR/compute-$name.json"
    fi
    ;;
  */healthz) print_file "$FAKE_DIR/healthz" ;;
  *debug/pprof/*)
    # A read of the profiling port on Dispatch's own machine always answers. A read of any other
    # port is one through the step's tunnel, and answers only while the fake tunnel that forwards
    # that port runs: the tunnel records its pid and its port in FAKE_DIR/tunnel-up, and this is
    # how a test proves the tunnel was opened before the step and closed when it ended.
    port=${url#http://127.0.0.1:}
    port=${port%%/*}
    pprof_port=""
    read -r pprof_port <"$FAKE_DIR/pprof-port"
    if [ "$port" != "$pprof_port" ]; then
      up=$FAKE_DIR/tunnel-up
      [ -f "$up" ] || { printf 'fake curl: connection refused on %s\n' "$url" >&2; exit 7; }
      tunnel_pid="" tunnel_port=""
      read -r tunnel_pid tunnel_port _ <"$up"
      kill -0 "$tunnel_pid" 2>/dev/null && [ "$tunnel_port" = "$port" ] ||
        { printf 'fake curl: connection refused on %s\n' "$url" >&2; exit 7; }
    fi
    # A read of Dispatch's own profiling port is recorded here. vm.sh asks that port for
    # nothing of its own (vm.sh PPROF_FILES): every profile of a step's window is `loadgen
    # run`'s, taken from inside the run through the step's tunnel, so this file is how a case
    # sees that the driver asked for nothing.
    if [ "$port" = "$pprof_port" ]; then
      printf '%s\n' "${url#*/debug/pprof/}" >>"$FAKE_DIR/pprof-reads"
    fi
    printf 'fake profile of %s\n' "$url"
    ;;
  *) printf 'fake curl: no answer for %s\n' "$url" >&2; exit 22 ;;
esac
exit 0
EOF

printf '#!%s\n' "$BASH" >"$bin/psql"
cat >>"$bin/psql" <<'EOF'
# The fake psql: records each statement and keeps a database list under FAKE_DIR/db, each
# database a file holding one line per relation a write of the fake loadgen left in it
# ("issues 1000"). The whole argv goes to psql.argv as well, which is where the credential case
# proves that the instance's password reached no command line: vm.sh gives psql a URL without
# it and a passfile.
#
# It models what is attached to each database as well, because a drop or a rename of a database
# the deployment's containers use is a statement the server refuses while anything is.
# FAKE_DIR/sessions/<database> holds one line per session, "<pid> <remaining> <after signal>":
# <remaining> is how many more statements the session stays attached for on its own ("-" for one
# nobody closes, which is what the proxy of a container the reset stopped leaves behind), and
# <after signal> how many more it takes to go once its backend has been signalled (0 for a
# backend that goes before the signalling statement returns, "-" for one that never goes). Every
# statement is one tick of that clock, counted when the call ends, so a statement sees the
# sessions as they stood when it began. That is the difference the reset turns on: `with
# (force)` signals and is then judged inside its own statement, as the server's own five-second
# wait judges it, while a pg_terminate_backend pass leaves the sessions ended for the statement
# that follows it. attach_sessions puts them there.
set -u
sql="" prev=""
for a in "$@"; do
  [ "$prev" = -c ] && sql=$a
  prev=$a
done
printf 'psql\t%s\n' "$sql" >>"$FAKE_DIR/actions.log"
printf '%s\n' "$*" >>"$FAKE_DIR/psql.argv"
# The passfile of each call, its mode beside it: libpq takes the password from PGPASSFILE and
# reads none that anyone but its owner can, so the credential case reads both back.
printf '%s %s\n' "${PGPASSFILE:-none}" "$([ -f "${PGPASSFILE:-}" ] && stat -c %a "$PGPASSFILE" || echo none)" >>"$FAKE_DIR/psql.passfile"
# A psql that does not answer at all, which FAKE_DIR/psql-refuses turns on: the file holds what
# psql prints on its standard error -- a connection error, a refused login, a timeout -- and the
# call exits 2, as psql exits when it never reached the server. The call is recorded above
# before it is refused, so a case can still read back which statements reached this fake.
if [ -f "$FAKE_DIR/psql-refuses" ]; then
  cat "$FAKE_DIR/psql-refuses" >&2
  exit 2
fi
db=$FAKE_DIR/db
sessions=$FAKE_DIR/sessions
[ -d "$db" ] && [ -d "$sessions" ] || mkdir -p "$db" "$sessions"

# tick: one statement of the clock above, run when this call ends however it ends. Each file is
# written again in place, so one whose sessions have all gone stays behind empty. A line is split
# into its fields by the shell's own word splitting, under set -f so that no field is taken for a
# glob (local - puts the option back when the function returns); the glob of the files has been
# expanded by then.
tick() {
  local - f line pid left after kept w
  for f in "$sessions"/*; do
    set -f
    [ -f "$f" ] || continue
    kept=""
    while IFS= read -r line || [ -n "$line" ]; do
      w=($line)
      pid=${w[0]-} left=${w[1]-} after=${w[2]-}
      if [ "$left" = - ]; then
        kept+=$line$'\n'
      elif ((left - 1 > 0)); then
        kept+="$pid $((left - 1)) $after"$'\n'
      fi
    done <"$f"
    printf '%s' "$kept" >"$f"
  done
}
trap tick EXIT

# session_count DATABASE: the sessions pg_stat_activity shows on DATABASE, this call's own apart.
# A session is a line that holds at least one character.
session_count() {
  local f=$sessions/$1 line n=0
  if [ -f "$f" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      [ -z "$line" ] || n=$((n + 1))
    done <"$f"
  fi
  printf '%s\n' "$n"
}

# signal_backends DATABASE: every session of DATABASE signalled, as pg_terminate_backend does
# and as the FORCE option's own pass does: what each one has left becomes what it takes to go
# after a signal, and a backend that goes at once leaves no line behind. Its lines are split as
# tick splits them, under set -f.
signal_backends() {
  local - f=$sessions/$1 line pid left after kept="" w
  set -f
  [ -f "$f" ] || return 0
  while IFS= read -r line || [ -n "$line" ]; do
    w=($line)
    pid=${w[0]-} left=${w[1]-} after=${w[2]-}
    if [ "$after" = - ]; then
      kept+=$line$'\n'
    elif [ "$after" != 0 ]; then
      kept+="$pid $after $after"$'\n'
    fi
  done <"$f"
  printf '%s' "$kept" >"$f"
}

# busy DATABASE [PREFIX]: the server's own refusal of a statement that needs DATABASE to itself,
# answered 0 when it gave one.
busy() {
  local n
  n=$(session_count "$1")
  [ "$n" != 0 ] || return 1
  printf 'ERROR:  %sdatabase "%s" is being accessed by other users\nDETAIL:  There are %s other sessions using the database.\n' \
    "${2:-}" "$1" "$n" >&2
  return 0
}

# The database the call was made against, out of the URL vm.sh gives psql, and the count of one
# relation in it. A count of a relation the database holds no line for is the error psql itself
# gives for a table that is not there, and a count against a database that is not there is the
# one it gives for that: a seeded deployment is told from a half-seeded one by these two.
dbname=""
for a in "$@"; do
  case $a in postgres://*) dbname=${a%%\?*}; dbname=${dbname##*/} ;; esac
done
count_in() {
  local relation=$1 marker=$2 file=$db/$dbname n="" key value
  [ -e "$file" ] ||
    { printf 'psql: error: connection to server failed: FATAL:  database "%s" does not exist\n' "$dbname" >&2; exit 2; }
  # The count is the second word of the last line whose first word is the relation's marker.
  while read -r key value _ || [ -n "$key" ]; do
    [ "$key" != "$marker" ] || n=$value
  done <"$file"
  [ -n "$n" ] || { printf 'ERROR:  relation "public.%s" does not exist\n' "$relation" >&2; exit 1; }
  printf '%s\n' "$n"
}
if [[ $sql =~ ^select\ 1\ from\ pg_database\ where\ datname\ =\ \'([A-Za-z0-9_]+)\'$ ]]; then
  [ -e "$db/${BASH_REMATCH[1]}" ] && printf '1\n'
elif [[ $sql =~ ^select\ count\(\*\)\ from\ pg_stat_activity\ where\ datname\ =\ \'([A-Za-z0-9_]+)\' ]]; then
  session_count "${BASH_REMATCH[1]}"
elif [[ $sql =~ ^select\ pg_terminate_backend\(pid\)\ from\ pg_stat_activity\ where\ datname\ =\ \'([A-Za-z0-9_]+)\' ]]; then
  # One row per backend the pass signalled, as the server answers it, and a line of its own in
  # terminate.log: the database, how many it reached and which pids. That line is how a case
  # reads what the reset did about the sessions rather than how it spelt a statement.
  name=${BASH_REMATCH[1]}
  if [ -f "$sessions/$name" ]; then
    pids="" rows="" n=0
    # Each line split as tick splits it, under set -f, which goes off again before tick's glob.
    set -f
    while IFS= read -r line || [ -n "$line" ]; do
      w=($line)
      pids+="${w[0]-} "
      rows+=$'t\n'
      [ -z "$line" ] || n=$((n + 1))
    done <"$sessions/$name"
    set +f
    printf '%s\t%s\t%s\n' "$name" "$n" "$pids" >>"$FAKE_DIR/terminate.log"
    printf '%s' "$rows"
    signal_backends "$name"
  fi
elif [[ $sql =~ ^drop\ database\ if\ exists\ ([A-Za-z0-9_]+)(\ with\ \(force\))?$ ]]; then
  name=${BASH_REMATCH[1]}
  [ -z "${BASH_REMATCH[2]}" ] || signal_backends "$name"
  if busy "$name"; then exit 1; fi
  rm -f -- "$db/$name" "$sessions/$name"
elif [[ $sql =~ ^create\ database\ ([A-Za-z0-9_]+)\ template\ ([A-Za-z0-9_]+)$ ]]; then
  [ -e "$db/${BASH_REMATCH[2]}" ] || { echo "no template ${BASH_REMATCH[2]}" >&2; exit 1; }
  # The template is copied, and a database is no more copied than dropped while a session is on
  # it; the server names it the source database when it refuses.
  if busy "${BASH_REMATCH[2]}" "source "; then exit 1; fi
  # A database made from a template holds what the template holds, which is how a step's reset
  # gives it the seed again: the file is copied and not emptied.
  cp -- "$db/${BASH_REMATCH[2]}" "$db/${BASH_REMATCH[1]}"
elif [[ $sql =~ ^create\ database\ \"([A-Za-z0-9_]+)\"$ ]]; then
  [ ! -e "$db/${BASH_REMATCH[1]}" ] || { echo "database ${BASH_REMATCH[1]} already exists" >&2; exit 1; }
  : >"$db/${BASH_REMATCH[1]}"
elif [[ $sql =~ ^alter\ database\ ([A-Za-z0-9_]+)\ rename\ to\ ([A-Za-z0-9_]+)$ ]]; then
  [ -e "$db/${BASH_REMATCH[1]}" ] || { echo "no database ${BASH_REMATCH[1]}" >&2; exit 1; }
  if busy "${BASH_REMATCH[1]}"; then exit 1; fi
  mv -- "$db/${BASH_REMATCH[1]}" "$db/${BASH_REMATCH[2]}"
  rm -f -- "$sessions/${BASH_REMATCH[1]}"
elif [[ $sql = 'select count(*) from public.loadtest_loop_ids' ]]; then
  count_in loadtest_loop_ids loop_ids
elif [[ $sql == 'select count(*) from public.issues where project_key in ('* ]]; then
  count_in issues issues
fi
exit 0
EOF

printf '#!%s\n' "$BASH" >"$bin/nc"
cat >>"$bin/nc" <<'EOF'
# The fake nc: every address is refused (exit 1) unless FAKE_DIR/nc/<host>-<port> says otherwise.
set -u
port=${!#}
host=${@: -2:1}
printf 'nc\t%s\t%s:%s\n' "${FAKE_SSH_TARGET:-local}" "$host" "$port" >>"$FAKE_DIR/actions.log"
f=$FAKE_DIR/nc/$host-$port
[ -f "$f" ] || exit 1
read -r code <"$f"
exit "$code"
EOF

cat >"$bin/loadgen" <<EOF
#!$BASH
# The fake loadgen: records its argv and writes the files the next step reads.
set -u
REAL_SLEEP=$REAL_SLEEP
EOF
cat >>"$bin/loadgen" <<'EOF'
printf 'loadgen\t%s\n' "$*" >>"$FAKE_DIR/actions.log"
printf '%s\n' "$*" >>"$FAKE_DIR/loadgen.log"
cmd=${1:-}
shift || true
args=("$@")
flag() {
  local want=$1 i
  for ((i = 0; i + 1 < ${#args[@]}; i++)); do
    if [ "${args[i]}" = "-$want" ]; then
      printf '%s\n' "${args[i + 1]}"
      return 0
    fi
  done
  return 1
}
# tail_dirs: the trailing arguments that are not a flag or a flag's value.
tail_dirs() {
  local i out=()
  for ((i = 0; i < ${#args[@]}; i++)); do
    case ${args[i]} in
      -*) i=$((i + 1)) ;;
      *) out+=("${args[i]}") ;;
    esac
  done
  printf '%s\n' "${out[@]:-}"
}
# nap: 0.2 s of the real sleep, napped in the background and waited for, its pid in nap_pid. Each
# loop of these fakes naps so, and its trap kills that nap before anything else: bash runs a trap
# only once the command in front of it has returned, while wait returns at once on a trapped
# signal, so a TERM runs the trap at once rather than after the nap. vm.sh's stops count on that,
# as they do of the real programs: stub_embed_stop, tunnel_kill and a step's load_kill TERM theirs
# over ssh and what follows each polls on the fake clock, which waits out no nap, and a step waits
# for its sampler and its collector to end. nap_pid is global and starts empty because a TERM can
# come before the first nap does.
nap_pid=""
nap() { "$REAL_SLEEP" 0.2 & nap_pid=$!; wait "$nap_pid"; }
# Every credential file this loadgen was given, as it was at the moment loadgen read it: the
# subcommand, the flag, the path, the file's mode and its content. The copy up puts on the load
# machine is this same script, so the line says what that machine held too. It is how the
# credential case proves a command was given the credential it needs while no value of one
# reached any command line. The content is read by the read builtin: the file's bytes less the
# newlines at its end, as $(cat) gave them, and "unreadable" for a file loadgen could not open.
for credflag in key-file pg-file token-file listener-token-file; do
  credpath=$(flag "$credflag") || continue
  credtext=unreadable
  if [ -r "$credpath" ] && [ ! -d "$credpath" ]; then
    IFS= read -r -d '' credtext <"$credpath"
    while [[ $credtext == *$'\n' ]]; do credtext=${credtext%$'\n'}; done
  fi
  printf '%s\t-%s\t%s\t%s\t%s\n' "$cmd" "$credflag" "$credpath" \
    "$(stat -c %a "$credpath" 2>/dev/null || echo none)" \
    "$credtext" >>"$FAKE_DIR/credentials.log"
done
# mark_db RELATION COUNT: what a write of this loadgen leaves in the database it was given, as
# one line of FAKE_DIR/db/<database>, read off its own -pg-file. The fake psql answers a count
# of that relation out of this line, so the template a seeded database is renamed to holds what
# the seed wrote, and a database made from that template holds it too. A database the instance
# does not hold takes nothing, as a write to one would reach no server.
mark_db() {
  local path url name file
  path=$(flag pg-file) || return 0
  url=$(cat "$path" 2>/dev/null) || return 0
  name=${url%%\?*}
  name=${name##*/}
  file=$FAKE_DIR/db/$name
  [ -n "$name" ] && [ -e "$file" ] || return 0
  printf '%s %s\n' "$1" "$2" >>"$file"
}
case $cmd in
  seed)
    # The baseline population's own seed, as `loadgen seed` writes it: the four projects and
    # 1,000 issues, each with a key and the route the seed gave it. That is the shape vm.sh
    # holds a seed already on the load machine to, and the shape `loadgen run` reads. The
    # issues it leaves in the database are the rows a later run's adoption counts there.
    printf '%s\n' "$*" >>"$FAKE_DIR/seed.log"
    jq -n '{projects: ["LGA", "LGB", "LGC", "LGD"],
      issues: [range(1000) | {key: "LGA-\(. + 1)", route: "session:ses-lg-\(.)"}]}' >"$(flag out)"
    mark_db issues 1000
    ;;
  loop-seed-plan) printf '{"proposals": 891}\n' >"$(flag out)" ;;
  loop-seed-write)
    printf '%s\n' "$*" >>"$FAKE_DIR/loop-seed-write.log"
    printf '{"wrote": 891}\n' >"$(flag out)"
    mark_db loop_ids 891
    ;;
  loop-seed-check) : ;;
  loop-seed-export)
    # The loop seed `loadgen run` opens as -loop-seed: its proposals are the issues the loop
    # population reads and writes, which is what vm.sh holds the file on the load machine to.
    jq -n '{plan_id: "lsp-891", project: "LOOP",
      proposals: [range(3) | {index: ., key: "LOOP-\(. + 1)", ids: 4}]}' >"$(flag out)"
    ;;
  seed-finish)
    printf '%s\n' "$*" >>"$FAKE_DIR/seed-finish.log"
    p=$(flag embed-progress) && printf '{"lacking": 0, "failed": 0}\n' >"$p"
    ;;
  stub-embed)
    # The stub embedder holds a port for as long as it serves, and a second one on the same
    # port answers "address already in use" and writes no certificate -- which is what a second
    # up of a deployment whose first stub is still running meets. FAKE_DIR/stub-port is that
    # port: the stub claims it, writes its certificate, and serves until it is killed or until
    # the fakes' own directory goes with the case that started it, so no stub outlives its case.
    # The claim waits a moment for a live holder, because vm.sh's own stop sends that holder a
    # TERM just before this start and a port is freed by the exit that follows, not by the
    # signal.
    lock=$FAKE_DIR/stub-port
    waited=0
    while [ -f "$lock" ] && kill -0 "$(cat "$lock" 2>/dev/null)" 2>/dev/null; do
      if ((waited >= 50)); then
        printf 'fake stub-embed: listen tcp %s: bind: address already in use\n' "$(flag listen)" >&2
        exit 1
      fi
      "$REAL_SLEEP" 0.1
      waited=$((waited + 1))
    done
    printf '%s\n' "$$" >"$lock"
    printf -- '-----FAKE CERT-----\n' >"$(flag cert-out)"
    # holds_lock: whether the lock still names this stub. It reads the lock with the read builtin
    # rather than $(cat), which would start a program five times a second for as long as a stub
    # serves. A lock that is gone reads as empty and says nothing: the 2>/dev/null comes before
    # the redirection, so that redirection's own error goes there too.
    holds_lock() {
      local holder=""
      read -r holder 2>/dev/null <"$lock"
      [ "$holder" = "$$" ]
    }
    release() { ! holds_lock || rm -f -- "$lock"; exit 0; }
    trap 'kill "$nap_pid" 2>/dev/null; release' TERM INT
    while [ -d "$FAKE_DIR" ] && holds_lock; do nap; done
    release
    ;;
  vm-sample)
    printf '%s\n' "$*" >>"$FAKE_DIR/vm-sample.log"
    printf '{"role": "dispatch"}\n' >>"$(flag out)"
    trap 'kill "$nap_pid" 2>/dev/null; exit 0' TERM INT
    while :; do nap; done
    ;;
  run)
    printf '%s\n' "$*" >>"$FAKE_DIR/loadgen-run.log"
    out=$(flag out)
    mkdir -p "$out"
    printf '{"start": "2026-11-03T00:00:00Z", "name": "%s"}\n' "$(flag name)" >"$out/meta.json"
    printf '{"config": {"loop_factor": %s}}\n' "$(flag loop-factor)" >"$out/summary.json"
    # The window's own profiles, which a real `loadgen run` fetches itself whenever it can
    # reach the profiling port through the step's tunnel (run.go step.profile) and which the
    # copy back then brings to this pod with the rest of the step. With
    # FAKE_DIR/run-writes-profiles this run wrote them, and each says so in its bytes, so a
    # case can tell the file loadgen wrote from anything else.
    if [ -f "$FAKE_DIR/run-writes-profiles" ]; then
      for profile in cpu.pprof goroutines.txt heap.pprof heap.txt; do
        printf 'fake loadgen window %s of %s\n' "$profile" "$(flag name)" >"$out/$profile"
      done
    fi
    # A load that lasts, for the cases that stop a step in the middle of one: with
    # FAKE_DIR/run-hangs this run holds the load machine until something kills it there, as a
    # real `loadgen run` holds it for the whole of its window. Its pid goes in
    # FAKE_DIR/run-alive, which is that machine's process table for those cases.
    if [ -f "$FAKE_DIR/run-hangs" ]; then
      printf '%s\n' "$$" >>"$FAKE_DIR/run-alive"
      trap 'kill "$nap_pid" 2>/dev/null; exit 0' TERM INT
      while :; do nap; done
    fi
    # When the load ended, which is the other end of every order a case reads out of the
    # action log: the line above says the load started. The subcommand is written again
    # because `$*` has lost it to the shift that read it.
    printf 'loadgen-end\t%s %s\n' "$cmd" "$*" >>"$FAKE_DIR/actions.log"
    ;;
  pg-statements)
    # The step's slowest statements and its lock waits. It reads until it is stopped and writes
    # its file then, which is what the real one does: it resets pg_stat_statements at its start,
    # samples pg_locks for the length of the step, and writes both arrays on TERM. They are
    # empty here -- what this suite proves is that a step runs it over its own database for the
    # length of its load and keeps what it wrote, never what Postgres answered.
    printf '%s\n' "$*" >>"$FAKE_DIR/pg-statements.log"
    pg_step=$(flag step)
    write_pg_statements() {
      printf '{"statements": [], "lock_waits": []}\n' >"$pg_step/pg-statements.json"
      exit 0
    }
    trap 'kill "$nap_pid" 2>/dev/null; write_pg_statements' TERM INT
    while :; do nap; done
    ;;
  pg-size)
    printf '%s\n' "$*" >>"$FAKE_DIR/pg-size.log"
    pg_step=$(flag step)
    case $(flag phase) in
      start) printf '{"start_bytes": 1048576}\n' >"$pg_step/pg-size.json" ;;
      end)
        # The end size is added to the file the start wrote, and a -phase end that finds none is
        # refused, as the real one is: a start size of 0 is no reading of a database.
        [ -f "$pg_step/pg-size.json" ] ||
          { printf 'fake pg-size: no %s to add an end size to\n' "$pg_step/pg-size.json" >&2; exit 1; }
        jq '.end_bytes = 2097152' "$pg_step/pg-size.json" >"$pg_step/pg-size.json.new" &&
          mv -- "$pg_step/pg-size.json.new" "$pg_step/pg-size.json"
        ;;
      *) printf 'fake pg-size: no -phase in %s\n' "$*" >&2; exit 2 ;;
    esac
    ;;
  cgroup-merge) printf '{"roles": []}\n' >"${args[0]}/cgroup.json" ;;
  cloudsql-cpu) printf '{"cores_mean": 1, "memory_bytes_mean": 4294967296}\n' >"$(flag step)/cloudsql-cpu.json" ;;
  tables) printf '# TABLES\n' >"${args[${#args[@]} - 1]}/TABLES.md" ;;
  curves)
    out=$(flag out)
    mkdir -p "$out"
    {
      printf 'step,factor,passes\n'
      while read -r d; do
        [ -n "$d" ] || continue
        name=${d##*/}
        verdict=true
        [ ! -f "$FAKE_DIR/pass/$name" ] || verdict=$(cat "$FAKE_DIR/pass/$name")
        printf '%s,0,%s\n' "$name" "$verdict"
      done < <(tail_dirs)
    } >"$out/curves.csv"
    n=0
    [ ! -f "$FAKE_DIR/curves-calls" ] || n=$(cat "$FAKE_DIR/curves-calls")
    n=$((n + 1))
    printf '%s\n' "$n" >"$FAKE_DIR/curves-calls"
    if [ -f "$FAKE_DIR/refine.$n" ]; then
      cp -- "$FAKE_DIR/refine.$n" "$out/refine.txt"
    else
      : >"$out/refine.txt"
    fi
    printf '# KNEES\n' >"$out/KNEES.md"
    ;;
  *) printf 'fake loadgen: no command %s\n' "$cmd" >&2; exit 2 ;;
esac
exit 0
EOF

printf '#!%s\n' "$BASH" >"$bin/sleep"
cat >>"$bin/sleep" <<'EOF'
# The fake sleep: it records the wait and returns at once, so a poll's naps cost the test no
# wall clock. No order a case reads rests on a wait of vm.sh's: the driver reads nothing of
# Dispatch, so every wait it makes is for something of its own to end.
set -u
printf 'sleep\t%s\n' "$*" >>"$FAKE_DIR/actions.log"
exit 0
EOF

cat >"$bin/pprof-tunnel" <<EOF
#!$BASH
REAL_SLEEP=$REAL_SLEEP
EOF
cat >>"$bin/pprof-tunnel" <<'EOF'
# The fake tunnel: what the deployment file's pprof_tunnel_command names, standing for
# `ssh -N -i <the run's key> -L <port>:127.0.0.1:<pprof port> <Dispatch's machine>` run on the
# load machine. It records its argv, says in FAKE_DIR/tunnel-up which port now answers and
# under which pid, and ends on TERM as ssh does. FAKE_DIR/tunnel-refuses makes it exit at once,
# as ssh does when the forward cannot be made (ExitOnForwardFailure) or that machine refuses
# the connection.
#
# It refuses the forward when the command names no -i, or names one that is not on this machine
# yet, in the words and the status ssh answers with: that is the one thing this fake has to
# have of the real ssh, because the deployment's own machines carry enable-oslogin and
# block-project-ssh-keys and the load machine has no ~/.ssh at all, so a tunnel command with no
# identity is refused `publickey` there and leaves no forward at all (dispatch://INFRA-988).
set -u
printf 'tunnel\t%s\n' "$*" >>"$FAKE_DIR/actions.log"
printf '%s\n' "$*" >>"$FAKE_DIR/tunnel.log"
forward="" identity="" target=""
while [ $# -gt 0 ]; do
  case $1 in
    -L) forward=$2; shift 2 ;;
    -i) identity=$2; shift 2 ;;
    -o | -F | -l | -p) shift 2 ;;
    -*) shift ;;
    *) target=$1; shift ;;
  esac
done
[ -n "$forward" ] || { echo 'fake tunnel: no -L forward' >&2; exit 2; }
if [ -z "$identity" ]; then
  printf '%s: Permission denied (publickey).\n' "${target:-the machine Dispatch runs on}" >&2
  exit 255
fi
if [ ! -r "$identity" ]; then
  printf 'Warning: Identity file %s not accessible: No such file or directory.\n' "$identity" >&2
  printf '%s: Permission denied (publickey).\n' "${target:-the machine Dispatch runs on}" >&2
  exit 255
fi
[ ! -f "$FAKE_DIR/tunnel-refuses" ] || exit 255
printf '%s %s\n' "$$" "${forward%%:*}" >"$FAKE_DIR/tunnel-up"
# The nap is in the background, as the comment on the fake loadgen's nap explains, so the
# TERM of tunnel_kill ends the tunnel at once, before the KILL that follows its checks.
nap=""
trap 'kill "$nap" 2>/dev/null; exit 0' TERM INT
while :; do
  "$REAL_SLEEP" 0.2 & nap=$!
  wait "$nap"
done
EOF

printf '#!%s\n' "$BASH" >"$bin/sudo"
cat >>"$bin/sudo" <<'EOF'
# The fake sudo: records the call and runs it here. This pod is not root and has no
# /mnt/stateful_partition, so a path under the stateful partition is made under FAKE_DIR/stateful
# instead; the log keeps the path vm.sh asked for, which is what the cases read.
set -u
printf 'sudo\t%s\t%s\n' "${FAKE_SSH_TARGET:-local}" "$*" >>"$FAKE_DIR/actions.log"
args=()
for a in "$@"; do
  case $a in
    /mnt/stateful_partition*) args+=("$FAKE_DIR/stateful${a#/mnt/stateful_partition}") ;;
    *) args+=("$a") ;;
  esac
done
exec "${args[@]}"
EOF

printf '#!%s\n' "$BASH" >"$bin/mount"
cat >>"$bin/mount" <<'EOF'
# The fake mount: a mount table of its own for each ssh target, under FAKE_DIR/mounts. With no
# argument it prints that target's table in the form mount itself prints it, `SRC on DIR type
# TYPE (OPTS)`; `--bind SRC DIR` adds a line and `-o remount,... SRC DIR` rewrites DIR's. A line
# carries the options the mount was given, less remount, bind and exec, as the kernel's own
# table does: exec is the absence of noexec. FAKE_DIR/mount-refuses makes every mounting call
# fail, as a VM whose stateful partition cannot be bound does, and FAKE_DIR/mount-noexec makes
# every mount noexec whatever it was asked for, which is a VM where the remount does not take.
set -u
printf 'mount\t%s\t%s\n' "${FAKE_SSH_TARGET:-local}" "$*" >>"$FAKE_DIR/actions.log"
[ -d "$FAKE_DIR/mounts" ] || mkdir -p "$FAKE_DIR/mounts"
table=$FAKE_DIR/mounts/${FAKE_SSH_TARGET:-local}
[ -f "$table" ] || : >"$table"
[ $# -gt 0 ] || { IFS= read -r -d '' answer <"$table"; printf '%s' "$answer"; exit 0; }
[ ! -f "$FAKE_DIR/mount-refuses" ] || { echo 'fake mount: operation not permitted' >&2; exit 32; }
opts="" args=()
while [ $# -gt 0 ]; do
  case $1 in
    -o) opts=$2; shift 2 ;;
    --) shift ;;
    -*) shift ;;
    *) args+=("$1"); shift ;;
  esac
done
[ ${#args[@]} -eq 2 ] || { echo "fake mount: no source and target in '$*'" >&2; exit 2; }
kept=rw
for o in ${opts//,/ }; do
  case $o in
    rw | remount | bind | exec) ;;
    *) kept="$kept,$o" ;;
  esac
done
[ ! -f "$FAKE_DIR/mount-noexec" ] || kept="$kept,noexec"
# The table less DIR's line, every other line kept as `grep -vF` keeps it, and the new line after
# them, written back in one go.
left=""
while IFS= read -r line || [ -n "$line" ]; do
  [[ $line == *" on ${args[1]} type "* ]] || left+=$line$'\n'
done <"$table"
printf '%s%s on %s type none (%s)\n' "$left" "${args[0]}" "${args[1]}" "$kept" >"$table"
exit 0
EOF

printf '#!%s\n' "$BASH" >"$bin/chown"
cat >>"$bin/chown" <<'EOF'
# The fake chown: records the call. This pod is not root and the directories a VM's file system
# stands for are its own already, so what a case reads is that up asked, and for which user.
set -u
printf 'chown\t%s\t%s\n' "${FAKE_SSH_TARGET:-local}" "$*" >>"$FAKE_DIR/actions.log"
exit 0
EOF

chmod +x "$bin"/*
export PATH="$bin:$PATH"

# ---- the deployment the fakes stand for ---------------------------------------------------------

readonly remote=$tmp/remote
readonly dispatch_image=europe-docker.pkg.dev/p/r/envoy@sha256:1111111111111111111111111111111111111111111111111111111111111111
readonly listener_image=europe-docker.pkg.dev/p/r/listener@sha256:2222222222222222222222222222222222222222222222222222222222222222
readonly proxy_image=gcr.io/cloud-sql-connectors/cloud-sql-proxy@sha256:3333333333333333333333333333333333333333333333333333333333333333
readonly nats_image=mirror.gcr.io/library/nats@sha256:4444444444444444444444444444444444444444444444444444444444444444

readonly config=$tmp/deployment.json
readonly tunnel_port=16161
# The OS Login account the deployment file names, the POSIX user its login profile gives and
# the ssh target each machine is then reached at. Every one of them is this test's own: the
# fake curl answers the mint, the import and the profile, and the fake ssh runs what it is
# given here.
readonly login_account=lt-oslogin@example-project.iam.gserviceaccount.com
readonly oslogin_user=sa_101234567890123456789
readonly app_target=$oslogin_user@10.138.0.21
readonly gen_target=$oslogin_user@10.138.0.22
readonly nats_target=$oslogin_user@10.138.0.23
jq -n --arg remote "$remote" --arg loadgen "$bin/loadgen" --arg tunnel "$bin/pprof-tunnel" \
  --argjson tunnel_port "$tunnel_port" --arg account "$login_account" \
  --arg dispatch "$dispatch_image" --arg listener "$listener_image" \
  --arg proxy "$proxy_image" --arg nats "$nats_image" '{
  project: "example-project", zone: "us-west1-a",
  token_url: "http://metadata.example/token",
  sqladmin: "https://sqladmin.googleapis.com",
  compute: "https://compute.googleapis.com",
  iamcredentials: "https://iamcredentials.googleapis.com",
  oslogin: "https://oslogin.googleapis.com",
  login_service_account: $account,
  dispatch_service_account: "lt-dispatch@example-project.iam.gserviceaccount.com",
  vms: {
    app: {host: "10.138.0.21", instance: "lt-app"},
    generator: {host: "10.138.0.22", instance: "lt-gen"},
    nats: {host: "10.138.0.23", instance: "lt-nats"}
  },
  load_vm: "generator",
  containers: {
    dispatch: "app", "auth-proxy": "app", "dispatch-listener": "app",
    nats: "nats", "hub-listener": "nats",
    "load-listener-1": "generator", "load-listener-2": "generator",
    "load-listener-3": "generator", "load-listener-4": "generator"
  },
  cloudsql: {
    instance: "lt-db", connection_name: "example-project:us-west1:lt-db",
    host: "10.139.0.3", port: 5432, user: "dispatch", password: "pg-secret",
    database: "dispatch", template: "dispatch_seed", sslmode: "require", vcpus: 16,
    expect: {databaseVersion: "POSTGRES_18", "settings.edition": "ENTERPRISE",
      "settings.tier": "db-custom-16-61440", "settings.availabilityType": "REGIONAL"}
  },
  images: {dispatch: $dispatch, listener: $listener, proxy: $proxy, nats: $nats},
  pprof_tunnel_command: $tunnel,
  ports: {dispatch: 8766, pprof: 6060, pprof_tunnel: $tunnel_port, proxy: 5432, listener: 9020,
    hub_listener: 9030, nats: 4222, nats_monitor: 8222, stub_embed: 8443,
    load_listeners: [9021, 9022, 9023, 9024]},
  secrets: {dispatch_token: "dispatch-secret", listener_token: "listener-secret",
    embed_key: "embed-secret"},
  paths: {remote_root: ($remote + "/app"), remote_work: ($remote + "/work"),
    nats_store: ($remote + "/app/nats"), cert: ($remote + "/app/stub-embed.pem"),
    remote_loadgen: ($remote + "/app/loadgen"), loadgen: $loadgen},
  production_addresses: ["10.139.0.2:5432", "10.138.0.10:4222"]
}' >"$config"

write_fixtures() {
  jq -n '{databaseVersion: "POSTGRES_18",
    settings: {edition: "ENTERPRISE", tier: "db-custom-16-61440", availabilityType: "REGIONAL"}}' >"$fake/cloudsql.json"
  local name
  for name in lt-app lt-gen lt-nats; do
    # The Compute API answers maxRunDuration as an object, never as the duration string it takes
    # on the way in, which is why vm.sh reads its seconds.
    jq -n --arg n "$name" '{name: $n, status: "RUNNING",
      scheduling: {automaticRestart: false, maxRunDuration: {seconds: "259200", nanos: 0}}}' >"$fake/compute-$name.json"
  done
  jq -n --arg u "$oslogin_user" '{posixAccounts: [{username: $u, uid: 1000}]}' >"$fake/loginprofile.json"
  # Dispatch's /healthz body, as stack.sh's dispatch_healthy reads it: it carries no `status`.
  printf '{"ok": true, "nats": true, "schema_version": 1337}\n' >"$fake/healthz"
  printf '6060\n' >"$fake/pprof-port"
}

reset_fake() {
  rm -rf -- "$fake" "$tmp/root" "$remote"
  mkdir -p "$fake/db" "$fake/sessions" "$fake/nc" "$fake/pass" "$tmp/root" "$remote"
  : >"$fake/actions.log"
  write_fixtures
}

# run_vm ARGS: vm.sh ARGS, its output in $tmp/out and its status in RC.
run_vm() {
  set +e
  bash "$vm" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

# run_dir: the directory of the run that up started.
run_dir() { printf '%s/%s\n' "$LOADTEST_VM_ROOT" "$(cat "$LOADTEST_VM_ROOT/current")"; }

# grep_first ARG...: the first line of what `grep ARG...` prints, and nothing at all when it
# matches nothing. It is here because a grep whose output is piped into a `head -n1` is a
# hazard under the pipefail this suite sets: head leaves the pipe as soon as it has its line,
# the grep behind it is killed by SIGPIPE while it still has output to write, and the suite
# ends on a broken pipe with no word of the assertion it was in the middle of. Reading grep's
# output whole and taking the first line of it afterwards leaves no reader that stops early,
# and nothing here is big enough for the reading to cost anything. The `|| true` is
# the other half of the same answer: grep exits 1 when it matches nothing, which is an answer
# here and not a failure.
grep_first() {
  local out
  out=$(grep "$@" || true)
  printf '%s\n' "${out%%$'\n'*}"
}

# line_at PATTERN: the first line of the action log that matches PATTERN, by number, and empty
# when nothing matches.
line_at() {
  local hit
  hit=$(grep_first -n -- "$1" "$fake/actions.log")
  printf '%s\n' "${hit%%:*}"
}

seeded_run() {
  printf '{"finished": "2026-11-03T00:00:00Z"}\n' >"$(run_dir)/seed.json"
  : >"$fake/db/dispatch_seed"
}

# credential_read CMD FLAG: the path, the mode and the content of the file the loadgen
# subcommand CMD read FLAG from, as they were at the moment it read them (credentials.log).
credential_read() {
  awk -F'\t' -v c="$1" -v f="$2" '$1 == c && $2 == f { print $3 "\t" $4 "\t" $5; exit }' "$fake/credentials.log"
}

# restore_up: the state one `vm.sh up --config "$config"` leaves, put back -- the fakes' directory,
# the run root, the machines' directories and that up's output in $tmp/out -- with RC 0, for a case
# that reads what follows an up rather than the up itself. Its first call in a part makes the copy,
# $tmp/snap, from one real up, and every call, that first one too, removes the three trees and
# copies them back from it. The copy is made inside the part's own process, under that part's own
# $tmp and umask, so its absolute paths are the part's own and its modes are the ones the part's
# own up would leave.
#
# What it leaves out is the stub embedder that up started. The fake stub serves while $FAKE_DIR
# exists and $FAKE_DIR/stub-port names its pid (the fake `loadgen stub-embed`), and vm.sh's
# stub_embed_stop TERMs the pid in stub-embed.pid: a copy that named a live stub would race it
# across each restore's removal and copy, and a copy that named an ended one would have a later
# down or second up signal whatever process holds that pid then. So the copy is made once that
# stub has ended, its own release having removed stub-port, and with the pid file emptied: a
# restored deployment has no stub running, stub_embed_stop signals no one, and a new stub claims
# the port at its first check. The stub is a process this test started, so the wait for its end
# reads its /proc entry by its pid rather than looking for it with ps or pgrep (docs/testing.md);
# a zombie, state Z there, has exited and waits only for its parent to reap it.
restore_up() {
  local pid stat state waited=0
  if [ ! -d "$tmp/snap" ]; then
    reset_fake
    run_vm up --config "$config"
    ((RC == 0)) || fail "the up whose state restore_up copies for this part failed: see the output above"
    pid=$(cat "$remote/work/stub-embed.pid")
    [[ $pid =~ ^[0-9]+$ ]] ||
      fail "the up restore_up copies recorded no stub embedder pid in $remote/work/stub-embed.pid: '$pid'"
    kill -TERM "$pid" 2>/dev/null || true
    while :; do
      stat=""
      read -r stat 2>/dev/null <"/proc/$pid/stat" || true
      state=${stat##*") "}
      [ -n "$stat" ] && [ "${state%% *}" != Z ] || break
      ((waited < 200)) ||
        fail "the stub embedder of the up restore_up copies, pid $pid, was still running 10 s after its TERM"
      "$REAL_SLEEP" 0.05
      waited=$((waited + 1))
    done
    [ ! -e "$fake/stub-port" ] ||
      fail "the stub embedder of the up restore_up copies, pid $pid, ended and left $fake/stub-port, which its release removes"
    : >"$remote/work/stub-embed.pid"
    mkdir -- "$tmp/snap"
    cp -a -- "$fake" "$tmp/root" "$remote" "$tmp/out" "$tmp/snap/"
  fi
  rm -rf -- "$fake" "$tmp/root" "$remote"
  cp -a -- "$tmp/snap/fake" "$tmp/snap/root" "$tmp/snap/remote" "$tmp/snap/out" "$tmp/"
  RC=0
}

# Part check-reset: credential redaction in check's output.
part_check_reset() {
# ---- (d) and (e) check ----------------------------------------------------------------------------

restore_up
run_vm check --config "$config"
((RC == 0)) || fail "check failed on a deployment that matches the specification"
grep -q '^| check | expected | found | ok |$' "$tmp/out" || fail "check printed no table header"
grep -q '^| dispatch name cpu memory image (app VM) | /dispatch 16000000000 34359738368 .* | /dispatch 16000000000 34359738368 .* | yes |$' "$tmp/out" ||
  fail "check does not print Dispatch's expected CPU and memory beside what it found"
grep -q '^| dispatch network mode | host | host | yes |$' "$tmp/out" ||
  fail "check does not read back Dispatch's host networking"
grep -q '^| cloudsql databaseVersion | POSTGRES_18 | POSTGRES_18 | yes |$' "$tmp/out" ||
  fail "check does not read the instance's own settings from the Cloud SQL Admin API"
grep -q '^| cloudsql settings.tier | db-custom-16-61440 | db-custom-16-61440 | yes |$' "$tmp/out" ||
  fail "check does not read the instance's tier"
grep -q '^| app VM scheduling.maxRunDuration seconds | 259200 | 259200 | yes |$' "$tmp/out" ||
  fail "check does not read each VM's run-time limit from the Compute API"
grep -q '^| app VM to production 10.139.0.2:5432 | refused | refused | yes |$' "$tmp/out" ||
  fail "check does not prove each production address refused from each VM"
grep -q '^| generator VM to production 10.138.0.10:4222 | refused | refused | yes |$' "$tmp/out" ||
  fail "check does not try every production address from the generator VM"
grep -q '^| dispatch env DISPATCH_IDENTITY | DISPATCH_IDENTITY=header:X-Dispatch-User | DISPATCH_IDENTITY=header:X-Dispatch-User | yes |$' "$tmp/out" ||
  fail "check does not read back Dispatch's identity setting"
grep -q '^| dispatch env DISPATCH_AZURE_EMBED_ENDPOINT | DISPATCH_AZURE_EMBED_ENDPOINT=https://10.138.0.22:8443 | .* | yes |$' "$tmp/out" ||
  fail "check does not read back Dispatch's embedder endpoint"
grep -q '^| dispatch env DISPATCH_AGENT_TOKEN | set | set | yes |$' "$tmp/out" ||
  fail "check does not prove the agent token set"
grep -q 'dispatch-secret\|listener-secret\|embed-secret\|pg-secret' "$tmp/out" &&
  fail "check printed a credential in its table"
pass "check prints expected beside found for the containers, the instance, the run-time limit, the endpoints and the production addresses, and prints no credential"

}

# Part tunnel: private-key handling and host-key verification.
part_tunnel() {
# The tunnel's identity (dispatch://INFRA-988). The tunnel is an ssh the generator VM runs
# itself, and the only key those machines accept is the run's own OS Login key, which is made
# on this pod: the load machine has no ~/.ssh at all. The first rehearsal on the deployment
# refused all four steps for exactly that -- `Permission denied (publickey)` in
# pprof-tunnel.log there, no forward left under ExitOnForwardFailure, and the probe timing out
# -- while up and check stayed green, because no row of check's table reads the tunnel. So this
# case reads the recorded commands: the tunnel's ssh names an identity file, that file was put
# on the load machine before the tunnel was started, at mode 600 and holding the run's own key,
# the host key goes into a known_hosts of the run's own there rather than checking being turned
# off, and down takes the key away again. The fake tunnel refuses a forward whose command names
# no -i, in the words that ssh refused it with, so a tunnel that goes back to naming none
# refuses every step of this suite too.
restore_up
seeded_run
: >"$fake/actions.log"
run_vm step --config "$config" 1x 1 --duration 10m
((RC == 0)) || fail "the step of the tunnel identity case failed: see the output above"

tunnel_argv=$(tail -n1 "$fake/tunnel.log")
identity=$(awk '{ for (i = 1; i < NF; i++) if ($i == "-i") { print $(i + 1); exit } }' <<<"$tunnel_argv")
[ -n "$identity" ] ||
  fail "the step's tunnel names no identity file, so the generator's own ssh has no key to open it with: $tunnel_argv"
run_secrets=$remote/work/runs/$(cat "$LOADTEST_VM_ROOT/current")
case $identity in
  "$run_secrets"/*) ;;
  *) fail "the tunnel's identity $identity is no file under the run's own directory on the load machine ($run_secrets), so down would not remove it" ;;
esac
[ -f "$identity" ] || fail "the tunnel names the identity $identity and no such file is on the load machine"
[ "$(stat -c %a "$identity")" = 600 ] ||
  fail "the tunnel's identity on the load machine is mode $(stat -c %a "$identity"), not 600"
cmp -s "$(run_dir)/oslogin" "$identity" ||
  fail "the identity the tunnel names is not the run's own OS Login private key ($(wc -c <"$identity") bytes there, $(wc -c <"$(run_dir)/oslogin") here)"
# The key itself reached that machine over ssh's standard input, as every other credential of
# it does: its path is an argument of the put and of the tunnel -- a path is no credential --
# but no line of the key is an argument of anything. A line number is all a failure here
# prints, since the line it names holds the key.
grep -v '^$' "$(run_dir)/oslogin" >"$tmp/key-lines"
key_hit=$(grep_first -nFf "$tmp/key-lines" "$fake/ssh.log")
[ -z "$key_hit" ] ||
  fail "a line of the run's OS Login key reached a command line (ssh.log line ${key_hit%%:*})"

# It was put there before the tunnel was started: put_file's own remote command is the one that
# writes beside its target and renames it on, and its last two words are the path and the mode.
put_at=$(awk -F'\t' -v p=" $identity 600" '$1 == "ssh" && index($3, "cat >\"$1.new\"") > 0 && index($3, p) > 0 { print NR; exit }' "$fake/actions.log")
tunnel_at=$(line_at '^tunnel	')
[ -n "$put_at" ] || fail "no put_file wrote the tunnel's identity $identity on the load machine"
[ -n "$tunnel_at" ] && ((put_at < tunnel_at)) ||
  fail "the tunnel's identity was put on the load machine at line ${put_at} and the tunnel started at line ${tunnel_at:-none}: the key must be there before the ssh that reads it"

# The host key of the machine the forward reaches is taken into a known_hosts of the run's own
# on the load machine, under accept-new, as every ssh of this run takes one; checking it off
# would trust whatever answers that address.
[[ $tunnel_argv == *"-o StrictHostKeyChecking=accept-new"* && $tunnel_argv == *"-o UserKnownHostsFile=$run_secrets/known_hosts"* ]] ||
  fail "the tunnel's ssh does not take the host key into the run's own known_hosts on the load machine under accept-new: $tunnel_argv"
[[ $tunnel_argv == *"StrictHostKeyChecking=no"* || $tunnel_argv == *"UserKnownHostsFile=/dev/null"* ]] &&
  fail "the tunnel's ssh turns host-key checking off rather than trusting the run's own known_hosts: $tunnel_argv"
# BatchMode and ExitOnForwardFailure are the deployment file's own words, and this test's file
# names the fake above instead, so they are read where a real deployment gets them: the default
# vm.sh gives a file that names no command. Without the first that ssh waits on a passphrase
# prompt nobody answers; without the second a forward it cannot make leaves a tunnel that
# answers nothing.
default_tunnel=$(grep -m1 '^PPROF_TUNNEL_COMMAND_DEFAULT=' "$vm")
[[ $default_tunnel == *"-o BatchMode=yes"* && $default_tunnel == *"-o ExitOnForwardFailure=yes"* ]] ||
  fail "vm.sh's default pprof_tunnel_command lost BatchMode or ExitOnForwardFailure: ${default_tunnel:-no PPROF_TUNNEL_COMMAND_DEFAULT in $vm}"

# And down takes the key away with every other credential of the run: a key that reaches all
# three machines is the last thing to leave on a disk that outlives the deployment.
run_vm down --config "$config"
((RC == 0)) || fail "down failed after the tunnel identity case: see the output above"
[ ! -e "$identity" ] ||
  fail "down left the run's OS Login private key on the load machine: $identity"
[ ! -e "$run_secrets" ] ||
  fail "down left the run's own directory on the load machine: $(ls -A "$run_secrets" | tr '\n' ' ')"
pass "the step's tunnel presents the run's own OS Login key, put on the load machine at mode 600 before the tunnel started and removed from it by down, and takes the host key into the run's own known_hosts there"
}

# Part oslogin: section (s).
part_oslogin() {
# ---- (s) every ssh is OS Login's ------------------------------------------------------------

# The machines carry enable-oslogin and block-project-ssh-keys and this pod's identity has no
# POSIX profile, so vm.sh mints a token for the deployment's login service account, imports the
# run's own key for it and reads the POSIX user it was given, before its first ssh.
reset_fake
run_vm up --config "$config"
((RC == 0)) || fail "up failed before the OS Login cases: see the output above"

key=$(run_dir)/oslogin
[ -f "$key" ] && [ -f "$key.pub" ] || fail "up made no keypair in the run directory"
[ "$(stat -c %a "$key")" = 600 ] || fail "the run's private key is mode $(stat -c %a "$key"), not 600"
grep -q -- "-F /dev/null -i $key .* $app_target " "$fake/ssh.log" ||
  fail "up's ssh does not run as the OS Login user with the run's own key: $(head -n1 "$fake/ssh.log")"
others=$(grep -v -- "-i $key " "$fake/ssh.log" || true)
[ -z "$others" ] ||
  fail "an ssh of this run ran without the run's own key: ${others%%$'\n'*}"
# The tunnel's own ssh is the deployment file's command, run on the load machine, so it carries
# no key of this pod's: ssh.log holds this script's own ssh calls alone.
pass "every ssh of the run goes as the user the login profile named, with the key the run made and no ssh config of this pod's"


! grep -rqF 'minted-token' "$(run_dir)" ||
  fail "the minted access token was written into a file the run keeps: $(grep_first -rlF 'minted-token' "$(run_dir)")"
! grep -qF 'minted-token' "$fake/curl.argv" ||
  fail "the minted access token reached a curl command line, where any process on this pod can read it"
! grep -qF 'minted-token' "$fake/actions.log" || fail "the minted access token reached the action log"
pass "the minted token reaches no command line and no file the run keeps"

# A refusal of any of the three steps refuses up by name, with nothing started.
for step in mint import profile; do
  reset_fake
  : >"$fake/$step-refuses"
  run_vm up --config "$config"
  ((RC != 0)) || fail "up ran although the OS Login $step was refused"
  case $step in
    mint) want='OS Login step 1 of 4' ;;
    import) want='OS Login step 2 of 4' ;;
    profile) want='OS Login step 3 of 4' ;;
  esac
  grep -q "$want" "$tmp/out" || fail "up's refusal does not say which OS Login step failed: $(cat "$tmp/out")"
  grep -q '403\|400\|404' "$tmp/out" || fail "up's refusal does not say what the endpoint answered: $(cat "$tmp/out")"
  grep -q 'ssh	' "$fake/actions.log" && fail "up reached a machine although the OS Login $step was refused"
  [ ! -s "$fake/docker.log" ] || fail "up started a container although the OS Login $step was refused"
  rm -f "$fake/$step-refuses"
done
pass "a refusal of the mint, the import or the login profile refuses up by name, naming the step and the answer, with nothing started"

reset_fake
jq '.posixAccounts = []' "$fake/loginprofile.json" >"$tmp/j" && mv "$tmp/j" "$fake/loginprofile.json"
run_vm up --config "$config"
((RC != 0)) || fail "up ran although the login profile gave no POSIX account"
grep -q 'no POSIX account, so there is no user to ssh as' "$tmp/out" ||
  fail "up's refusal does not say that the login profile holds no POSIX user: $(cat "$tmp/out")"
[ ! -s "$fake/docker.log" ] || fail "up started a container although there is no user to ssh as"
pass "a login profile with no POSIX account refuses up by name, with nothing started"

}

# Part example: private names and credentials stay placeholders.
part_example() {
readonly example=$here/deployment.example.json

# ---- (q) the example names nothing of a real deployment ------------------------------------------

jq -e . "$example" >/dev/null || fail "deployment.example.json is not valid JSON"

# This repository is public, so every machine the example names is a placeholder: an address in
# RFC 1918 or on the loopback, a host that is one of the public Google endpoints vm.sh defaults
# to, an instance of the lt- register, a login service account of that register too, an image
# digest that is one character repeated, and a credential that is the placeholder "...".
while read -r address; do
  [[ $address =~ ^(10\.|172\.(1[6-9]|2[0-9]|3[01])\.|192\.168\.|127\.) ]] ||
    fail "deployment.example.json names the address $address, which is neither RFC 1918 nor loopback"
done < <(grep -oE '[0-9]+(\.[0-9]+){3}' "$example")

while read -r host; do
  case $host in
    10.* | 127.* | metadata.google.internal | sqladmin.googleapis.com | compute.googleapis.com | iamcredentials.googleapis.com | oslogin.googleapis.com) ;;
    *) fail "deployment.example.json reaches the host $host, which is no placeholder and no public Google endpoint" ;;
  esac
done < <(grep -oE '"[a-z]+://[^/"]+' "$example" | sed -E 's|^.*://||; s|^.*@||; s|:[0-9]+$||')

while read -r instance; do
  [[ $instance =~ ^lt-[a-z0-9-]+$ ]] ||
    fail "deployment.example.json names the instance $instance, which is not of the placeholder lt- register"
done < <(jq -r '(.vms[].instance, .cloudsql.instance)' "$example")

account=$(jq -r .login_service_account "$example")
[[ $account =~ ^lt-[a-z0-9-]+@[a-z0-9-]+\.iam\.gserviceaccount\.com$ ]] ||
  fail "deployment.example.json names the login service account $account, which is not of the placeholder lt- register"

while read -r image; do
  digest=${image##*@sha256:}
  [ "${#digest}" = 64 ] && [ -z "${digest//${digest:0:1}/}" ] ||
    fail "deployment.example.json gives the image $image, whose digest is not one repeated character, so it reads as a real one"
done < <(jq -r '.images[]' "$example")

while read -r secret; do
  [ "$secret" = "..." ] ||
    fail "deployment.example.json holds '$secret' where a credential goes; the placeholder is \"...\""
done < <(jq -r '(.secrets[], .cloudsql.password)' "$example")
pass "deployment.example.json is valid JSON and names no routable address, no real machine and no credential"

}

# Part defects-credentials: SSH trust and credential handling.
part_defects_credentials() {
reset_fake
run_vm up --config "$config"
((RC == 0)) || fail "up failed before the credential cases: see the output above"

# 2. ssh_cmd takes each machine's host key into a file of the run's own under accept-new: these
# machines are made by a merge and this pod has never met them, so there is no key to have known
# beforehand and the pod's own known_hosts must not decide what the run trusts.
grep -q -- "-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$(run_dir)/known_hosts $app_target " "$fake/ssh.log" ||
  fail "up's ssh does not take the machines' host keys into the run's own known_hosts: $(head -n1 "$fake/ssh.log")"
pod_hosts=$(grep -v -- "-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$tmp/root/" "$fake/ssh.log" || true)
[ -z "$pod_hosts" ] ||
  fail "an ssh ran under this pod's own host keys: $(grep_first -v -- "UserKnownHostsFile=$tmp/root/" "$fake/ssh.log")"
pass "every ssh accepts a new host key into the run's own known_hosts file and reads no other"

# ---- (u) no credential of the deployment reaches a command line ----------------------------

# dispatch://INFRA-988. Driving this script against the deployment showed its secrets -- the
# agent token, the listener's token and the Postgres URL with its password -- in the argv of
# `loadgen` on the load machine and of the ssh that carried it there, where `ps -eo args` hands
# them to anything that can list processes on either machine; the embedder's api-key and the
# seed's own phases followed, the key for the whole life of the deployment. Every one of them
# goes in a file of mode 600 now, and loadgen reads it with the -…-file form of its flag
# (guard.go's readCredentials). A command that runs on the load machine reads its file from the
# run's own directory there, written over ssh's standard input (put_file); the seed's phases run
# on this pod and read theirs from the run's directory here, which is removed when the seed
# ends. psql is given a URL with no password in it and takes the password from a passfile.
#
# What this case reads is every argv the fakes record: ssh.log holds each ssh whole, and what
# follows the target is what the machine ran, so that is the machine's own process table too;
# docker.log each docker call, psql.argv each psql call, and loadgen.log every loadgen this pod
# or a machine ran. No credential of the deployment is allowed in any of them: this case runs an
# up, the whole seed and a step, so every command of a deployment's life is in those logs, and
# credentials.log says what each command read its credential file from while it ran.

reset_fake
run_vm up --config "$config"
((RC == 0)) || fail "up failed before the credential case"
run_vm seed --config "$config" --embed-timeout 8h
((RC == 0)) || fail "the seed of the credential case failed: see the output above"
run_vm step --config "$config" 1x 1 --duration 10m
((RC == 0)) || fail "the step of the credential case failed: see the output above"

argv_logs=("$fake/ssh.log" "$fake/docker.log" "$fake/psql.argv" "$fake/loadgen.log")
for log in "${argv_logs[@]}"; do
  [ -s "$log" ] || fail "no fake wrote $log, so this case proves nothing of the commands it records"
done
# The deployment's credentials, each by name, read out of the deployment file itself.
credentials() {
  jq -r '{"agent token": .secrets.dispatch_token, "listener token": .secrets.listener_token,
    "embedder key": .secrets.embed_key, "database password": .cloudsql.password} |
    to_entries[] | "\(.key)\t\(.value)"' "$config"
}
while IFS=$'\t' read -r name value; do
  for log in "${argv_logs[@]}"; do
    ! grep -qF -- "$value" "$log" ||
      fail "the deployment's $name reached a command line (${log##*/}): $(grep -m1 -F -- "$value" "$log")"
  done
  ! grep -rqF -- "$value" "$(run_dir)" ||
    fail "the deployment's $name reached a file the run keeps: $(grep_first -rlF -- "$value" "$(run_dir)")"
done < <(credentials)
pass "no token, no api-key and no password of the deployment reaches the command line of an ssh, a docker, a psql or a loadgen of an up, a seed and a step, or a file the run keeps"

# The run works all the same: each credential reached the load machine in a file of its own, and
# loadgen was given that file.
run_secrets=$remote/work/runs/$(cat "$LOADTEST_VM_ROOT/current")
line=$(tail -n1 "$fake/loadgen-run.log")
while IFS=$'\t' read -r flag file value; do
  [[ $line == *"$flag $run_secrets/$file"* ]] ||
    fail "step's loadgen run has no '$flag $run_secrets/$file': $line"
  [ -f "$run_secrets/$file" ] || fail "the run wrote no $run_secrets/$file on the load machine"
  [ "$(cat "$run_secrets/$file")" = "$value" ] ||
    fail "$run_secrets/$file holds '$(cat "$run_secrets/$file")', not the deployment file's own value"
  [ "$(stat -c %a "$run_secrets/$file")" = 600 ] ||
    fail "$run_secrets/$file is mode $(stat -c %a "$run_secrets/$file") on the load machine, not 600"
done <<EOF
-token-file	dispatch-token	dispatch-secret
-listener-token-file	listener-token	listener-secret
-pg-file	pg-url	postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require
EOF
for flag in -token -listener-token -pg; do
  [[ " $line " != *" $flag "* ]] ||
    fail "step's loadgen run still gives $flag as a value: $line"
done
pass "step gives loadgen each credential in a file of mode 600 under the run's own directory on the load machine"

# psql is given the instance's password in a passfile of mode 600, and one for every call it
# made: a call without one would reach the instance as the login's own user and fail there.
calls=$(grep -c . "$fake/psql.argv" || true)
((calls > 0)) || fail "the credential case ran no psql"
[ "$(grep -c . "$fake/psql.passfile")" = "$calls" ] ||
  fail "$calls psql calls, $(grep -c . "$fake/psql.passfile") of them with a PGPASSFILE"
[ "$(awk '$2 != 600' "$fake/psql.passfile" | wc -l)" = 0 ] ||
  fail "a psql call read a passfile that is not mode 600: $(awk '$2 != 600' "$fake/psql.passfile" | head -n1)"
passfile=$(awk 'NR == 1 {print $1}' "$fake/psql.passfile")
[ ! -e "$passfile" ] || fail "the passfile $passfile is still on this pod after the call that read it"
pass "psql takes the instance's password from a passfile of mode 600, written for the call and removed with it"

# The embedder's key has a file form now, so the stub embedder takes it like every other
# credential of the load machine: a key given as -key would be in the stub's argv, and in the
# ssh's, for as long as the deployment stands.
embed_key=$(jq -r '.secrets.embed_key' "$config")
IFS=$'\t' read -r path mode content < <(credential_read stub-embed -key-file) || true
[ -n "${path:-}" ] || fail "the stub embedder was given no -key-file: $(grep_first 'stub-embed' "$fake/loadgen.log")"
[ "$path" = "$run_secrets/embed-key" ] ||
  fail "the stub embedder read its key from $path, not from the run's own directory on the load machine ($run_secrets/embed-key)"
[ "$content" = "$embed_key" ] || fail "$path held '$content', not the deployment file's own embedder key"
[ "$mode" = 600 ] || fail "$path is mode $mode on the load machine, not 600"
grep -q -- 'stub-embed -key ' "$fake/loadgen.log" &&
  fail "the stub embedder still takes its key as a value: $(grep -m1 -- 'stub-embed' "$fake/loadgen.log")"
pass "the stub embedder reads its api-key from a file of mode 600 on the load machine"

# The seed's own phases run on this pod, so each reads its credential from a file of mode 600
# under the run's directory here, and every one of those files is gone once the seed has ended:
# the run directory is what this pod keeps of the run.
pg_url=postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require
while IFS=$'\t' read -r phase flag want; do
  IFS=$'\t' read -r path mode content < <(credential_read "$phase" "$flag") || true
  [ -n "${path:-}" ] || fail "the seed's $phase phase was given no $flag: $(grep -m1 -- "$phase" "$fake/loadgen.log")"
  [[ $path == "$(run_dir)"/* ]] ||
    fail "$phase read $flag from $path, which is not under the run's own directory on this pod"
  [ "$content" = "$want" ] || fail "$phase's $flag held '$content', not the deployment file's own value"
  [ "$mode" = 600 ] || fail "$phase's $flag ($path) is mode $mode, not 600"
  [ ! -e "$path" ] || fail "$path is still on this pod after the seed that wrote it"
done <<EOF
loop-seed-check	-pg-file	$pg_url
loop-seed-export	-pg-file	$pg_url
seed-finish	-pg-file	$pg_url
seed-finish	-token-file	dispatch-secret
EOF
pass "the seed's own phases read their credentials from files of mode 600 under the run's directory on this pod, each removed when the seed ends"

# down removes the run's credential files from the load machine and says so: a deployment that
# is turned off should leave no token, no key and no database password on a disk that outlives
# it. The containers' environment files are the machines' own and stay with them.
[ -d "$run_secrets" ] || fail "the run wrote no credential directory on the load machine before down"
run_vm down --config "$config"
((RC == 0)) || fail "down failed after the credential case: see the output above"
[ ! -e "$run_secrets" ] ||
  fail "down left the run's credential files on the load machine: $(ls -A "$run_secrets" | tr '\n' ' ')"
grep -q "credential files are removed from the $(jq -r .load_vm "$config") VM" "$tmp/out" ||
  fail "down does not say that it removed the run's credential files: $(cat "$tmp/out")"
while IFS=$'\t' read -r name value; do
  ! grep -rqF -- "$value" "$remote/work" ||
    fail "down left the deployment's $name on the load machine: $(grep_first -rlF -- "$value" "$remote/work")"
done < <(credentials)
pass "down removes the run's credential files from the load machine, leaving none of its credentials there, and says it did"
}

# Part modes-store: credential files are readable only by their intended reader.
part_modes_store() {
# ---- (v) every file up puts on a machine is at the mode its own reader needs ----------------

# dispatch://INFRA-988. put_file wrote every file at mode 600, which is what a credential needs
# and the opposite of what the one file a container reads off the machine's own disk needs: the
# stub embedder's certificate. A container runs as a user of its own, not as the ssh user this
# script writes as, so SSL_CERT_FILE named Dispatch a file its process could not open; Go then
# trusted nothing and answered every embedding `tls: bad certificate` -- 12,412 of them on the
# deployment, with the whole seed's embedding gate hanging on it -- while the certificate itself
# was correct in every other way. The local stack cannot show this at all: there Dispatch runs
# as the user that writes the file.
#
# So this case reads the mode of every file up puts on a machine off the file itself, never off
# the arguments put_file was given, and holds each to what its own reader needs. A later change
# of how the mode is applied -- a umask, a chmod somewhere else, a copy that drops it -- still
# fails this case when what lands on the machine is wrong.

reset_fake
# The machines' own umask, which this pod stands in for: Container-Optimized OS gives the ssh
# user 022, and the mode of what up makes with a plain mkdir rather than with put_file follows
# the shell its ssh ran in, not this test's caller.
saved_umask=$(umask)
umask 022
run_vm up --config "$config"
umask "$saved_umask"
((RC == 0)) || fail "up failed before the file mode case: see the output above"
run_secrets=$remote/work/runs/$(cat "$LOADTEST_VM_ROOT/current")

# reader_mode PATH: the mode PATH's reader needs and who that reader is, tab separated; empty
# for a path this case knows nothing of, which is a file up has learnt to put since and whose
# reader nobody has named.
reader_mode() {
  case $1 in
    "$remote/app/stub-embed.pem")
      printf '644\tthe Dispatch container, as its own user, through SSL_CERT_FILE: at 600 it opens nothing, trusts nothing, and answers every embedding tls: bad certificate\n'
      ;;
    "$remote/app/loadgen")
      printf '755\tthe load machine, which executes it\n'
      ;;
    "$remote"/app/env/*.env)
      printf '600\tdocker, as root, before the container starts, which is why a credential needs nothing looser\n'
      ;;
    "$run_secrets"/*)
      printf '600\tthe command on the load machine that is given it as a -…-file flag, running as the ssh user that wrote it\n'
      ;;
  esac
}

# Every file up put on a machine, its machine and its path, out of the action log: put_file's
# own remote command is the one that writes beside its target and renames it on. The mode it
# was given is the last word of that command and this case reads none of it; what it reads is
# the file.
put_files=$(awk -F'\t' '$1 == "ssh" && index($3, "cat >\"$1.new\"") > 0 {
    n = split($3, a, " ")
    print $2 "\t" a[n - 1]
  }' "$fake/actions.log" | sort -u)
[ -n "$put_files" ] || fail "up put no file on any machine, so this case proves nothing"
while IFS=$'\t' read -r target path; do
  want=$(reader_mode "$path")
  [ -n "$want" ] ||
    fail "up puts $path on the $target machine and this case names no reader of it: say which reader needs which mode, as the certificate's defect was the mode of a file nobody had asked that of"
  reader=${want#*$'\t'} want=${want%%$'\t'*}
  [ -f "$path" ] || fail "up put $path on the $target machine and no such file is there"
  mode=$(stat -c %a "$path")
  [ "$mode" = "$want" ] ||
    fail "$path is mode $mode on the $target machine, not $want; its reader is $reader"
done <<<"$put_files"
# And each of them was put: a mode case proves nothing of a file that stopped being written.
for role in dispatch dispatch-listener hub-listener load-listener-1 load-listener-2 load-listener-3 load-listener-4; do
  grep -qF "	$remote/app/env/$role.env" <<<"$put_files" ||
    fail "up put no environment file on $role's machine: $put_files"
done
for file in "$remote/app/stub-embed.pem" "$remote/app/loadgen" "$run_secrets/embed-key"; do
  grep -qF "	$file" <<<"$put_files" || fail "up put no $file on a machine: $put_files"
done
pass "every file up puts on a machine is at the mode its own reader needs: the certificate 644 for the container's user, every credential 600, the loadgen copy executable"

# The sibling question, which is the one that matters: the certificate is one of the paths up
# hands a container, and every other one is read by somebody too. They are read out of the
# docker run calls up made rather than listed here, so a path a later container takes is held to
# the same question. A --volume is opened inside the container, by the container's own user, so
# it must not be the ssh user's alone -- that is the certificate's own defect, and it is the
# JetStream store's too, which up makes with a plain mkdir and the NATS container writes in as
# its own user. An --env-file is read by docker, as root, before the container starts, so 600 is
# right there and anything looser hands a credential to every user of the machine. Docker
# resolves the host side of both as root, so what the container's user meets is the mode of the
# path itself and not of the directories above it.
given_to_containers=$(awk '$2 == "run" {
    name = ""
    for (i = 3; i <= NF; i++) {
      if ($i == "--name") name = $(i + 1)
      else if ($i == "--volume") print $1 "\t" name "\tvolume\t" $(i + 1)
      else if ($i == "--env-file") print $1 "\t" name "\tenv-file\t" $(i + 1)
    }
  }' "$fake/docker.log" | sort -u)
[ -n "$given_to_containers" ] || fail "up handed no path to any container, so this case proves nothing"
grep -qF "	volume	$remote/app/stub-embed.pem:" <<<"$given_to_containers" ||
  fail "up mounts no stub embedder certificate into the Dispatch container: $given_to_containers"
grep -qF "	volume	$remote/app/nats:" <<<"$given_to_containers" ||
  fail "up mounts no JetStream store into the NATS container: $given_to_containers"
while IFS=$'\t' read -r target name kind spec; do
  case $kind in
    volume)
      # <host path>:<path in the container>[:ro], as docker takes it.
      host=${spec%%:*} inside=${spec#*:} inside=${inside%%:*}
      [ -e "$host" ] || fail "up mounts $host into the $name container on the $target machine and nothing is there"
      mode=$(stat -c %a "$host")
      ((8#$mode & 8#044)) ||
        fail "$host is mode $mode on the $target machine, which its owner alone can read, and the $name container reads it at $inside as its own user, not as the ssh user that wrote it"
      if [ -d "$host" ]; then
        ((8#$mode & 8#011)) ||
          fail "$host is mode $mode on the $target machine, which its owner alone can enter, and the $name container works in it at $inside as its own user"
      fi
      ;;
    env-file)
      mode=$(stat -c %a "$spec")
      [ "$mode" = 600 ] ||
        fail "$spec is mode $mode on the $target machine: docker reads an --env-file as root before the $name container starts, so this one needs nothing looser than 600 and holds credentials that forbid it"
      ;;
  esac
done <<<"$given_to_containers"
pass "every path up hands a container is reachable by the reader that reads it: a mounted path by the container's own user, an environment file by docker as root alone"

}

# Part pg-interrupt: collector credential files are private and temporary.
part_pg_interrupt() {
restore_up
seeded_run
: >"$fake/actions.log"
run_vm step --config "$config" pg 1 --duration 10m
((RC == 0)) || fail "the Postgres collector case's step failed: see the output above"
# Both collectors run on this pod, so the database's URL is a file of this pod's, mode 600 under
# the run's own directory, and the step takes it away with it: the run directory is what this pod
# keeps of a run, and a password in it is a password in whatever that is copied into.
pg_url=postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require
for collector in pg-statements pg-size; do
  IFS=$'\t' read -r path mode content < <(credential_read "$collector" -pg-file) || true
  [ -n "${path:-}" ] || fail "$collector was given no -pg-file: $(grep -m1 -- "$collector" "$fake/loadgen.log")"
  [[ $path == "$(run_dir)"/* ]] ||
    fail "$collector read its -pg-file from $path, which is not under the run's own directory on this pod"
  [ "$content" = "$pg_url" ] ||
    fail "$collector's -pg-file held '$content', not the step database's own URL"
  [ "$mode" = 600 ] || fail "$collector's -pg-file ($path) is mode $mode on this pod, not 600"
  [ ! -e "$path" ] || fail "$path is still on this pod after the step that wrote it"
done
! grep -rqF -- "$(jq -r '.cloudsql.password' "$config")" "$(run_dir)" ||
  fail "the instance's password is in a file the run keeps: $(grep_first -rlF -- "$(jq -r '.cloudsql.password' "$config")" "$(run_dir)")"
pass "both collectors read the step database over a file of mode 600 under the run's directory on this pod, which the step removes when it ends"

}

# The part the command line named. It is called plainly, outside any if, && or ||, so the set -e
# above holds inside it as it holds at the top level.
"part_${part//-/_}"

printf 'PASS: packages/envoy/loadtest/vm/vm.test.sh\n'
