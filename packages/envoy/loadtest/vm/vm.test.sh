#!/usr/bin/env bash
# If this test fails because it is brittle, delete it.
set -euo pipefail
exec </dev/null

readonly -a parts=(check-reset tunnel oslogin defects-credentials example modes-store help)

vm_test_usage() {
  printf 'Run one part, from packages/envoy: bash loadtest/vm/vm.test.sh <part>. The parts:\n'
  printf '  %s\n' "${parts[@]}"
  printf 'bash loadtest/vm/vm.test.sh --parts prints the parts, one a line, and -h or --help prints this help.\n'
  printf 'Run every part, each alone, failing when any part fails (in a subshell or a script):\n'
  # shellcheck disable=SC2016 # the loop is printed for the reader's shell to expand
  printf '  %s\n' 'rc=0; for p in $(bash loadtest/vm/vm.test.sh --parts); do bash loadtest/vm/vm.test.sh "$p" || rc=1; done; exit "$rc"'
}
refuse_command_line() {
  {
    printf 'vm.test.sh: %s\n' "$1"
    vm_test_usage
  } >&2
  exit 2
}
if (($# == 1)) && [ "$1" = --parts ]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
if (($# == 1)) && { [ "$1" = -h ] || [ "$1" = --help ]; }; then
  vm_test_usage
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
REAL_SLEEP=$(command -v sleep)
readonly REAL_SLEEP
REAL_RM=$(command -v rm)
readonly REAL_RM
tmp=$(mktemp -d "${TMPDIR:-/tmp}/vm-test.XXXXXX")
readonly tmp
readonly fake=$tmp/fake bin=$tmp/bin
export FAKE_DIR=$fake
export LOADTEST_VM_ROOT=$tmp/root

note_private() { cat "$tmp"/root/*/secrets >>"$tmp/private" 2>/dev/null || true; }

cleanup() {
  pkill -f "$tmp/" 2>/dev/null || true
  local private
  note_private
  while read -r private; do
    [[ $private != /dev/shm/vm-* ]] || "$REAL_RM" -rf -- "$private"
  done <"$tmp/private"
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

printf '#!%s\n' "$BASH" >"$bin/ssh-keygen"
cat >>"$bin/ssh-keygen" <<'EOF'
set -eu
if [[ $# != 9 || $1 != -q || $2 != -t || $3 != ed25519 || $4 != -N || -n $5 ||
      $6 != -C || -z $7 || $8 != -f || $9 != "$(cat "$LOADTEST_VM_ROOT/$7/secrets")/oslogin" ]]; then
  printf 'fake ssh-keygen: expected an unattended Ed25519 keypair in the private directory of the run\n' >&2
  exit 2
fi
(umask 177; printf 'private fixture for %s\n' "$7" >"$9")
printf 'ssh-ed25519 public-fixture-for-%s\n' "$7" >"$9.pub"
EOF

printf '#!%s\n' "$BASH" >"$bin/ssh-keygen"
cat >>"$bin/ssh-keygen" <<'EOF'
# SSH and OS Login are already local stand-ins. Give them a distinct keypair per run
# without depending on an OpenSSH installation on the worker.
set -eu
if [[ $# != 9 || $1 != -q || $2 != -t || $3 != ed25519 || $4 != -N || -n $5 ||
      $6 != -C || -z $7 || $8 != -f || $9 != "$(cat "$LOADTEST_VM_ROOT/$7/secrets")/oslogin" ]]; then
  printf 'fake ssh-keygen: expected an unattended Ed25519 keypair in the private directory of the run\n' >&2
  exit 2
fi
(umask 177; printf 'private fixture for %s\n' "$7" >"$9")
printf 'ssh-ed25519 public-fixture-for-%s\n' "$7" >"$9.pub"
EOF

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
# so over a second connection.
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
# `running` from the moment it is started.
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
  image)
    [ "${1:-}" = inspect ] || exit 2
    printf '%s\n' "${FAKE_DISPATCH_COMMIT:-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}"
    exit 0
    ;;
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
    print_file "$FAKE_DIR/compute-$name.json"
    ;;
  */healthz) print_file "$FAKE_DIR/healthz" ;;
  */readyz) ;;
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
    printf 'fake profile of %s\n' "$url"
    ;;
  *) printf 'fake curl: no answer for %s\n' "$url" >&2; exit 22 ;;
esac
exit 0
EOF

printf '#!%s\n' "$BASH" >"$bin/psql"
cat >>"$bin/psql" <<'EOF'
# The fake psql: records each statement and keeps a database list under FAKE_DIR/db, one file
# per database. The whole argv goes to psql.argv as well, which is where the credential case
# proves that the instance's password reached no command line: vm.sh gives psql a URL without
# it and a passfile.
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
db=$FAKE_DIR/db
[ -d "$db" ] || mkdir -p "$db"

if [[ $sql == 'select coalesce(json_agg(version order by version)'* ]]; then
  if [ -f "$FAKE_DIR/ledger-error" ]; then echo 'ledger read failed' >&2; exit 1; fi
  cat -- "$FAKE_DIR/ledger.json"
  case " $* " in
    *'/dispatch_seed?sslmode=require '*) ;;
    *) echo 'ledger read did not select the seed template' >&2; exit 1 ;;
  esac
  exit 0
fi
if [[ $sql == 'select count(*) from public.loadtest_loop_ids' ]]; then echo 891; exit 0; fi
if [[ $sql == 'select count(*) from public.issues where project_key in '* ]]; then echo 1000; exit 0; fi
if [[ $sql =~ ^select\ 1\ from\ pg_database\ where\ datname\ =\ \'([A-Za-z0-9_]+)\'$ ]]; then
  [ -e "$db/${BASH_REMATCH[1]}" ] && printf '1\n'
elif [[ $sql =~ ^drop\ database\ if\ exists\ ([A-Za-z0-9_]+)(\ with\ \(force\))?$ ]]; then
  name=${BASH_REMATCH[1]}
  rm -f -- "$db/$name"
elif [[ $sql =~ ^create\ database\ ([A-Za-z0-9_]+)\ template\ ([A-Za-z0-9_]+)$ ]]; then
  [ -e "$db/${BASH_REMATCH[2]}" ] || { echo "no template ${BASH_REMATCH[2]}" >&2; exit 1; }
  # A database made from a template holds what the template holds, which is how a step's reset
  # gives it the seed again: the file is copied and not emptied.
  cp -- "$db/${BASH_REMATCH[2]}" "$db/${BASH_REMATCH[1]}"
elif [[ $sql =~ ^create\ database\ \"([A-Za-z0-9_]+)\"$ ]]; then
  [ ! -e "$db/${BASH_REMATCH[1]}" ] || { echo "database ${BASH_REMATCH[1]} already exists" >&2; exit 1; }
  : >"$db/${BASH_REMATCH[1]}"
elif [[ $sql =~ ^alter\ database\ ([A-Za-z0-9_]+)\ rename\ to\ ([A-Za-z0-9_]+)$ ]]; then
  [ -e "$db/${BASH_REMATCH[1]}" ] || { echo "no database ${BASH_REMATCH[1]}" >&2; exit 1; }
  mv -- "$db/${BASH_REMATCH[1]}" "$db/${BASH_REMATCH[2]}"
fi
exit 0
EOF

printf '#!%s\n' "$BASH" >"$bin/nc"
cat >>"$bin/nc" <<'EOF'
# The fake nc: records the call and refuses every address (exit 1).
set -u
port=${!#}
host=${@: -2:1}
printf 'nc\t%s\t%s:%s\n' "${FAKE_SSH_TARGET:-local}" "$host" "$port" >>"$FAKE_DIR/actions.log"
exit 1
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
# nap: 0.2 s of the real sleep, napped in the background and waited for, its pid in nap_pid. Each
# loop of these fakes naps so, and its trap kills that nap before anything else: bash runs a trap
# only once the command in front of it has returned, while wait returns at once on a trapped
# signal, so a TERM runs the trap at once rather than after the nap. vm.sh's stops count on that,
# as they do of the real programs: stub_embed_stop and tunnel_kill TERM theirs over ssh and what
# follows each polls on the fake clock, and a step waits for its sampler and its collector to end.
# nap_pid is global and starts empty because a TERM can come before the first nap does.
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
case $cmd in
  seed)
    # The baseline population's own seed, as `loadgen seed` writes it: the four projects and
    # 1,000 issues, each with a key and the route the seed gave it. That is the shape vm.sh
    # holds a seed already on the load machine to, and the shape `loadgen run` reads.
    jq -n '{projects: ["LGA", "LGB", "LGC", "LGD"],
      issues: [range(1000) | {key: "LGA-\(. + 1)", route: "session:ses-lg-\(.)"}]}' >"$(flag out)"
    ;;
  loop-seed-plan) printf '{"proposals": 891}\n' >"$(flag out)" ;;
  loop-seed-write)
    printf '{"wrote": 891}\n' >"$(flag out)"
    ;;
  loop-seed-check) : ;;
  loop-seed-export)
    # The loop seed `loadgen run` opens as -loop-seed: its proposals are the issues the loop
    # population reads and writes, which is what vm.sh holds the file on the load machine to.
    jq -n '{plan_id: "lsp-891", project: "LOOP",
      proposals: [range(3) | {index: ., key: "LOOP-\(. + 1)", ids: 4}]}' >"$(flag out)"
    ;;
  seed-finish)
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
  *) printf 'fake loadgen: no command %s\n' "$cmd" >&2; exit 2 ;;
esac
exit 0
EOF

printf '#!%s\nREAL_SLEEP=%s\n' "$BASH" "$REAL_SLEEP" >"$bin/sleep"
cat >>"$bin/sleep" <<'EOF'
# The fake sleep: it records the wait and naps a tenth of a second in its place. vm.sh bounds a poll
# by the naps it took, so a fake that returned at once would end a poll before a busy machine had
# started what it polls for. No order a case reads rests on a wait of vm.sh's: the driver reads
# nothing of Dispatch, so every wait it makes is for something of its own to end.
set -u
printf 'sleep\t%s\n' "$*" >>"$FAKE_DIR/actions.log"
exec "$REAL_SLEEP" 0.1
EOF

cat >"$bin/pprof-tunnel" <<EOF
#!$BASH
REAL_SLEEP=$REAL_SLEEP
EOF
cat >>"$bin/pprof-tunnel" <<'EOF'
# The fake tunnel: what the deployment file's pprof_tunnel_command names, standing for
# `ssh -N -i <the run's key> -L <port>:127.0.0.1:<pprof port> <Dispatch's machine>` run on the
# load machine. It records its argv, says in FAKE_DIR/tunnel-up which port now answers and
# under which pid, and ends on TERM as ssh does.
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
# table does: exec is the absence of noexec.
set -u
printf 'mount\t%s\t%s\n' "${FAKE_SSH_TARGET:-local}" "$*" >>"$FAKE_DIR/actions.log"
[ -d "$FAKE_DIR/mounts" ] || mkdir -p "$FAKE_DIR/mounts"
table=$FAKE_DIR/mounts/${FAKE_SSH_TARGET:-local}
[ -f "$table" ] || : >"$table"
[ $# -gt 0 ] || { IFS= read -r -d '' answer <"$table"; printf '%s' "$answer"; exit 0; }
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

cat >"$bin/fixturebuckets" <<'EOF'
#!/usr/bin/env bash
# The fake fixturebuckets: records the machine it ran on and its argv. The copy up puts on the
# NATS machine is this same script, so the line says which machine ran it, against which URL.
set -u
printf 'fixturebuckets\t%s\t%s\n' "${FAKE_SSH_TARGET:-local}" "$*" >>"$FAKE_DIR/actions.log"
exit 0
EOF

cat >"$bin/git" <<'EOF'
#!/usr/bin/env bash
[ "${1:-}" != -C ] || shift 2
case ${1:-} in
  ls-tree)
    case "${*: -1}" in
      aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:packages/envoy/internal/dispatch/store/migrations)
        printf '%s\n' 0114_old.up.sql 20261101182501_document_search_backfill.up.sql 20261206095644_priority_members_order_fill.up.sql 20261225111033_new.up.sql
        ;;
      bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb:packages/envoy/internal/dispatch/store/migrations)
        printf '%s\n' 0001_old.up.sql 0114_old.up.sql
        ;;
      *) exit 1 ;;
    esac
    ;;
  *) exit 2 ;;
esac
EOF

chmod +x "$bin"/*
export PATH="$bin:$PATH"


readonly remote=$tmp/remote
readonly dispatch_image=europe-docker.pkg.dev/p/r/envoy@sha256:1111111111111111111111111111111111111111111111111111111111111111
readonly listener_image=europe-docker.pkg.dev/p/r/listener@sha256:2222222222222222222222222222222222222222222222222222222222222222
readonly proxy_image=gcr.io/cloud-sql-connectors/cloud-sql-proxy@sha256:3333333333333333333333333333333333333333333333333333333333333333
readonly nats_image=mirror.gcr.io/library/nats@sha256:4444444444444444444444444444444444444444444444444444444444444444

readonly config=$tmp/deployment.json
readonly tunnel_port=16161
readonly login_account=lt-oslogin@example-project.iam.gserviceaccount.com
readonly oslogin_user=sa_101234567890123456789
readonly app_target=$oslogin_user@10.138.0.21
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
    jq -n --arg n "$name" '{name: $n, status: "RUNNING",
      scheduling: {automaticRestart: false, maxRunDuration: {seconds: "259200", nanos: 0}}}' >"$fake/compute-$name.json"
  done
  jq -n --arg u "$oslogin_user" '{posixAccounts: [{username: $u, uid: 1000}]}' >"$fake/loginprofile.json"
  printf '{"ok": true, "nats": true, "schema_version": 1337}\n' >"$fake/healthz"
  printf '6060\n' >"$fake/pprof-port"
  printf '[114,20261101182501,20261206095644,20261225111033]\n' >"$fake/ledger.json"
}

reset_fake() {
  note_private
  rm -rf -- "$fake" "$tmp/root" "$remote"
  mkdir -p "$fake/db" "$tmp/root" "$remote"
  : >"$fake/actions.log"
  write_fixtures
}

run_vm() {
  set +e
  bash "$vm" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

run_dir() { printf '%s/%s\n' "$LOADTEST_VM_ROOT" "$(cat "$LOADTEST_VM_ROOT/current")"; }
secrets_dir() { cat "$(run_dir)/secrets"; }

grep_first() {
  local out
  out=$(grep "$@" || true)
  printf '%s\n' "${out%%$'\n'*}"
}

line_at() {
  local hit
  hit=$(grep_first -n -- "$1" "$fake/actions.log")
  printf '%s\n' "${hit%%:*}"
}

seeded_run() {
  printf '{"finished": "2026-11-03T00:00:00Z"}\n' >"$(run_dir)/seed.json"
  : >"$fake/db/dispatch_seed"
}

credential_read() {
  awk -F'\t' -v c="$1" -v f="$2" '$1 == c && $2 == f { print $3 "\t" $4 "\t" $5; exit }' "$fake/credentials.log"
}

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
  note_private
  rm -rf -- "$fake" "$tmp/root" "$remote"
  cp -a -- "$tmp/snap/fake" "$tmp/snap/root" "$tmp/snap/remote" "$tmp/snap/out" "$tmp/"
  RC=0
}

part_check_reset() {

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

seeded_run
for ledger in '[114,20261206095644,20261225111033]' '[114]'; do
  printf '%s\n' "$ledger" >"$fake/ledger.json"
  : >"$fake/actions.log"
  run_vm reset --config "$config"
  ((RC != 0)) || fail 'reset accepted a seed missing a held creator'
  grep -qF 20261101182501 "$tmp/out" && grep -qi 'seed again' "$tmp/out" ||
    fail 'reset refusal did not name the creator and advise seeding again'
  ! grep -qE 'docker.*rm -f|drop database|create database' "$fake/actions.log" ||
    fail 'reset stopped a container or changed a database before the seed refusal'
done
: >"$fake/ledger-error"
: >"$fake/actions.log"
run_vm reset --config "$config"
((RC != 0)) || fail 'reset accepted an unreadable template ledger'
! grep -qE 'docker.*rm -f|drop database|create database' "$fake/actions.log" ||
  fail 'reset changed the deployment after a ledger read failed'
rm -- "$fake/ledger-error"
printf '[114,20261101182501,20261206095644,20261225111033]\n' >"$fake/ledger.json"
: >"$fake/actions.log"
FAKE_DISPATCH_COMMIT=unknown run_vm reset --config "$config"
((RC != 0)) || fail 'reset accepted an image with no known revision'
! grep -qE 'docker.*(rm -f|pull|run)|drop database|create database' "$fake/actions.log" ||
  fail 'unknown image revision changed the deployment'
: >"$fake/actions.log"
run_vm reset --config "$config"
((RC == 0)) || fail 'reset refused a current baseline seed'
ledger_at=$(line_at '^psql.*select coalesce(json_agg(version order by version)')
stop_at=$(line_at '^docker.*rm -f dispatch$')
[[ -n "$ledger_at" && -n "$stop_at" ]] && ((ledger_at < stop_at)) ||
  fail 'reset did not check the template ledger before stopping Dispatch'
printf '[1,114]\n' >"$fake/ledger.json"
FAKE_DISPATCH_COMMIT=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb run_vm reset --config "$config"
((RC == 0)) || fail 'reset refused matching old build and old seed'
rm -- "$(run_dir)/seed.json"
printf '{"proposals":[{"key":"LOOP-1"}]}\n' >"$remote/work/loopseed.seed.json"
jq -n '{projects:["LGA"],issues:[range(1000)|{key:"LGA-\(. + 1)",route:"session:test"}]}' >"$remote/work/seed.json"
: >"$fake/actions.log"
run_vm seed --config "$config"
((RC != 0)) || fail 'seed adopted a template missing a creator'
[ ! -f "$(run_dir)/seed.json" ] || fail 'refused adoption recorded seed completion'
! grep -qE 'docker.*rm -f|drop database|loadgen.*seed' "$fake/actions.log" ||
  fail 'refused adoption changed the deployment'
: >"$fake/actions.log"
FAKE_DISPATCH_COMMIT=unknown run_vm seed --config "$config"
((RC != 0)) || fail 'seed adopted a template with no known image revision'
[ ! -f "$(run_dir)/seed.json" ] || fail 'unknown image revision recorded adoption'
! grep -qE 'docker.*(rm -f|pull|run)|drop database|create database' "$fake/actions.log" ||
  fail 'unknown image revision changed the deployment during adoption'
printf '[114,20261101182501,20261206095644,20261225111033]\n' >"$fake/ledger.json"
run_vm seed --config "$config"
((RC == 0)) || fail 'seed refused adoption of a compatible template'
jq -e '.adopted and .evidence.loop_ids == 891' "$(run_dir)/seed.json" >/dev/null ||
  fail 'compatible adoption did not preserve its seed proof'
pass "reset and adoption read the template ledger before destructive work, accept current seeds and accept matching old builds"

}

part_tunnel() {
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
cmp -s "$(secrets_dir)/oslogin" "$identity" ||
  fail "the identity the tunnel names is not the run's own OS Login private key ($(wc -c <"$identity") bytes there, $(wc -c <"$(secrets_dir)/oslogin") here)"
grep -v '^$' "$(secrets_dir)/oslogin" >"$tmp/key-lines"
key_hit=$(grep_first -nFf "$tmp/key-lines" "$fake/ssh.log")
[ -z "$key_hit" ] ||
  fail "a line of the run's OS Login key reached a command line (ssh.log line ${key_hit%%:*})"

put_at=$(awk -F'\t' -v p=" $identity 600" '$1 == "ssh" && index($3, "cat >\"$1.new\"") > 0 && index($3, p) > 0 { print NR; exit }' "$fake/actions.log")
tunnel_at=$(line_at '^tunnel	')
[ -n "$put_at" ] || fail "no put_file wrote the tunnel's identity $identity on the load machine"
[ -n "$tunnel_at" ] && ((put_at < tunnel_at)) ||
  fail "the tunnel's identity was put on the load machine at line ${put_at} and the tunnel started at line ${tunnel_at:-none}: the key must be there before the ssh that reads it"

[[ $tunnel_argv == *"-o StrictHostKeyChecking=accept-new"* && $tunnel_argv == *"-o UserKnownHostsFile=$run_secrets/known_hosts"* ]] ||
  fail "the tunnel's ssh does not take the host key into the run's own known_hosts on the load machine under accept-new: $tunnel_argv"
[[ $tunnel_argv == *"StrictHostKeyChecking=no"* || $tunnel_argv == *"UserKnownHostsFile=/dev/null"* ]] &&
  fail "the tunnel's ssh turns host-key checking off rather than trusting the run's own known_hosts: $tunnel_argv"
private=$(secrets_dir)
run_vm down --config "$config"
((RC == 0)) || fail "down failed after the tunnel identity case: see the output above"
[ ! -e "$private" ] || fail "down left the run's private directory on this pod: $private"
[ ! -e "$identity" ] ||
  fail "down left the run's OS Login private key on the load machine: $identity"
[ ! -e "$run_secrets" ] ||
  fail "down left the run's own directory on the load machine: $(ls -A "$run_secrets" | tr '\n' ' ')"
pass "the step's tunnel presents the run's own OS Login key, put on the load machine at mode 600 before the tunnel started and removed from it by down, and takes the host key into the run's own known_hosts there"

mkdir "$tmp/elsewhere"
printf '%s\n' "$tmp/elsewhere" >"$(run_dir)/secrets"
run_vm down --config "$config"
((RC == 0)) || fail "down failed where the run's secrets file names a directory that vm.sh did not make: see the output above"
[ -d "$tmp/elsewhere" ] || fail "down removed $tmp/elsewhere, a directory that vm.sh did not make"
pass "down removes no directory that vm.sh did not make"
}

part_oslogin() {

reset_fake
run_vm up --config "$config"
((RC == 0)) || fail "up failed before the OS Login cases: see the output above"

key=$(secrets_dir)/oslogin
[[ $key == /dev/shm/* ]] || fail "the run's private directory is not in memory: ${key%/*}"
[ -f "$key" ] && [ -f "$key.pub" ] || fail "up made no keypair in the run's private directory"
[ "$(stat -c %a "$key")" = 600 ] || fail "the run's private key is mode $(stat -c %a "$key"), not 600"
grep -q -- "-F /dev/null -i $key .* $app_target " "$fake/ssh.log" ||
  fail "up's ssh does not run as the OS Login user with the run's own key: $(head -n1 "$fake/ssh.log")"
others=$(grep -v -- "-i $key " "$fake/ssh.log" || true)
[ -z "$others" ] ||
  fail "an ssh of this run ran without the run's own key: ${others%%$'\n'*}"
pass "every ssh of the run goes as the user the login profile named, with the key the run made and no ssh config of this pod's"


! grep -rqF 'minted-token' "$(run_dir)" ||
  fail "the minted access token was written into a file the run keeps: $(grep_first -rlF 'minted-token' "$(run_dir)")"
! grep -qF 'minted-token' "$fake/curl.argv" ||
  fail "the minted access token reached a curl command line, where any process on this pod can read it"
! grep -qF 'minted-token' "$fake/actions.log" || fail "the minted access token reached the action log"
pass "the minted token reaches no command line and no file the run keeps"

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

part_example() {
readonly example=$here/deployment.example.json


jq -e . "$example" >/dev/null || fail "deployment.example.json is not valid JSON"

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

part_defects_credentials() {
reset_fake
run_vm up --config "$config"
((RC == 0)) || fail "up failed before the credential cases: see the output above"

grep -q -- "-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$(run_dir)/known_hosts $app_target " "$fake/ssh.log" ||
  fail "up's ssh does not take the machines' host keys into the run's own known_hosts: $(head -n1 "$fake/ssh.log")"
pod_hosts=$(grep -v -- "-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$tmp/root/" "$fake/ssh.log" || true)
[ -z "$pod_hosts" ] ||
  fail "an ssh ran under this pod's own host keys: $(grep_first -v -- "UserKnownHostsFile=$tmp/root/" "$fake/ssh.log")"
pass "every ssh accepts a new host key into the run's own known_hosts file and reads no other"



run_vm seed --config "$config" --embed-timeout 8h
((RC == 0)) || fail "the seed of the credential case failed: see the output above"
run_vm step --config "$config" 1x 1 --duration 10m
((RC == 0)) || fail "the step of the credential case failed: see the output above"

argv_logs=("$fake/ssh.log" "$fake/docker.log" "$fake/psql.argv" "$fake/loadgen.log")
for log in "${argv_logs[@]}"; do
  [ -s "$log" ] || fail "no fake wrote $log, so this case proves nothing of the commands it records"
done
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

calls=$(grep -c . "$fake/psql.argv" || true)
((calls > 0)) || fail "the credential case ran no psql"
[ "$(grep -c . "$fake/psql.passfile")" = "$calls" ] ||
  fail "$calls psql calls, $(grep -c . "$fake/psql.passfile") of them with a PGPASSFILE"
[ "$(awk '$2 != 600' "$fake/psql.passfile" | wc -l)" = 0 ] ||
  fail "a psql call read a passfile that is not mode 600: $(awk '$2 != 600' "$fake/psql.passfile" | head -n1)"
passfile=$(awk 'NR == 1 {print $1}' "$fake/psql.passfile")
[[ $passfile == "$(secrets_dir)"/* ]] ||
  fail "psql read the passfile $passfile, which is not in the run's private directory on this pod"
[ ! -e "$passfile" ] || fail "the passfile $passfile is still on this pod after the call that read it"
pass "psql takes the instance's password from a passfile of mode 600, written for the call and removed with it"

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

pg_url=postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require
while IFS=$'\t' read -r phase flag want; do
  IFS=$'\t' read -r path mode content < <(credential_read "$phase" "$flag") || true
  [ -n "${path:-}" ] || fail "the seed's $phase phase was given no $flag: $(grep -m1 -- "$phase" "$fake/loadgen.log")"
  [[ $path == "$(secrets_dir)"/* ]] ||
    fail "$phase read $flag from $path, which is not in the run's private directory on this pod"
  [ "$content" = "$want" ] || fail "$phase's $flag held '$content', not the deployment file's own value"
  [ "$mode" = 600 ] || fail "$phase's $flag ($path) is mode $mode, not 600"
  [ ! -e "$path" ] || fail "$path is still on this pod after the seed that wrote it"
done <<EOF
loop-seed-check	-pg-file	$pg_url
loop-seed-export	-pg-file	$pg_url
seed-finish	-pg-file	$pg_url
seed-finish	-token-file	dispatch-secret
EOF
pass "the seed's own phases read their credentials from files of mode 600 in the run's private directory on this pod, each removed when the seed ends"

pg_url=postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require
for collector in pg-statements pg-size; do
  IFS=$'\t' read -r path mode content < <(credential_read "$collector" -pg-file) || true
  [ -n "${path:-}" ] || fail "$collector was given no -pg-file: $(grep -m1 -- "$collector" "$fake/loadgen.log")"
  [[ $path == "$(secrets_dir)"/* ]] ||
    fail "$collector read its -pg-file from $path, which is not in the run's private directory on this pod"
  [ "$content" = "$pg_url" ] ||
    fail "$collector's -pg-file held '$content', not the step database's own URL"
  [ "$mode" = 600 ] || fail "$collector's -pg-file ($path) is mode $mode on this pod, not 600"
  [ ! -e "$path" ] || fail "$path is still on this pod after the step that wrote it"
done
! grep -rqF -- "$(jq -r '.cloudsql.password' "$config")" "$(run_dir)" ||
  fail "the instance's password is in a file the run keeps: $(grep_first -rlF -- "$(jq -r '.cloudsql.password' "$config")" "$(run_dir)")"
pass "both collectors read the step database over a file of mode 600 in the run's private directory on this pod, which the step removes when it ends"

rm -- "$fake/db/dispatch_seed" "$(run_dir)/seed.json"
: >"$fake/loadgen.log"
while IFS=$'\t' read -r revision want; do
  FAKE_DISPATCH_COMMIT=$revision run_vm seed --config "$config"
  ((RC != 0)) || fail "seed took an image whose revision label is '$revision'"
  grep -qF -- "$want" "$tmp/out" || fail "seed's refusal of an image whose revision label is '$revision' does not say '$want': $(tail -3 "$tmp/out")"
  [ ! -s "$fake/loadgen.log" ] || fail "seed ran loadgen before it refused the image: $(<"$fake/loadgen.log")"
done <<'EOF'
unknown	has no full revision label
cccccccccccccccccccccccccccccccccccccccc	cannot read Dispatch cccccccccccccccccccccccccccccccccccccccc's migrations
EOF
pass "seed refuses an image with no revision, or of a commit that this checkout does not hold, before it writes"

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

part_modes_store() {


reset_fake
saved_umask=$(umask)
umask 022
run_vm up --config "$config"
umask "$saved_umask"
((RC == 0)) || fail "up failed before the file mode case: see the output above"
run_secrets=$remote/work/runs/$(cat "$LOADTEST_VM_ROOT/current")

reader_mode() {
  case $1 in
    "$remote/app/stub-embed.pem")
      printf '644\tthe Dispatch container, as its own user, through SSL_CERT_FILE: at 600 it opens nothing, trusts nothing, and answers every embedding tls: bad certificate\n'
      ;;
    "$remote/app/loadgen")
      printf '755\tthe load machine, which executes it\n'
      ;;
    "$remote/app/fixturebuckets")
      printf '755\tthe NATS machine, which executes it\n'
      ;;
    "$remote"/app/env/*.env)
      printf '600\tdocker, as root, before the container starts, which is why a credential needs nothing looser\n'
      ;;
    "$run_secrets"/*)
      printf '600\tthe command on the load machine that is given it as a -…-file flag, running as the ssh user that wrote it\n'
      ;;
  esac
}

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
for role in dispatch dispatch-listener hub-listener load-listener-1 load-listener-2 load-listener-3 load-listener-4; do
  grep -qF "	$remote/app/env/$role.env" <<<"$put_files" ||
    fail "up put no environment file on $role's machine: $put_files"
done
for file in "$remote/app/stub-embed.pem" "$remote/app/loadgen" "$remote/app/fixturebuckets" "$run_secrets/embed-key"; do
  grep -qF "	$file" <<<"$put_files" || fail "up put no $file on a machine: $put_files"
done
pass "every file up puts on a machine is at the mode its own reader needs: the certificate 644 for the container's user, every credential 600, the loadgen and fixturebuckets copies executable"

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

# shellcheck source=packages/envoy/loadtest/parser-flags.sh
# shellcheck disable=SC1091
source "$here/../parser-flags.sh"

part_help() {
  local script flag status flags want
  for script in vm.sh sample.sh; do
    flags=$(parser_flags "$here/$script")
    for want in --help -h; do
      grep -qx -- "$want" <<<"$flags" || fail "$script: its parser takes no $want: $flags"
    done
    for flag in --help -h; do
      reset_fake
      status=0
      "$here/$script" "$flag" >"$tmp/help.out" 2>"$tmp/help.err" || status=$?
      ((status == 0)) || fail "$script $flag exited $status: $(<"$tmp/help.err")"
      [ ! -s "$tmp/help.err" ] || fail "$script $flag wrote to stderr: $(<"$tmp/help.err")"
      [ ! -s "$fake/actions.log" ] && [ ! -e "$fake/ssh.log" ] && [ -z "$(ls -A -- "$tmp/root")" ] ||
        fail "$script $flag reached a machine or made a run directory before it printed its help"
      head -n 1 "$tmp/help.out" | grep -qF -- "$script" ||
        fail "$script $flag does not open with its usage: $(head -n 1 "$tmp/help.out")"
      while read -r want; do
        grep -qE -- "(^|[^-A-Za-z0-9])$want([^-A-Za-z0-9]|\$)" "$tmp/help.out" ||
          fail "$script $flag: the help names no $want, which its parser accepts"
      done <<<"$flags"
    done
    pass "$script --help and -h print a help that names each flag its parser accepts, before any ssh"
  done
}

"part_${part//-/_}"

printf 'PASS: packages/envoy/loadtest/vm/vm.test.sh\n'
