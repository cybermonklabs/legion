#!/usr/bin/env bash
# vm.sh: the Dispatch load test on the separate deployment of INFRA-988 -- the virtual machines
# its deployment file names and a Cloud SQL instance of its own (dispatch://INFRA-1051) --
# driven from a Legion worker pod over ssh. cluster/cluster.sh is the model: the same flag
# parsing and refusals and the same run directory, for the subcommands below, on a set of virtual
# machines and a managed instance in place of a Kubernetes namespace.
#
#   vm.sh -h | --help
#       Print this help. It reaches no machine and needs no --config.
#   vm.sh up --config FILE [--run ID] [--loadgen PATH]
#       Starts every container of the deployment by image digest, each on the machine the
#       deployment file puts it on, with the CPU and memory limits of the specification below
#       and nothing silently defaulted, gives NATS the buckets a listener copies before any
#       listener starts (nats_provision), installs loadgen and the stub embedder on the load
#       machine, makes the database cloudsql.database names when the instance does not hold it
#       yet, and waits until Dispatch answers /healthz. With no --run it makes the run
#       directory and names the run in <root>/current; with --run it starts the
#       deployment again under a run this pod started, and leaves <root>/current and that run's
#       state.json as they are.
#   vm.sh check --config FILE [--run ID]
#       The read-back of acceptance criterion A1, as a markdown table of expected beside found:
#       every container's CPU, memory and image, Dispatch's network mode, the instance's own
#       settings from the Cloud SQL Admin API, every machine's run-time limit
#       from the Compute API, every endpoint setting of every container, and that each
#       production address the deployment file names is refused from every machine. Exit 1 on
#       any difference.
#   vm.sh seed --config FILE [--run ID] [--loadgen PATH] [--embed-timeout 8h] [--workers 8]
#       Both seeds a step draws on: loop-seed-plan, loop-seed-write (on the load machine),
#       loop-seed-check and loop-seed-export, then the baseline population's own seed (`loadgen
#       seed` on the load machine, into <remote_work>/seed.json), then seed-finish with the
#       embedding gate (-url), whose one wait covers the items of both seeds; each phase's wall
#       clock and the gate's coverage progress recorded in <run>/seed.json; then the template
#       database. A deployment is seeded once: run it on one that already holds the template
#       and it writes nothing, proves that seeding is whole -- the id map in the template, the
#       issues of the production seed, and both seed files on the load machine -- and records
#       in <run>/seed.json that this run adopted it.
#   vm.sh reset --config FILE [--run ID]
#       The whole reset of decision D6, in order, its duration recorded.
#   vm.sh step --config FILE [--run ID] [--loadgen PATH] NAME FACTOR [--duration 10m] [--warmup 30s]
#       One step: the reset, the VM sampler, Postgres's own collectors, loadgen run at FACTOR,
#       cgroup-merge, cloudsql-cpu and tables. Every profile of the window -- its CPU profile
#       and the three state snapshots at its end -- is `loadgen run`'s own, taken from inside
#       the run through the step's tunnel, and once the load has started this driver reads
#       nothing of Dispatch's profiling port. A step that ends before its window is out -- a
#       refusal, a failure, an operator's interrupt -- takes its remote work with it.
#   vm.sh series --config FILE [--run ID] [--loadgen PATH] [--duration 10m] [--long 60m] [--long-warmup 5m]
#       The baseline, 1x and 2x steps at --long after a --long-warmup warm-up, then the grid 3,
#       4, 6, 8, 12, 16 and 20 at --duration, stopping at the first failing step, then the
#       refinement loadgen curves asks for, until refine.txt is empty.
#   vm.sh collect --config FILE [--run ID] [--loadgen PATH]
#       loadgen curves -series loop over the run's steps, in the order they ran, into <run>/curves.
#   vm.sh down --config FILE [--run ID]
#       Stops every container and the stub embedder. The machines and the instance are left
#       alone: they are dispatch://INFRA-1051's to create and to remove.
#
# The flags, each taken by the subcommands whose lines above name it:
#   --config FILE         the deployment file (below); every subcommand needs it.
#   --run ID              the run to act on, in place of the one <root>/current names (below).
#   --loadgen PATH        the loadgen this pod runs and up installs on the load machine (default:
#                         the deployment file's paths.loadgen, else $LOADTEST_ROOT/bin/loadgen).
#   --embed-timeout D     how long seed-finish's embedding gate waits, in s, m or h (default 8h).
#   --workers N           the writers of loop-seed-write and of the baseline seed (default 8).
#   --duration D          a step's window (default 10m), and each grid step's in series.
#   --warmup D            a step's warm-up before its window (default 30s).
#   --long D              the window of series' baseline, 1x and 2x steps (default 60m).
#   --long-warmup D       their warm-up (default 5m).
#
# The container specification (R3 and the plan's departure 7), which up starts and check reads
# back. Every container is started by image digest, never by a tag:
#
#   container           CPU    memory    other
#   dispatch            16     32 GiB    DISPATCH_PPROF_PORT=6060, host networking,
#                                        the entrypoint envoy-dispatch
#   auth-proxy          200m   256 MiB
#   dispatch-listener   500m   512 MiB
#   nats                none   none      JetStream, its store on its machine's disk
#   hub-listener        none   none
#   load-listener-1..4  500m   512 MiB
#
# Which machine each container runs on is no part of that table: the deployment file's
# .containers says it, one machine name per container, because the deployment has already moved
# NATS and the hub listener onto a machine of their own once and may move them again. .vms takes
# any number of machines, each with the address the others reach it at and its Compute instance
# name. Two of them have a role this script's own work depends on, and the file names both:
#
#   the load machine, .load_vm: loadgen is installed there, both seed writers -- loop-seed-write
#   and seed -- and every `loadgen run` run there, the stub embedder serves from there,
#   and the near end of a step's profiling tunnel listens there;
#   the machine Dispatch runs on, which .containers.dispatch names, so the file says it once and
#   cannot say it twice over: it is the far end of that tunnel, the machine every profile of a
#   step is read from through it, and the machine the stub embedder's certificate is put on.
#
# A container .containers does not place, a machine no container runs on, and a .load_vm that is
# not one of the machines are each refused by name before anything is started.
#
# Dispatch runs with host networking because its profiling port binds 127.0.0.1 only
# (cmd/dispatch/pprof.go), so that port answers on its own machine's loopback and nowhere else.
# Once a step's load has started, one reader reaches it, `loadgen run` on the load machine, and
# everything a step keeps of that port is what it reads through the tunnel: the CPU profile of
# the window and the three state snapshots at that window's end (run.go step.profile), and the
# 5 s sampler's goroutines and pool acquire waiters while the step runs. The sampler reads no heap,
# because step passes no -heap-samples to loadgen run. This driver reads nothing of that port from
# the load's start to its end, which leaves the window one owner (README.md, VM deployment, says
# what a reader of the driver's own cost). Its one read of the port is the tunnel's probe below,
# made before any load is sent. So step opens a tunnel for the life of the load --
# `ssh -N -L <ports.pprof_tunnel>:127.0.0.1:<ports.pprof> <the machine Dispatch runs on>`, run
# on the load machine -- and gives loadgen
# `-pprof http://127.0.0.1:<ports.pprof_tunnel>`. The step proves that tunnel answers
# /debug/pprof/goroutine?debug=1 before it sends any load and refuses itself by name when it does
# not: pass criterion (e), "Dispatch's pool acquire waiters p50 = 0", is FAIL for want of a
# measurement (curves.go passCriteria), so a step whose sampler cannot reach that port measures
# nothing worth keeping. The tunnel is closed when the step ends, however it ends. It is the
# harness's own and not the deployment's: no row of check's table reads it. The command that
# opens it is the deployment file's (pprof_tunnel_command), because it runs on the load machine
# and not on this pod; the identity that command presents is this script's, because the only
# key those machines accept is the run's own OS Login key and it is made on this pod. step puts
# that key on the load machine in a file of mode 600 under the run's own directory there
# (tunnel_identity) and appends -i <that path> to the command, with the run's own known_hosts
# under accept-new, so the generator's own ssh authenticates as every other ssh of this run
# does. Without it that ssh is refused `publickey` -- the machines carry enable-oslogin and
# block-project-ssh-keys, and the load machine has no ~/.ssh of its own -- and
# ExitOnForwardFailure then leaves no tunnel at all, which is what refused every step of this
# issue's first rehearsal on the deployment (dispatch://INFRA-988).
#
# Every machine is Container-Optimized OS, where /var is mounted noexec, so the loadgen copy
# under <remote_root> cannot be executed where a plain mkdir puts it and every step fails on its
# first exec (dispatch://INFRA-49). Every up gives every machine's remote root a bind mount of
# /mnt/stateful_partition/<paths.stateful_dir>, which is COS's own writable partition, remounts
# it exec,nosuid,nodev and gives it to the ssh user; a root that already carries the mount is
# remounted rather than mounted again. up then reads the mount table back and is refused by name,
# before a single container is started, when the root is not mounted exec, because a load machine
# that cannot exec loadgen runs no step. Like the tunnel, the mount is the harness's own and not
# the deployment's: no row of check's table reads it.
#
# Every ssh of this script is OS Login's and never this pod's own key. The machines carry
# enable-oslogin and block-project-ssh-keys, and a Legion worker pod's Google identity is a
# federated Kubernetes principal with no POSIX profile of its own, so no key of this pod's
# authenticates anywhere. Before it reaches a machine, each subcommand mints an access token for
# the deployment's login_service_account (which holds roles/compute.osAdminLogin on the
# machines) with this pod's own metadata token, imports the run's public key for that account
# with an expiry of a day, reads that account's POSIX user name from its login profile, and runs
# every ssh as `ssh -F /dev/null -i <the run's private key> <that user>@<the machine's host>`.
# A process of this script can outlive that day -- a series of hour-long steps, a seed whose
# embedding gate waits eight hours -- so each step and each seed phase imports the same key
# again at its start when under two hours of its life is left, reading what is left from the
# run's own oslogin.imported (oslogin_ready). The keypair is the run's own, made once under the
# run directory, mode 600, and copied nowhere; the minted token lives in one shell variable and
# reaches no log, no command line another process can list and no file the run collects.
# .vms.<name> therefore names an address and a Compute instance alone: the user is OS Login's
# and no file names it.
#
# No credential of the deployment is an argument anywhere, for the same reason: `ps -eo args` on
# this pod, and on any machine an ssh carries a command to, lists every argument of every
# process. Every container's settings go in an environment file of mode 600 on its own machine
# (container_write_env); every credential loadgen takes goes in a file of mode 600 and is given
# as the -…-file form of its flag (guard.go's readCredentials), and psql takes the instance's
# password in a passfile of its own (psql_at). Each file is written over ssh's standard input
# (put_file) where it belongs on another machine.
#
# Which file is written where follows the machine the command runs on. The commands that run on
# the load machine -- loop-seed-write, seed, loadgen run and the stub embedder -- read theirs
# from the run's own directory there (remote_secret, endpoints, stub_embed_start): the agent
# token, the listener token, the Postgres URL with its password and the embedder's api-key. The
# seed phases that run on this pod -- loop-seed-check, loop-seed-export and seed-finish -- read
# theirs from the run's directory here (local_secret), and each is removed when the seed ends,
# as the passfile is removed with the psql call that read it. `down` removes the load machine's,
# so a deployment that is turned off leaves no token and no password on a disk that outlives it.
#
# Dispatch's identity is DISPATCH_IDENTITY=header:X-Dispatch-User with
# DISPATCH_IDENTITY_HEADER_TRUSTED=1 and a shared agent token, as stack.sh's start_dispatch sets
# them: the deployment has no front door, no Tailscale and no OAuth, and the report says so. Its
# embedder is loadgen stub-embed on the load machine: DISPATCH_EMBEDDER=azure,
# DISPATCH_AZURE_EMBED_ENDPOINT at the stub's https address, DISPATCH_AZURE_EMBED_KEY,
# DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000 (production's quota) and SSL_CERT_FILE at the
# certificate the stub wrote.
#
# Nothing of the deployment is named here. Every machine, address, port, image, credential and
# production address comes from the deployment file --config names, because the deployment's own
# shape has already changed twice under this issue (a third machine for NATS and the hub
# listener in dispatch://INFRA-1051's later version) and will change again. The file is one JSON
# object, and vm/deployment.example.json beside this script is one: every key read below, each
# optional one at the default named below, with placeholder machines, addresses and credentials
# throughout. Copy that file and edit it.
#
# cloudsql.expect is read as it is written: each key is a path into the Cloud SQL Admin API's
# answer and each value what that path must read, so a change of production's instance is a
# change of the deployment file and not of this script. production_addresses are the addresses R2
# forbids; check proves each one refuses a connection from every machine. The optional keys and
# their defaults: ssh_command "ssh", ports.pprof_tunnel 16060 (the port on the load machine that
# a step's profiling tunnel listens on), pprof_tunnel_command
# "ssh -N -o BatchMode=yes -o ExitOnForwardFailure=yes" (the command that opens it, run on the
# load machine; the run's identity -i, its known_hosts under accept-new, the forward and the
# machine Dispatch runs on are appended to it, so the file names no key of its own and none of
# them is a value anybody writes into it), paths.loadgen
# "$LOADTEST_ROOT/bin/loadgen", paths.remote_loadgen "<remote_root>/loadgen", paths.nats_store
# "<remote_root>/nats", paths.cert "<remote_root>/stub-embed.pem", paths.stateful_dir
# "<remote_root's own last element>" (the directory under /mnt/stateful_partition that
# remote_root is a bind mount of), paths.cgroup "/sys/fs/cgroup/system.slice/docker-%s.scope",
# token_url, sqladmin, compute, iamcredentials and oslogin (the Google endpoints, for a test
# server), and the whole of load (below).
#
# The load a step sends, from R5 and R7. A step drives two populations at once, because the
# question this issue asks is whether production Dispatch carries the spec loop's load on top of
# production's own usual traffic:
#
#   the baseline population, dispatch://INFRA-598's 1x, which every step carries as it is: its
#   writes are drawn from seed.json's issues with the baseline's mix (production-2026-10-26:
#   comment, anchored, reply, edit and upload) and its reads from the production routes `loadgen
#   run` holds embedded;
#   the loop population, whose rates are multiplied by the step's factor: its writes are drawn
#   from the loop seed's proposals with the loop's mix (spec-loop-2026-11-03) and its reads from
#   the loop's own route mix.
#
# So a step at factor F offers baseline.events + loop.writes x F events a second, of which
# baseline.events are production's own, baseline.requests + loop.reads x F requests a second, of
# which baseline.requests are production's own, baseline.sessions flat sessions and
# loop.unit_starts x F unit starts a second. Every step names both seeds, both event mixes and
# both portions, factor 0 included: a step at factor 0 is the baseline alone because the loop's
# share of its rates is 0, not because it sends the loop nothing to draw from, and `loadgen run`
# counts the two populations apart and together, so the report shows production's own writes
# beside the loop's at every factor. load's defaults, each from R5: {"baseline": {"events": 4,
# "requests": 60, "sessions": 400, "event_mix": "production-2026-10-26"}, "loop": {"writes":
# 3.5, "reads": 38.5, "unit_starts": 1.75, "event_mix": "spec-loop-2026-11-03", "route_mix":
# "routes-spec-loop-2026-11-03.txt"}, "unit_life": "5m", "driver_topics": 614,
# "receipt_deadline": "1s"}. The sessions take their messages through the listener's relay of
# their consumers, which is the only delivery there is and the delivery R5 names ("each listener
# uses the consumer delivery the Envoy plugin uses").
#
# The loop's route_mix is a file, and `loadgen run` reads it on the machine it runs on. The
# deployment file names it by a bare name, which is read from this package's own directory here
# -- the one holding routes-spec-loop-2026-11-03.txt -- or by an absolute path, which is taken as
# given; a step puts that file in <remote_work> on the load machine and gives loadgen run the
# copy (push_route_mix). Nothing else carries it there, so a setting that names no file on this
# pod is refused with the deployment file's other values, before a container or a step is touched
# (check_route_mixes): a step started without its mix dies at its first second with its whole
# window booked. The baseline population has no route mix of this file's: -route-mix is the
# loop's reads alone.
#
# What a step records of Postgres, and when it records it. R6 asks each step for the instance's
# CPU and memory, its slowest statements and its lock waits, and the database's size at the start
# and at the end, and nothing collected the last four: a step's directory held the load's own
# files, the profiles, cgroup.json and cloudsql-cpu.json's CPU alone (dispatch://INFRA-988). So
# beside the sampler a step runs two collectors of its own, both on this pod and both reading the
# instance directly, as cloudsql-cpu does, with the database's URL in a file of mode 600 under the
# run's directory here that is removed when the step ends (pg_step_secret): `loadgen pg-size`
# reads the size after the reset of the deployment and before any load, and again once the load
# has ended, into <step>/pg-size.json; `loadgen pg-statements` starts with that first read, resets
# pg_stat_statements so the statements the step shows are the step's own writes and not the
# reset's, samples the lock waits for the length of the step, and writes <step>/pg-statements.json
# when the step stops it. Each one failing is a note and never a step failure, as cgroup-merge and
# cloudsql-cpu are: what the step measured stands without them.
#
# A step's stop takes its remote work with it. ssh carries no signal to the command it runs, so a
# series stopped on this pod with a TERM left `loadgen run` loading the deployment from the load
# machine with its whole window to go, the local processes that carried it, and the profiling
# tunnel -- each to be killed by hand, on both machines (dispatch://INFRA-988). Two things
# together end it. The load is started through an sh that records on that machine the pid of the
# loadgen itself, the process and not a shell around it, before it execs it (load_pid_file), so a
# kill over ssh reaches the load rather than an ssh that has already gone; and it is waited on in
# the background here, so a signal runs this script's trap at once rather than when that ssh
# returns, which for a step's load is an hour away. run_step traps INT and TERM as well as EXIT,
# because a bash script with no trap for a signal dies of it and never runs its EXIT trap.
#
# The run directory is ${LOADTEST_VM_ROOT:-$TMPDIR/dispatch-loadtest-vm}/<run id>: state.json
# (mode 600, the deployment file's values that the run was started with), the run's OS Login
# keypair with oslogin.imported, the second that key was last imported at (oslogin_ready),
# cgroup.jsonl, steps/, curves/ and logs/. up names the run in <root>/current, and every
# later subcommand takes that run unless --run names another.
#
# A step whose machine is stopped is discarded, never recorded: each machine stops itself 72
# hours after it starts (R11), and a machine that is gone is not a Dispatch failure. step reads
# every machine's Compute API status before the reset and again after the load; any one of them
# not RUNNING removes the step's directory, says which machine stopped, and ends the step with
# status 3, which series reports and stops on.
#
# Needs ssh, ssh-keygen, curl, jq, psql, nc (on the machines), tar, gzip, git and loadgen, and up
# also needs fixturebuckets in loadgen's directory (stack.sh setup builds both). Every subcommand
# needs --config; none creates, resizes or removes a machine or the instance.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/../common.sh"
export LC_ALL=C TZ=UTC

PACKAGE_DIR=$(cd -- "$here/.." && pwd -P)
REPO_DIR=$(cd -- "$PACKAGE_DIR/../../.." && pwd -P)

VM_ROOT=${LOADTEST_VM_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest-vm}
MAX_RUN_DURATION=259200
HEALTHZ_SECONDS=900
HEALTHZ_POLL_SECONDS=5
DB_FREE_SECONDS=60
DB_FREE_POLL_SECONDS=2
DB_TERMINATED_SECONDS=15
SSH_SECONDS=300
RUN_SLACK_SECONDS=900
STUB_EMBED_SECONDS=60
TUNNEL_SECONDS=60
TUNNEL_POLL_SECONDS=2
PPROF_TUNNEL_PORT_DEFAULT=16060
PPROF_TUNNEL_COMMAND_DEFAULT="ssh -N -o BatchMode=yes -o ExitOnForwardFailure=yes"
STATEFUL_PARTITION=/mnt/stateful_partition
REMOTE_ROOT_MOUNT_OPTIONS=exec,nosuid,nodev
TOKEN_URL_DEFAULT=http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token
SQLADMIN_DEFAULT=https://sqladmin.googleapis.com
COMPUTE_DEFAULT=https://compute.googleapis.com
IAMCREDENTIALS_DEFAULT=https://iamcredentials.googleapis.com
OSLOGIN_DEFAULT=https://oslogin.googleapis.com
OSLOGIN_KEY_SECONDS=86400
OSLOGIN_RENEW_SECONDS=7200

CONTAINERS=(
  "nats nats - -"
  "auth-proxy proxy 0.2 256m"
  "hub-listener listener - -"
  "load-listener-1 listener 0.5 512m"
  "load-listener-2 listener 0.5 512m"
  "load-listener-3 listener 0.5 512m"
  "load-listener-4 listener 0.5 512m"
  "dispatch-listener listener 0.5 512m"
  "dispatch dispatch 16 32g"
)
LOAD_LISTENERS=(load-listener-1 load-listener-2 load-listener-3 load-listener-4)
DB_HOLDERS=(dispatch dispatch-listener "${LOAD_LISTENERS[@]}" hub-listener)
CERT_IN_CONTAINER=/etc/ssl/stub-embed.pem
SECRET_VARS=" DISPATCH_AGENT_TOKEN ENVOY_TOKEN ENVOY_API_TOKEN DISPATCH_AZURE_EMBED_KEY DATABASE_URL "
PPROF_CPU_FILE=cpu.pprof
PPROF_FILES=("$PPROF_CPU_FILE" goroutines.txt heap.pprof heap.txt)

VM_NAMES=()
declare -A CONTAINER_VM=()
LOAD_VM=""
DISPATCH_VM=""
declare -A ROUTE_MIX_PUT=()
SSH_USER=""
SSH_KEY=""

utc_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
elapsed_since() { awk -v a="$1" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.1f", b - a }'; }

valid() {
  local re
  case $1 in
    run) re='^vm-[0-9]{8}t[0-9]{6}-[0-9a-f]{4}$' ;;
    image) re='^[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$' ;;
    step) re='^[A-Za-z0-9._-]{1,63}$' ;;
    factor) re='^[0-9]+(\.[0-9]+)?$' ;;
    duration) re='^[1-9][0-9]*(s|m|h)$' ;;
    port) re='^[1-9][0-9]{0,4}$' ;;
    host) re='^[A-Za-z0-9]([A-Za-z0-9.:_-]{0,252}[A-Za-z0-9])?$' ;;
    machine) re='^[A-Za-z_][A-Za-z0-9_]{0,62}$' ;;
    service_account) re='^[A-Za-z0-9][A-Za-z0-9._-]{0,127}@[A-Za-z0-9][A-Za-z0-9.-]{0,252}$' ;;
    name) re='^[A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?$' ;;
    path) re='^/[A-Za-z0-9._/-]{0,255}$' ;;
    address) re='^[A-Za-z0-9]([A-Za-z0-9.:_-]{0,252}[A-Za-z0-9])?:[1-9][0-9]{0,4}$' ;;
    number) re='^[0-9]+(\.[0-9]+)?$' ;;
    *) die "valid: no kind $1" ;;
  esac
  [[ $2 =~ $re ]]
}

duration_seconds() {
  local n=${1%?}
  case $1 in
    0) echo 0 ;;
    *s) echo "$n" ;;
    *m) echo $((n * 60)) ;;
    *h) echo $((n * 3600)) ;;
    *) die "'$1' is not a whole number of s, m or h" ;;
  esac
}


declare -A OPT=()
POS=()

parse() {
  local vflags=" $1 " bflags=" $2 " flag
  shift 2
  OPT=() POS=()
  while [ $# -gt 0 ]; do
    case $1 in
      --*)
        flag=${1#--}
        if [[ $vflags == *" $flag "* ]]; then
          [ $# -ge 2 ] || die "$CMD: --$flag needs a value"
          [ -z "${OPT[$flag]+set}" ] || die "$CMD: --$flag is given twice"
          OPT[$flag]=$2
          shift 2
        elif [[ $bflags == *" $flag "* ]]; then
          OPT[$flag]=1
          shift
        else
          die "$CMD takes no $1 (vm.sh with no arguments prints the usage)"
        fi
        ;;
      *)
        POS+=("$1")
        shift
        ;;
    esac
  done
  [ -n "${OPT[config]:-}" ] || die "$CMD: --config is required: name the deployment's JSON file (there is no default; the deployment is dispatch://INFRA-1051's, and nothing of it is named in this script)"
  CONFIG=$(abs_file --config "${OPT[config]}")
  jq -e . "$CONFIG" >/dev/null 2>&1 || die "$CMD: --config $CONFIG is not readable JSON"
  cfg_load
  check_placement
  check_route_mixes
}

positional() {
  [ ${#POS[@]} -eq "$1" ] || die "$CMD takes $2 (got ${#POS[@]} arguments: ${POS[*]:-none})"
}


CFG_FILE="" CFG_TEXT="" CFG_LOADED=""
declare -A CFG_TYPE=() CFG_VALUE=()

# shellcheck disable=SC2016 # a jq program, not a shell expansion
CFG_DUMP='if length == 1 and (.[0] | type) == "object" then .[0] | (
  (. as $doc
    | paths
    | . as $p
    | ($doc | getpath($p)) as $v
    | (if ($v | type) == "string" and ($v | explode | any(. == 0)) then "nul" else ($v | type) end) as $t
    | ($p | map(if type == "number" then "[\(.)]"
        elif test("^[A-Za-z_][A-Za-z0-9_]*$") then ".\(.)"
        else "[\(tojson)]" end) | join("")),
      $t,
      (if $t == "string" then $v elif $t == "number" or $v == true then ($v | tojson) else "" end)
    | ., "\u0000"),
  "end", "\u0000")
else empty end'

cfg_load() {
  CFG_FILE=$CONFIG CFG_TEXT="" CFG_LOADED=""
  cfg_current || true
}

cfg_current() {
  local text="" status=2
  [ -n "$CFG_FILE" ] && [ "$CFG_FILE" = "$CONFIG" ] || return 1
  { IFS= read -r -d '' text; status=$?; } 2>/dev/null <"$CONFIG" || true
  ((status == 1)) && [ -n "$text" ] || return 1
  [ "$text" = "$CFG_TEXT" ] || cfg_parse "$text"
  [ -n "$CFG_LOADED" ]
}

cfg_parse() {
  local fields=() i
  CFG_TEXT=$1 CFG_LOADED="" CFG_TYPE=() CFG_VALUE=()
  mapfile -d '' -t fields < <(jq -s -j "$CFG_DUMP" <<<"$1" 2>/dev/null)
  ((${#fields[@]} % 3 == 1)) && [ "${fields[-1]}" = end ] || return 0
  for ((i = 0; i + 3 < ${#fields[@]}; i += 3)); do
    CFG_TYPE[${fields[i]}]=${fields[i + 1]}
    CFG_VALUE[${fields[i]}]=${fields[i + 2]}
  done
  CFG_LOADED=1
}

cfg_read() {
  local rest=$1 path="" step kind key type=object
  local name_re='^\.([A-Za-z_][A-Za-z0-9_]*)(.*)$' key_re='^\["([^"\\[:cntrl:]]*)"\](.*)$'
  local index_re='^\[(0|[1-9][0-9]*)\](.*)$' ident_re='^[A-Za-z_][A-Za-z0-9_]*$'
  CFG_READ="" CFG_OUT=""
  [[ $rest == .* ]] && cfg_current || return 1
  while [ -n "$rest" ]; do
    if [[ $rest =~ $name_re ]]; then
      step=.${BASH_REMATCH[1]} kind=name rest=${BASH_REMATCH[2]}
    elif [[ $rest =~ $key_re ]]; then
      key=${BASH_REMATCH[1]} kind=name rest=${BASH_REMATCH[2]}
      step="[\"$key\"]"
      [[ ! $key =~ $ident_re ]] || step=.$key
    elif [[ $rest =~ $index_re ]]; then
      step="[${BASH_REMATCH[1]}]" kind=index rest=${BASH_REMATCH[2]}
    else
      return 1
    fi
    case $type:$kind in
      object:name | array:index)
        path+=$step
        type=${CFG_TYPE[$path]-absent}
        ;;
      null:* | absent:*) ;;
      *) return 1 ;;
    esac
  done
  CFG_OUT=""
  case $type in
    string | number | boolean) CFG_READ=${CFG_VALUE[$path]} ;;
    null | absent) ;;
    *) return 1 ;;
  esac
  [ "$type" = boolean ] && [ -z "$CFG_READ" ] || [ "$type" = null ] || [ "$type" = absent ] ||
    CFG_OUT=$CFG_READ$'\n'
  while [[ $CFG_READ == *$'\n' ]]; do CFG_READ=${CFG_READ%$'\n'}; done
}

cfg() {
  local v
  if cfg_read "$1"; then
    v=$CFG_READ
  else
    v=$(jq -r "$1 // empty" "$CONFIG") || die "reading $1 from $CONFIG failed"
  fi
  if [ -z "$v" ]; then
    [ $# -ge 2 ] || die "the deployment file $CONFIG names no $1"
    v=$2
  fi
  printf '%s\n' "$v"
}

cfg_valid() {
  local v
  v=$(cfg "$2" "${3-}")
  valid "$1" "$v" || die "the deployment file $CONFIG gives $2 as '$v', which is not a $1"
  printf '%s\n' "$v"
}

vm_host() { cfg_valid host ".vms.$1.host"; }
vm_instance() { cfg_valid name ".vms.$1.instance"; }

vm_ssh() {
  [ -n "$SSH_USER" ] || die "vm_ssh: no OS Login user yet; oslogin_ready runs before the first ssh of a subcommand"
  printf '%s@%s\n' "$SSH_USER" "$(vm_host "$1")"
}

vm_keys() { jq -r '.vms // {} | keys_unsorted[]' "$CONFIG"; }

container_vm_configured() {
  if cfg_read ".containers[\"$1\"]"; then
    printf '%s' "$CFG_OUT"
    return 0
  fi
  jq -r --arg role "$1" ".containers[\$role] // empty" "$CONFIG" ||
    die "reading .containers from $CONFIG failed"
}

check_placement() {
  local role vm name all used=" " unused="" extra=""
  mapfile -t VM_NAMES < <(vm_keys)
  ((${#VM_NAMES[@]})) ||
    die "the deployment file $CONFIG names no machine: .vms holds one object per machine, each with the host the others reach it at and its Compute instance name"
  for name in "${VM_NAMES[@]}"; do
    valid machine "$name" ||
      die "the deployment file $CONFIG names a machine '$name': a machine's name is a key of .vms and reaches this script's jq paths, so it holds letters, digits and '_' alone and does not start with a digit"
  done
  all=" ${VM_NAMES[*]} "
  CONTAINER_VM=()
  for role in "${CONTAINERS[@]%% *}"; do
    vm=$(container_vm_configured "$role")
    [ -n "$vm" ] ||
      die "the deployment file $CONFIG does not say which machine the container $role runs on: give .containers a \"$role\" naming one of its machines (${VM_NAMES[*]})"
    [[ $all == *" $vm "* ]] ||
      die "the deployment file $CONFIG runs the container $role on the machine '$vm', which is none of its machines (${VM_NAMES[*]})"
    CONTAINER_VM[$role]=$vm
    [[ $used == *" $vm "* ]] || used+="$vm "
  done
  for name in "${VM_NAMES[@]}"; do
    [[ $used == *" $name "* ]] || unused+="${unused:+, }$name"
  done
  [ -z "$unused" ] ||
    die "the deployment file $CONFIG names the machine $unused, which no container of this deployment runs on: give it one in .containers, or drop it from .vms"
  while read -r role; do
    [ -n "$role" ] || continue
    [ -z "${CONTAINER_VM[$role]+set}" ] || continue
    extra+="${extra:+, }$role"
  done < <(jq -r '.containers // {} | keys_unsorted[]' "$CONFIG")
  [ -z "$extra" ] ||
    die "the deployment file $CONFIG places the container $extra, which this deployment does not run: its containers are ${CONTAINERS[*]%% *}"
  LOAD_VM=$(cfg_valid machine .load_vm)
  [[ $all == *" $LOAD_VM "* ]] ||
    die "the deployment file $CONFIG gives load_vm as '$LOAD_VM', which is none of its machines (${VM_NAMES[*]}): load_vm names the machine the load runs from, where loadgen, the stub embedder and a step's profiling tunnel live"
  DISPATCH_VM=${CONTAINER_VM[dispatch]}
}

route_mix_path() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s/%s\n' "$PACKAGE_DIR" "$1" ;;
  esac
}

loop_route_mix() { load_value loop.route_mix routes-spec-loop-2026-11-03.txt; }

check_route_mixes() {
  local value path name
  value=$(loop_route_mix)
  [ -n "$value" ] || return 0
  path=$(route_mix_path "$value")
  if [ ! -f "$path" ] || [ ! -r "$path" ]; then
    die "the deployment file $CONFIG gives load.loop.route_mix as '$value', which is no readable file on this pod: $path. A route mix is read by the loadgen that runs on the $LOAD_VM VM, out of the copy a step puts there from this file, so a step would read no route mix and end at its first second. Name a file of $PACKAGE_DIR, or an absolute path on this pod."
  fi
  name=${path##*/}
  valid name "$name" ||
    die "the deployment file $CONFIG gives load.loop.route_mix as '$value', whose file name '$name' is the name a step writes the copy on the $LOAD_VM VM under: it holds letters, digits, '.', '_' and '-', and at most 63 of them"
}

container_vm() {
  [ -n "${CONTAINER_VM[$1]:-}" ] || die "no container $1 in the deployment's container table"
  printf '%s\n' "${CONTAINER_VM[$1]}"
}

port_of() { cfg_valid port ".ports.$1"; }

load_listener_port() {
  local v
  if cfg_read ".ports.load_listeners[$(($1 - 1))]"; then
    v=$CFG_READ
  else
    v=$(jq -r ".ports.load_listeners[$(($1 - 1))] // empty" "$CONFIG")
  fi
  [ -n "$v" ] || die "the deployment file $CONFIG gives no ports.load_listeners[$(($1 - 1))]: name a port for each of the ${#LOAD_LISTENERS[@]} load listeners"
  valid port "$v" || die "the deployment file $CONFIG gives ports.load_listeners[$(($1 - 1))] as '$v', which is not a port"
  printf '%s\n' "$v"
}

remote_root() { cfg_valid path .paths.remote_root; }
nats_store() { cfg_valid path .paths.nats_store "$(remote_root)/nats"; }
cert_path() { cfg_valid path .paths.cert "$(remote_root)/stub-embed.pem"; }
remote_loadgen() { cfg_valid path .paths.remote_loadgen "$(remote_root)/loadgen"; }
remote_fixturebuckets() { printf '%s/fixturebuckets\n' "$(remote_root)"; }
remote_work() { cfg_valid path .paths.remote_work "$(remote_root)/work"; }

production_seed() { printf '%s/seed.json\n' "$(remote_work)"; }

pg_url() {
  printf 'postgres://%s:%s@%s\n' "$(cfg .cloudsql.user)" "$(cfg .cloudsql.password)" "$(pg_url_tail "$1")"
}

pg_url_bare() {
  printf 'postgres://%s@%s\n' "$(cfg .cloudsql.user)" "$(pg_url_tail "$1")"
}

pg_url_tail() {
  printf '%s:%s/%s?sslmode=%s\n' "$(cfg_valid host .cloudsql.host)" \
    "$(cfg_valid port .cloudsql.port 5432)" "$1" "$(cfg .cloudsql.sslmode require)"
}

dispatch_url() { printf 'http://%s:%s\n' "$(vm_host "$DISPATCH_VM")" "$(port_of dispatch)"; }
listener_url() { printf 'http://%s:%s\n' "$(vm_host "$(container_vm dispatch-listener)")" "$(port_of listener)"; }
nats_url() { printf 'nats://%s:%s\n' "$(vm_host "$(container_vm nats)")" "$(port_of nats)"; }
nats_mon_url() { printf 'http://%s:%s\n' "$(vm_host "$(container_vm nats)")" "$(port_of nats_monitor)"; }
pprof_url() { cfg .pprof_url "http://$(vm_host "$DISPATCH_VM"):$(port_of pprof)"; }
stub_embed_url() { printf 'https://%s:%s\n' "$(vm_host "$LOAD_VM")" "$(port_of stub_embed)"; }


ssh_cmd() {
  local raw
  raw=$(cfg .ssh_command ssh)
  read -r -a SSH <<<"$raw"
  ((${#SSH[@]})) || die "the deployment file $CONFIG gives an empty ssh_command"
  [ -n "$SSH_KEY" ] || die "ssh_cmd: no OS Login key yet; oslogin_ready runs before the first ssh of a subcommand"
  SSH+=(-F /dev/null -i "$SSH_KEY"
    -o StrictHostKeyChecking=accept-new -o "UserKnownHostsFile=$RUN_DIR/known_hosts")
}

remote_argv() {
  local arg out=
  for arg in "$@"; do
    out+=" '${arg//\'/\'\\\'\'}'"
  done
  printf '%s' "${out# }"
}

on_vm() {
  local vm=$1
  shift
  ssh_cmd
  timeout "$SSH_SECONDS" "${SSH[@]}" "$(vm_ssh "$vm")" "$(remote_argv "$@")"
}

on_vm_for() {
  local seconds=$1 vm=$2
  shift 2
  ssh_cmd
  timeout "$seconds" "${SSH[@]}" "$(vm_ssh "$vm")" "$(remote_argv "$@")"
}

put_file() {
  local vm=$1 file=$2 dest=$3 mode=${4:-600}
  # shellcheck disable=SC2016 # expanded by the VM's sh
  on_vm "$vm" sh -c 'mkdir -p -- "$(dirname -- "$1")" && umask 077 && cat >"$1.new" && chmod "$2" "$1.new" && mv -f -- "$1.new" "$1"' sh "$dest" "$mode" <"$file" ||
    die "copying $file to $vm as $dest failed"
}

get_file() {
  local vm=$1 source=$2 dest=$3
  on_vm "$vm" cat -- "$source" >"$dest" || die "reading $source from $vm failed"
}

docker_on() {
  local vm=$1
  shift
  on_vm "$vm" sudo docker "$@"
}


google_token() {
  local url token
  url=$(cfg .token_url "$TOKEN_URL_DEFAULT")
  token=$(curl -fsS --max-time 30 -H 'Metadata-Flavor: Google' "$url" | jq -r '.access_token // empty') ||
    die "reading an access token from $url failed"
  [ -n "$token" ] || die "the metadata server at $url answered no access_token"
  printf '%s\n' "$token"
}

gapi() {
  local status
  set +e +o pipefail
  printf 'header = "Authorization: Bearer %s"\n' "$(google_token)" |
    curl -fsS --max-time 60 --config - "$1"
  status=${PIPESTATUS[1]}
  set -e -o pipefail
  [ "$status" = 0 ] || die "GET $1 failed"
}

gcurl() {
  local token=$1 url=$2 status
  shift 2
  set +e +o pipefail
  printf 'header = "Authorization: Bearer %s"\n' "$token" |
    curl -fsS --max-time 60 --config - "$@" "$url" 2>&1
  status=${PIPESTATUS[1]}
  set -e -o pipefail
  return "$status"
}

instance_json() {
  gapi "$(cfg .sqladmin "$SQLADMIN_DEFAULT")/v1/projects/$(cfg_valid name .project)/instances/$(cfg_valid name .cloudsql.instance)"
}

vm_json() {
  gapi "$(cfg .compute "$COMPUTE_DEFAULT")/compute/v1/projects/$(cfg_valid name .project)/zones/$(cfg_valid name .zone)/instances/$(vm_instance "$1")"
}

vm_status() {
  local json
  json=$(vm_json "$1" 2>/dev/null) || return 0
  jq -r '.status // empty' <<<"$json"
}

vms_running() {
  local vm status
  VMS_STOPPED=""
  for vm in "${VM_NAMES[@]}"; do
    status=$(vm_status "$vm")
    [ "$status" = RUNNING ] || VMS_STOPPED+="${VMS_STOPPED:+, }the $vm VM $(vm_instance "$vm") is ${status:-unreadable}"
  done
  [ -z "$VMS_STOPPED" ]
}


oslogin_key_left() {
  local at
  at=$(cat -- "$RUN_DIR/oslogin.imported" 2>/dev/null || true)
  [[ $at =~ ^[0-9]+$ ]] || { printf '0\n'; return 0; }
  printf '%s\n' "$((at + OSLOGIN_KEY_SECONDS - $(date -u +%s)))"
}

oslogin_ready() {
  if [ -n "$SSH_USER" ] && (($(oslogin_key_left) > OSLOGIN_RENEW_SECONDS)); then
    return 0
  fi
  local account project key pub token answer user url body now expires
  account=$(cfg_valid service_account .login_service_account)
  project=$(cfg_valid name .project)
  key=$RUN_DIR/oslogin
  pub=$key.pub
  if [ ! -f "$key" ] || [ ! -f "$pub" ]; then
    rm -f -- "$key" "$pub"
    (umask 077 && ssh-keygen -q -t ed25519 -N '' -C "$RUN" -f "$key" </dev/null) ||
      die "OS Login: making the run's own keypair at $key failed; nothing of this deployment can be reached without it"
  fi

  url="$(cfg .iamcredentials "$IAMCREDENTIALS_DEFAULT")/v1/projects/-/serviceAccounts/$account:generateAccessToken"
  body='{"scope":["https://www.googleapis.com/auth/cloud-platform"],"lifetime":"3600s"}'
  answer=$(gcurl "$(google_token)" "$url" -X POST -H 'Content-Type: application/json' -d "$body") ||
    die "OS Login step 1 of 4: minting an access token for $account at $url failed: ${answer:-no answer}"
  token=$(jq -r '.accessToken // empty' <<<"$answer" 2>/dev/null || true)
  [ -n "$token" ] ||
    die "OS Login step 1 of 4: $url answered no accessToken for $account; this pod's own identity must hold roles/iam.serviceAccountTokenCreator on it"

  now=$(date -u +%s)
  expires=$((now + OSLOGIN_KEY_SECONDS))000000
  url="$(cfg .oslogin "$OSLOGIN_DEFAULT")/v1/users/$account:importSshPublicKey?projectId=$project"
  body=$(jq -n --arg key "$(cat -- "$pub")" --arg expires "$expires" '{key: $key, expirationTimeUsec: $expires}') ||
    die "OS Login step 2 of 4: reading the run's public key $pub failed"
  answer=$(gcurl "$token" "$url" -X POST -H 'Content-Type: application/json' -d "$body") ||
    die "OS Login step 2 of 4: importing $pub for $account at $url failed: ${answer:-no answer}"
  printf '%s\n' "$now" >"$RUN_DIR/oslogin.imported" ||
    die "OS Login step 2 of 4: recording the import at $RUN_DIR/oslogin.imported failed; without it no later step can read how much of the key's life is left"

  url="$(cfg .oslogin "$OSLOGIN_DEFAULT")/v1/users/$account/loginProfile?projectId=$project"
  answer=$(gcurl "$token" "$url") ||
    die "OS Login step 3 of 4: reading the login profile of $account at $url failed: ${answer:-no answer}"
  user=$(jq -r '.posixAccounts[0].username // empty' <<<"$answer" 2>/dev/null || true)
  [ -n "$user" ] ||
    die "OS Login step 3 of 4: $url gave $account no POSIX account, so there is no user to ssh as"
  valid name "$user" ||
    die "OS Login step 3 of 4: $url gave $account the POSIX user '$user', which is not a name"
  SSH_USER=$user
  SSH_KEY=$key
  note "OS Login: every ssh of run $RUN goes as $SSH_USER with $SSH_KEY, which $account holds for $((OSLOGIN_KEY_SECONDS / 3600)) h from now; the work that needs ssh imports it again when under $((OSLOGIN_RENEW_SECONDS / 3600)) h of that is left"
}


container_part() {
  local line fields
  for line in "${CONTAINERS[@]}"; do
    read -r -a fields <<<"$line"
    [ "${fields[0]}" = "$1" ] || continue
    printf '%s\n' "${fields[$(($2 - 1))]}"
    return 0
  done
  die "no container $1 in the deployment's container table"
}

container_image_key() { container_part "$1" 2; }
container_cpus() { container_part "$1" 3; }
container_memory() { container_part "$1" 4; }

container_image() {
  local key image
  key=$(container_image_key "$1")
  image=$(cfg ".images.$key")
  valid image "$image" ||
    die "the deployment file $CONFIG gives images.$key as '$image'; every container is started by digest (registry/repository@sha256:<64 hex>), never by a tag"
  printf '%s\n' "$image"
}

nanocpus() {
  [ "$1" != - ] || { echo 0; return 0; }
  awk -v c="$1" 'BEGIN { printf "%d\n", c * 1000000000 }'
}

membytes() {
  case $1 in
    -) echo 0 ;;
    *m) echo $((${1%m} * 1024 * 1024)) ;;
    *g) echo $((${1%g} * 1024 * 1024 * 1024)) ;;
    *) die "container memory '$1' is neither a number of m nor of g" ;;
  esac
}

VM_LISTENER_AUDIENCE=envoy-listener-loadtest
container_env() {
  local role=$1
  case $role in
    dispatch)
      cat <<EOF
DATABASE_URL=postgres://$(cfg .cloudsql.user):$(cfg .cloudsql.password)@127.0.0.1:$(port_of proxy)/$(cfg .cloudsql.database dispatch)?sslmode=disable
DISPATCH_AGENT_TOKEN=$(cfg .secrets.dispatch_token)
DISPATCH_IDENTITY=header:X-Dispatch-User
DISPATCH_IDENTITY_HEADER_TRUSTED=1
DISPATCH_LISTEN_HOST=0.0.0.0
DISPATCH_PORT=$(port_of dispatch)
DISPATCH_SERVER_URL=$(dispatch_url)
DISPATCH_PPROF_PORT=$(port_of pprof)
NATS_URLS=$(nats_url)
ENVOY_MACHINE_ID=dispatch
ENVOY_ALLOW_REMOTE_NATS=1
ENVOY_URL=$(listener_url)
ENVOY_TOKEN=$(cfg .secrets.listener_token)
ENVOY_ACCOUNT_GOOGLE_AUDIENCE=$VM_LISTENER_AUDIENCE
DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=$(stub_embed_url)
DISPATCH_AZURE_EMBED_KEY=$(cfg .secrets.embed_key)
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=$(cfg .embed_tokens_per_minute 1000000)
SSL_CERT_FILE=$CERT_IN_CONTAINER
EOF
      ;;
    dispatch-listener | hub-listener | load-listener-*)
      cat <<EOF
PORT=$(listener_port "$role")
ENVOY_LISTEN_HOST=0.0.0.0
ENVOY_MACHINE_ID=$role
NATS_URLS=$(nats_url)
ENVOY_ALLOW_REMOTE_NATS=1
ENVOY_API_TOKEN=$(cfg .secrets.listener_token)
ENVOY_OIDC_GOOGLE_AUDIENCE=$VM_LISTENER_AUDIENCE
ENVOY_OIDC_GOOGLE_ACCOUNTS=$(cfg_valid service_account .dispatch_service_account)
ENVOY_DISPATCH_PRINCIPAL=$(cfg_valid service_account .dispatch_service_account)
EOF
      ;;
  esac
}

listener_port() {
  case $1 in
    dispatch-listener) port_of listener ;;
    hub-listener) port_of hub_listener ;;
    load-listener-*) load_listener_port "${1##*-}" ;;
    *) die "no listener port for $1" ;;
  esac
}

container_run_args() {
  local role=$1 cpus memory image
  cpus=$(container_cpus "$role") memory=$(container_memory "$role") image=$(container_image "$role")
  printf '%s\n' --name "$role" --detach --restart no
  [ "$cpus" = - ] || printf '%s\n' --cpus "$cpus"
  [ "$memory" = - ] || printf '%s\n' --memory "$memory"
  case $role in
    dispatch)
      printf '%s\n' --network host
      printf '%s\n' --volume "$(cert_path):$CERT_IN_CONTAINER:ro"
      printf '%s\n' --env-file "$(container_env_file "$role")"
      ;;
    auth-proxy)
      printf '%s\n' --publish "127.0.0.1:$(port_of proxy):$(port_of proxy)"
      ;;
    nats)
      printf '%s\n' --publish "$(port_of nats):$(port_of nats)"
      printf '%s\n' --publish "$(port_of nats_monitor):$(port_of nats_monitor)"
      printf '%s\n' --volume "$(nats_store):/data"
      ;;
    dispatch-listener | hub-listener | load-listener-*)
      printf '%s\n' --publish "$(listener_port "$role"):$(listener_port "$role")"
      printf '%s\n' --env-file "$(container_env_file "$role")"
      ;;
  esac
  [ "$role" = dispatch ] && printf '%s\n' --entrypoint envoy-dispatch
  printf '%s\n' "$image"
  case $role in
    nats)
      printf '%s\n' -js -sd /data -p "$(port_of nats)" -m "$(port_of nats_monitor)"
      ;;
    auth-proxy)
      printf '%s\n' --address 0.0.0.0 --port "$(port_of proxy)" --private-ip "$(cfg .cloudsql.connection_name)"
      ;;
  esac
}

container_env_file() { printf '%s/env/%s.env\n' "$(remote_root)" "$1"; }

container_write_env() {
  local role=$1 tmp
  tmp=$(mktemp "$RUN_DIR/.env.XXXXXX")
  container_env "$role" >"$tmp"
  if [ -s "$tmp" ]; then
    put_file "$(container_vm "$role")" "$tmp" "$(container_env_file "$role")"
  fi
  rm -f -- "$tmp"
}

container_start() {
  local role=$1 vm args=()
  vm=$(container_vm "$role")
  container_write_env "$role"
  docker_on "$vm" rm -f "$role" >/dev/null 2>&1 || true
  mapfile -t args < <(container_run_args "$role")
  docker_on "$vm" run "${args[@]}" >/dev/null || die "starting the container $role on the $vm VM failed"
  note "$role started on the $vm VM: $(container_image "$role")"
}

container_stop() {
  local role=$1
  docker_on "$(container_vm "$role")" rm -f "$role" >/dev/null 2>&1 || true
}

nats_provision() {
  local vm
  vm=$(container_vm nats)
  # shellcheck disable=SC2016 # expanded by the NATS machine's sh
  on_vm "$vm" sh -c 'i=0; until "$1" -url "$2"; do i=$((i + 1)); [ "$i" -lt 60 ] || exit 1; sleep 1; done' \
    sh "$(remote_fixturebuckets)" "nats://127.0.0.1:$(port_of nats)" >/dev/null ||
    die "fixturebuckets could not give NATS on the $vm VM the buckets a listener copies"
  note "NATS on the $vm VM holds the buckets a listener copies (fixturebuckets)"
}


stub_embed_start() {
  local cert=$RUN_DIR/stub-embed.pem remote work key_file
  work=$(remote_work)
  remote=$(remote_loadgen)
  on_vm "$LOAD_VM" mkdir -p -- "$work" || die "making $work on the $LOAD_VM VM failed"
  stub_embed_stop
  key_file=$(remote_secret embed-key "$(cfg .secrets.embed_key)")
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  on_vm "$LOAD_VM" sh -c 'rm -f "$3"; nohup setsid "$1" stub-embed -key-file "$2" -listen "$4" -cert-out "$3" -host "$5" >"$6/stub-embed.log" 2>&1 </dev/null & echo "$!" >"$6/stub-embed.pid"' \
    sh "$remote" "$key_file" "$work/stub-embed.pem" "0.0.0.0:$(port_of stub_embed)" "$(vm_host "$LOAD_VM")" "$work" ||
    die "starting loadgen stub-embed on the $LOAD_VM VM failed"
  local waited=0
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  until on_vm "$LOAD_VM" sh -c 'test -s "$1"' sh "$work/stub-embed.pem" 2>/dev/null; do
    ((waited < STUB_EMBED_SECONDS)) || die "loadgen stub-embed wrote no certificate at $work/stub-embed.pem on the $LOAD_VM VM within $STUB_EMBED_SECONDS s; its output is $work/stub-embed.log there"
    sleep 2
    waited=$((waited + 2))
  done
  get_file "$LOAD_VM" "$work/stub-embed.pem" "$cert"
  put_file "$DISPATCH_VM" "$cert" "$(cert_path)" 644
  note "the stub embedder serves $(stub_embed_url) on the $LOAD_VM VM; its certificate is $(cert_path) on the $DISPATCH_VM VM"
}

stub_embed_stop() {
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  on_vm "$LOAD_VM" sh -c 'pid=$(cat "$1/stub-embed.pid" 2>/dev/null); kill -TERM "$pid" 2>/dev/null; exit 0' \
    sh "$(remote_work)" >/dev/null 2>&1 || true
}


# psql_at DATABASE STATEMENT [NAME=VALUE...]: STATEMENT's output from the database DATABASE.
# Each NAME=VALUE is a psql variable: in STATEMENT, :'NAME' is VALUE as a string literal and
# :"NAME" is VALUE as an identifier, each written by psql itself with libpq's PQescapeLiteral or
# PQescapeIdentifier. Such a literal reads as written whatever the server's
# standard_conforming_strings (a value with a backslash becomes an escape string, E'...'), and
# neither ends early at a quote in VALUE. The database names below are the deployment file's
# cloudsql.database and cloudsql.template, which nothing here checks, so each reaches a statement
# only so. psql reads variables only in a script, not in -c, so STATEMENT goes on standard input.
psql_at() {
  local database=$1 statement=$2 passfile rc=0 variable
  local -a variables=()
  shift 2
  for variable in "$@"; do variables+=(-v "$variable"); done
  passfile=$(pg_passfile)
  PGPASSFILE=$passfile psql "$(pg_url_bare "$database")" -v ON_ERROR_STOP=1 -Atq "${variables[@]}" -f - <<<"$statement" || rc=$?
  rm -f -- "$passfile"
  return "$rc"
}

pg_passfile() {
  local user password path
  user=$(pg_passfile_field "$(cfg .cloudsql.user)")
  password=$(pg_passfile_field "$(cfg .cloudsql.password)")
  path=$(mktemp "$RUN_DIR/.pgpass.XXXXXX") || die "making a passfile in $RUN_DIR failed"
  printf '*:*:*:%s:%s\n' "$user" "$password" >"$path" || die "writing the passfile $path failed"
  printf '%s\n' "$path"
}

pg_passfile_field() {
  local v=${1//\\/\\\\}
  printf '%s\n' "${v//:/\\:}"
}

db_exists() {
  local got errors said rc=0
  errors=$(mktemp "$RUN_DIR/.dberr.XXXXXX") || die "making a file for psql's errors in $RUN_DIR failed"
  got=$(psql_at postgres "select 1 from pg_database where datname = :'database'" "database=$1" 2>"$errors") || rc=$?
  said=$(<"$errors")
  said=${said//$'\n'/ }
  rm -f -- "$errors"
  ((rc == 0)) ||
    die "asking the instance whether it holds the database $1 failed: psql exited $rc and said '${said:-nothing}'. Whether the instance holds $1 is unknown, and this script reads an unknown as neither a yes nor a no: run the command again once the instance answers."
  [ "$got" = 1 ]
}


DB_SESSIONS_SEEN=""
db_sessions() {
  local got
  got=$(psql_at postgres "select count(*) from pg_stat_activity where datname = :'database' and pid <> pg_backend_pid()" "database=$1") || got=""
  if [[ $got =~ ^[0-9]+$ ]]; then
    DB_SESSIONS_SEEN=$got
    return 0
  fi
  DB_SESSIONS_SEEN="an unknown number of"
  return 1
}

db_wait_free() {
  local database=$1 bound=$2 waited=0
  while :; do
    db_sessions "$database" || return 1
    if [ "$DB_SESSIONS_SEEN" = 0 ]; then return 0; fi
    ((waited < bound)) || return 1
    sleep "$DB_FREE_POLL_SECONDS"
    waited=$((waited + DB_FREE_POLL_SECONDS))
  done
}

db_free() {
  local database=$1
  if db_wait_free "$database" "$DB_FREE_SECONDS"; then return 0; fi
  note "$DB_SESSIONS_SEEN sessions are still attached to the database $database after $DB_FREE_SECONDS s, which is what the proxy of a stopped container leaves behind; ending them"
  psql_at postgres "select pg_terminate_backend(pid) from pg_stat_activity where datname = :'database' and pid <> pg_backend_pid()" "database=$database" >/dev/null ||
    note "ending the sessions attached to the database $database failed; what follows is left to the server's own with (force)"
  db_wait_free "$database" "$DB_TERMINATED_SECONDS" ||
    note "$DB_SESSIONS_SEEN sessions are still attached to the database $database after they were ended"
  return 0
}

db_drop() {
  local database=$1
  db_free "$database"
  psql_at postgres 'drop database if exists :"database" with (force)' "database=$database" >/dev/null || {
    db_sessions "$database" || true
    die "drop database $database failed: $DB_SESSIONS_SEEN sessions were attached to it when the server refused, and its own error is above"
  }
}

db_rename() {
  local database=$1 template=$2
  db_free "$database"
  psql_at postgres 'alter database :"database" rename to :"template"' "database=$database" "template=$template" >/dev/null || {
    db_sessions "$database" || true
    die "renaming the database $database to $template failed: $DB_SESSIONS_SEEN sessions were attached to $database when the server refused, and its own error is above"
  }
}

db_create() {
  psql_at postgres 'create database :"database"' "database=$1" >/dev/null
}

db_create_from() {
  psql_at postgres 'create database :"database" template :"template"' "database=$1" "template=$2" >/dev/null
}


wait_hub_listener_ready() {
  local vm url deadline=$((EPOCHSECONDS + HEALTHZ_SECONDS))
  vm=$(container_vm hub-listener)
  url="http://127.0.0.1:$(listener_port hub-listener)/readyz"
  until on_vm_for 15 "$vm" curl -fsS --max-time 5 "$url" >/dev/null 2>&1; do
    ((EPOCHSECONDS < deadline)) ||
      die "hub-listener /readyz on the $vm VM did not confirm startup within $HEALTHZ_SECONDS s; check its log before starting Dispatch"
    sleep "$HEALTHZ_POLL_SECONDS"
  done
}

wait_healthz() {
  local waited=0 body state
  while :; do
    if body=$(curl -fsS --max-time 10 "$(dispatch_url)/healthz" 2>/dev/null) &&
      jq -e '.ok and .nats' >/dev/null 2>&1 <<<"$body"; then
      note "Dispatch answers /healthz ok at $(dispatch_url)"
      return 0
    fi
    state=$(docker_on "$DISPATCH_VM" inspect -f '{{.State.Status}}' dispatch 2>/dev/null) || state=""
    if [ -n "$state" ] && [ "$state" != running ]; then
      note "the last of Dispatch's log on the $DISPATCH_VM VM:"
      docker_on "$DISPATCH_VM" logs --tail 20 dispatch 2>&1 | sed 's/^/    /' || true
      die "the Dispatch container on the $DISPATCH_VM VM is $state, so it will not answer /healthz at $(dispatch_url); its log is above"
    fi
    ((waited < HEALTHZ_SECONDS)) ||
      die "Dispatch did not answer /healthz ok at $(dispatch_url) within $HEALTHZ_SECONDS s (its last answer: ${body:-none})"
    sleep "$HEALTHZ_POLL_SECONDS"
    waited=$((waited + HEALTHZ_POLL_SECONDS))
  done
}


set_run() {
  RUN=$1
  RUN_DIR=$VM_ROOT/$RUN
  STATE=$RUN_DIR/state.json
  CGROUP_JSONL=$RUN_DIR/cgroup.jsonl
}

new_run() {
  local run
  run=vm-$(date -u +%Y%m%dt%H%M%S)-$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
  valid run "$run" || die "could not make a run id"
  set_run "$run"
  mkdir -p -- "$RUN_DIR/steps" "$RUN_DIR/logs"
  (umask 077 && jq -n --arg run "$run" --arg at "$(utc_now)" --arg config "$CONFIG" \
    --arg pod "${HOSTNAME:-unknown}" --argjson deployment "$(jq '{project, zone, vms, load_vm, containers, images, ports}' "$CONFIG")" \
    '{run: $run, started: $at, config_file: $config, pod: $pod, deployment: $deployment}' >"$STATE")
  printf '%s\n' "$run" >"$VM_ROOT/current"
  note "run $run: $RUN_DIR"
}

use_run() {
  local run=${OPT[run]:-}
  if [ -z "$run" ]; then
    run=$(cat -- "$VM_ROOT/current" 2>/dev/null || true)
    [ -n "$run" ] || die "$CMD: no run has been started from this pod (no $VM_ROOT/current): vm.sh up first, or name one with --run"
  fi
  valid run "$run" || die "$CMD: run id '$run' is not one vm.sh makes"
  set_run "$run"
  [ -f "$STATE" ] || die "$CMD: no $STATE: run $run was not started from this pod (LOADTEST_VM_ROOT $VM_ROOT)"
}

loadgen_local() {
  local bin
  bin=$(loadgen_bin)
  LOADTEST_ROOT=$RUN_DIR "$bin" "$@"
}

loadgen_bin() {
  printf '%s\n' "${OPT[loadgen]:-$(cfg .paths.loadgen "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/bin/loadgen")}"
}

fixturebuckets_bin() { printf '%s/fixturebuckets\n' "$(dirname -- "$(loadgen_bin)")"; }

endpoints() {
  local token_file listener_token_file pg_file
  token_file=$(remote_secret dispatch-token "$(cfg .secrets.dispatch_token)")
  listener_token_file=$(remote_secret listener-token "$(cfg .secrets.listener_token)")
  pg_file=$(remote_secret pg-url "$(pg_url "$(cfg .cloudsql.database dispatch)")")
  ENDPOINTS=(
    -allow-foreign
    -url "$(dispatch_url)" -token-file "$token_file"
    -listener "$(listener_url)" -listener-token-file "$listener_token_file"
    -nats "$(nats_url)" -nats-mon "$(nats_mon_url)"
    -pprof "${1:-$(pprof_url)}" -pg-file "$pg_file"
  )
}

remote_run() { printf '%s/runs/%s\n' "$(remote_work)" "$RUN"; }

remote_secret() {
  local name=$1 value=$2 tmp
  tmp=$(mktemp "$RUN_DIR/.secret.XXXXXX") || die "making a credential file in $RUN_DIR failed"
  printf '%s\n' "$value" >"$tmp" || die "writing the credential file $tmp failed"
  put_file "$LOAD_VM" "$tmp" "$(remote_run)/$name"
  rm -f -- "$tmp"
  printf '%s\n' "$(remote_run)/$name"
}

local_secret() {
  local name=$1 value=$2 path
  path=$RUN_DIR/$name
  rm -f -- "$path"
  (
    umask 077
    printf '%s\n' "$value" >"$path"
  ) || die "writing the credential file $path failed"
  chmod 600 -- "$path" || die "making the credential file $path mode 600 failed"
  printf '%s\n' "$path"
}

remote_secrets_remove() {
  local dir
  dir=$(remote_run)
  on_vm "$LOAD_VM" rm -rf -- "$dir" >/dev/null 2>&1 || true
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  if on_vm "$LOAD_VM" sh -c 'test -e "$1"' sh "$dir" 2>/dev/null; then
    die "down: the run's credential files at $dir on the $LOAD_VM VM could not be removed; they are still there"
  fi
  note "down: the run's credential files are removed from the $LOAD_VM VM ($dir)"
}


stateful_dir() {
  local root
  root=$(remote_root)
  printf '%s/%s\n' "$STATEFUL_PARTITION" "$(cfg_valid name .paths.stateful_dir "${root##*/}")"
}

mounted_options() {
  local vm=$1 dir=$2 opts
  # shellcheck disable=SC2016 # expanded by the VM's sh
  opts=$(on_vm "$vm" sh -c 'mount | while read -r src keyword at kind fs opts; do if [ "$keyword" = on ] && [ "$at" = "$1" ]; then printf "%s\n" "$opts"; fi; done; exit 0' sh "$dir") ||
    die "up: reading the mount table of the $vm VM failed"
  opts=${opts##*$'\n'}
  opts=${opts#(}
  printf '%s\n' "${opts%)}"
}

remote_root_mount() {
  local vm=$1 root backing opts
  root=$(remote_root)
  backing=$(stateful_dir)
  on_vm "$vm" sudo mkdir -p -- "$backing" ||
    die "up: making $backing on the $vm VM failed: it is the directory $root is a bind mount of, and $root is noexec without it"
  on_vm "$vm" sudo mkdir -p -- "$root" || die "up: making $root on the $vm VM failed"
  if [ -z "$(mounted_options "$vm" "$root")" ]; then
    on_vm "$vm" sudo mount --bind -- "$backing" "$root" ||
      die "up: bind-mounting $backing at $root on the $vm VM failed"
  else
    note "$root already carries a mount on the $vm VM: up remounts it rather than stacking a second one on it"
  fi
  on_vm "$vm" sudo mount -o "remount,bind,$REMOTE_ROOT_MOUNT_OPTIONS" -- "$backing" "$root" ||
    die "up: remounting $root $REMOTE_ROOT_MOUNT_OPTIONS on the $vm VM failed"
  # shellcheck disable=SC2016 # expanded by the VM's sh
  on_vm "$vm" sh -c 'sudo chown -- "$(id -un)" "$1"' sh "$root" ||
    die "up: giving $root on the $vm VM to the ssh user failed: every later command of this script writes there as that user"
  opts=$(mounted_options "$vm" "$root")
  [ -n "$opts" ] ||
    die "up: nothing is mounted at $root on the $vm VM after the bind mount of $backing: loadgen cannot be executed under $root there, so no step of this deployment would run"
  case ",$opts," in
    *,noexec,*)
      die "up: $root on the $vm VM is mounted $opts, which is noexec: loadgen cannot be executed under $root there, so no step of this deployment would run"
      ;;
  esac
  note "$root on the $vm VM is $backing, mounted $opts"
}


cmd_up() {
  parse "config run loadgen" "" "$@"
  positional 0 "no positional arguments"
  if [ -n "${OPT[run]:-}" ]; then use_run; else new_run; fi
  local role vm bin fixturebuckets
  bin=$(loadgen_bin)
  [ -x "$bin" ] || die "up: no loadgen at $bin: build it (packages/envoy/loadtest/stack.sh setup) or name it with --loadgen"
  fixturebuckets=$(fixturebuckets_bin)
  [ -x "$fixturebuckets" ] ||
    die "up: no fixturebuckets at $fixturebuckets, beside loadgen: build both (packages/envoy/loadtest/stack.sh setup)"
  oslogin_ready
  for vm in "${VM_NAMES[@]}"; do
    remote_root_mount "$vm"
  done
  on_vm "$(container_vm nats)" mkdir -p -- "$(nats_store)" ||
    die "up: making $(nats_store) on the $(container_vm nats) VM failed"
  on_vm "$LOAD_VM" mkdir -p -- "$(remote_work)" || die "up: making $(remote_work) on the $LOAD_VM VM failed"
  put_file "$LOAD_VM" "$bin" "$(remote_loadgen)"
  on_vm "$LOAD_VM" chmod 755 "$(remote_loadgen)" || die "chmod of $(remote_loadgen) on the $LOAD_VM VM failed"
  put_file "$(container_vm nats)" "$fixturebuckets" "$(remote_fixturebuckets)" 755
  local database
  database=$(cfg .cloudsql.database dispatch)
  if db_exists "$database"; then
    note "the instance already holds the database $database"
  else
    db_create "$database" ||
      die "up: making the database $database on the instance failed"
    note "made the database $database on the instance"
  fi
  stub_embed_start
  for role in "${CONTAINERS[@]%% *}"; do
    if [ "$role" = dispatch ]; then wait_hub_listener_ready; fi
    container_start "$role"
    [ "$role" != nats ] || nats_provision
  done
  wait_healthz
  note "up done: ${CONTAINERS[*]%% *} started; run $RUN"
}


CHECK_ROWS=""
CHECK_BAD=0

check_row() {
  local ok=yes
  [ "$2" = "$3" ] || {
    ok=no
    CHECK_BAD=$((CHECK_BAD + 1))
  }
  CHECK_ROWS+="| $1 | ${2:-(none)} | ${3:-(none)} | $ok |"$'\n'
}

check_containers() {
  local role vm got want
  for role in "${CONTAINERS[@]%% *}"; do
    vm=$(container_vm "$role")
    want="/$role $(nanocpus "$(container_cpus "$role")") $(membytes "$(container_memory "$role")") $(container_image "$role")"
    got=$(docker_on "$vm" inspect -f '{{.Name}} {{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.Config.Image}}' "$role" 2>/dev/null) || got=""
    check_row "$role name cpu memory image ($vm VM)" "$want" "$got"
  done
  got=$(docker_on "$DISPATCH_VM" inspect -f '{{.HostConfig.NetworkMode}}' dispatch 2>/dev/null) || got=""
  check_row "dispatch network mode" "host" "$got"
}

check_env() {
  local role vm found name want got line
  for role in "${CONTAINERS[@]%% *}"; do
    mapfile -t want < <(container_env "$role")
    ((${#want[@]})) || continue
    vm=$(container_vm "$role")
    found=$(docker_on "$vm" inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$role" 2>/dev/null) || found=""
    for line in "${want[@]}"; do
      name=${line%%=*}
      got=$(grep -m1 -- "^$name=" <<<"$found" || true)
      if [[ $SECRET_VARS == *" $name "* ]]; then
        check_row "$role env $name" "set" "$([ -n "$got" ] && [ "$got" != "$name=" ] && echo set || echo unset)"
      else
        check_row "$role env $name" "$line" "$got"
      fi
    done
  done
}

check_instance() {
  local json path want got
  json=$(instance_json) || json='{}'
  while IFS=$'\t' read -r path want; do
    [ -n "$path" ] || continue
    got=$(jq -r ".$path // empty" <<<"$json" 2>/dev/null || true)
    check_row "cloudsql $path" "$want" "$got"
  done < <(jq -r '(.cloudsql.expect // {}) | to_entries[] | "\(.key)\t\(.value)"' "$CONFIG")
}

check_run_duration() {
  local vm json
  for vm in "${VM_NAMES[@]}"; do
    json=$(vm_json "$vm") || json='{}'
    check_row "$vm VM scheduling.maxRunDuration seconds" "$MAX_RUN_DURATION" "$(jq -r '.scheduling.maxRunDuration.seconds // empty' <<<"$json")"
  done
}

check_production_refused() {
  local vm address host port rc
  local -a addresses=()
  mapfile -t addresses < <(jq -r '(.production_addresses // [])[]' "$CONFIG")
  for address in "${addresses[@]}"; do
    [ -n "$address" ] || continue
    valid address "$address" || die "check: production_addresses holds '$address', which is not <host>:<port>"
    host=${address%:*} port=${address##*:}
    for vm in "${VM_NAMES[@]}"; do
      rc=0
      on_vm "$vm" nc -z -w5 "$host" "$port" >/dev/null 2>&1 || rc=$?
      check_row "$vm VM to production $address" "refused" "$([ "$rc" -ne 0 ] && echo refused || echo answered)"
    done
  done
}

cmd_check() {
  parse "config run" "" "$@"
  positional 0 "no positional arguments"
  use_run
  oslogin_ready
  check_containers
  check_env
  check_instance
  check_run_duration
  check_production_refused
  printf '| check | expected | found | ok |\n| --- | --- | --- | --- |\n%s' "$CHECK_ROWS"
  note "check: the step's profiling tunnel is no row of this table. It is the harness's, not the deployment's: step opens it on the $LOAD_VM VM (port $(pprof_tunnel_port) to 127.0.0.1:$(port_of pprof) on the $DISPATCH_VM VM), proves it, and closes it when the step ends."
  if ((CHECK_BAD > 0)); then
    note "check: $CHECK_BAD of the readings differ from the specification; the table above names each"
    return 1
  fi
  note "check: every reading equals the specification"
}


seed_phase() {
  local name=$1 t0=$EPOCHREALTIME started rc=0
  shift
  started=$(utc_now)
  note "seed: $name"
  oslogin_ready
  "$@" || rc=$?
  jq -n --arg name "$name" --arg started "$started" --arg ended "$(utc_now)" \
    --argjson seconds "$(elapsed_since "$t0")" --argjson rc "$rc" \
    '{phase: $name, started: $started, ended: $ended, seconds: $seconds, exit: $rc}' >>"$RUN_DIR/seed.phases.jsonl"
  ((rc == 0)) || die "seed: $name ended with exit $rc"
  note "seed: $name done in $(elapsed_since "$t0") s"
}

seed_cleanup() {
  ((${#SEED_SECRETS[@]} == 0)) || rm -f -- "${SEED_SECRETS[@]}"
  SEED_SECRETS=()
}

cmd_seed() {
  parse "config run loadgen embed-timeout workers" "" "$@"
  positional 0 "no positional arguments"
  use_run
  oslogin_ready
  local plan=$RUN_DIR/loopseed.plan.json seed=$RUN_DIR/loopseed.seed.json
  local template work remote embed_timeout workers t0=$EPOCHREALTIME
  template=$(cfg .cloudsql.template dispatch_seed)
  work=$(remote_work) remote=$(remote_loadgen)
  embed_timeout=${OPT[embed-timeout]:-8h}
  valid duration "$embed_timeout" || die "seed: --embed-timeout '$embed_timeout' is not a whole number of s, m or h"
  workers=${OPT[workers]:-8}
  [[ $workers =~ ^[1-9][0-9]*$ ]] || die "seed: --workers '$workers' is not a count"
  [ ! -f "$RUN_DIR/seed.json" ] || die "seed: run $RUN is seeded already ($RUN_DIR/seed.json)"
  if db_exists "$template"; then
    seed_adopt "$template" "$work" "$t0"
    return 0
  fi
  vm_build_migration_versions >/dev/null
  : >"$RUN_DIR/seed.phases.jsonl"
  endpoints
  local pg_file token_file
  SEED_SECRETS=()
  trap seed_cleanup EXIT
  pg_file=$(local_secret .seed-pg-url "$(pg_url "$(cfg .cloudsql.database dispatch)")")
  token_file=$(local_secret .seed-dispatch-token "$(cfg .secrets.dispatch_token)")
  SEED_SECRETS=("$pg_file" "$token_file")

  seed_phase plan loadgen_local loop-seed-plan -out "$plan"
  seed_phase push-plan put_file "$LOAD_VM" "$plan" "$work/loopseed.plan.json"
  seed_phase write on_vm_for 86400 "$LOAD_VM" "$remote" loop-seed-write \
    -plan "$work/loopseed.plan.json" -out "$work/loopseed.meta.json" -workers "$workers" "${ENDPOINTS[@]}"
  seed_phase pull-meta get_file "$LOAD_VM" "$work/loopseed.meta.json" "$RUN_DIR/loopseed.meta.json"
  seed_phase check loadgen_local loop-seed-check -plan "$plan" -pg-file "$pg_file"
  seed_phase export loadgen_local loop-seed-export -plan "$plan" -pg-file "$pg_file" -out "$seed"
  seed_phase push-seed put_file "$LOAD_VM" "$seed" "$work/loopseed.seed.json"
  seed_phase production-seed seed_production "$work" "$workers"
  seed_phase finish loadgen_local seed-finish \
    -pg-file "$pg_file" \
    -url "$(dispatch_url)" -token-file "$token_file" \
    -embed-timeout "$embed_timeout" -embed-progress "$RUN_DIR/seedfinish.embed.json"
  seed_phase template seed_template "$template"
  seed_cleanup
  trap - EXIT

  jq -n --arg at "$(utc_now)" --argjson seconds "$(elapsed_since "$t0")" --arg template "$template" \
    --argjson phases "$(jq -s . "$RUN_DIR/seed.phases.jsonl")" \
    --argjson coverage "$(jq -c . "$RUN_DIR/seedfinish.embed.json" 2>/dev/null || echo null)" \
    '{finished: $at, seconds: $seconds, template: $template, adopted: false, phases: $phases, embed_progress: $coverage}' >"$RUN_DIR/seed.json"
  note "seed done in $(elapsed_since "$t0") s: template database $template; $RUN_DIR/seed.json"
}

seed_template() {
  local role database
  database=$(cfg .cloudsql.database dispatch)
  for role in "${DB_HOLDERS[@]}"; do
    container_stop "$role"
  done
  db_rename "$database" "$1"
}

seed_production() {
  local work=$1 workers=$2 path sessions
  path=$work/seed.json
  sessions=$(load_value baseline.sessions 400)
  valid number "$sessions" ||
    die "the deployment file $CONFIG gives .load.baseline.sessions as '$sessions', which is not a number"
  if production_seed_shape "$path" "$sessions"; then
    note "seed: the $LOAD_VM VM holds $path with the deployment's own shape already; it is not written again"
    return 0
  fi
  on_vm_for 86400 "$LOAD_VM" "$(remote_loadgen)" seed -out "$path" -workers "$workers" "${ENDPOINTS[@]}"
}

PRODUCTION_SEED_JSON=""

production_seed_shape() {
  local path=$1 sessions=$2
  PRODUCTION_SEED_JSON=$(on_vm "$LOAD_VM" cat -- "$path" 2>/dev/null) || return 1
  jq -e --argjson sessions "$sessions" '
    (.projects | type == "array" and length > 0)
    and (.issues | type == "array" and length >= $sessions)
    and all(.issues[]; (.key | type == "string" and length > 0) and (.route | type == "string" and length > 0))
  ' >/dev/null 2>&1 <<<"$PRODUCTION_SEED_JSON"
}

loop_seed_proposals() {
  local json
  json=$(on_vm "$LOAD_VM" cat -- "$1" 2>/dev/null) || return 1
  jq -e -r 'select((.proposals | type) == "array" and (.proposals | length) > 0) | .proposals | length' \
    2>/dev/null <<<"$json"
}

SEED_EVIDENCE=""

seed_proof() {
  local template=$1 work=$2 sessions production loop_file loop_ids issues named proposals project list=""
  db_exists "$template" ||
    die "seed: the instance holds no template database $template, so there is no seeding for run $RUN to adopt: a deployment is seeded once and every run after that adopts it. Run seed on a deployment that holds none and it writes one."
  loop_ids=$(psql_at "$template" 'select count(*) from public.loadtest_loop_ids') || loop_ids=""
  [[ $loop_ids =~ ^[1-9][0-9]*$ ]] ||
    die "seed: the template database $template holds no loop seed id map: public.loadtest_loop_ids answered '${loop_ids:-nothing}' (its own error, if it gave one, is above). Every step's loop population reads the records that map names, so this deployment is seeded in part at most and run $RUN has nothing to adopt. Seed a deployment that holds no template database $template."
  loop_file=$work/loopseed.seed.json
  proposals=$(loop_seed_proposals "$loop_file") ||
    die "seed: the $LOAD_VM VM holds no loop seed at $loop_file, or that file names no proposal. Every step opens it there as -loop-seed, and its proposals are the issues the loop population reads and writes, so this deployment is seeded in part at most and run $RUN has nothing to adopt. Seed a deployment that holds no template database $template."
  production=$work/seed.json
  sessions=$(load_value baseline.sessions 400)
  valid number "$sessions" ||
    die "the deployment file $CONFIG gives .load.baseline.sessions as '$sessions', which is not a number"
  production_seed_shape "$production" "$sessions" ||
    die "seed: the $LOAD_VM VM holds no production seed of the shape a step reads at $production: projects, and at least $sessions issues each with a key and its route. Every step opens it there as -seed and the baseline population draws its writes from it, so this deployment is seeded in part at most and run $RUN has nothing to adopt. Seed a deployment that holds no template database $template."
  named=$(jq '.issues | length' <<<"$PRODUCTION_SEED_JSON")
  while read -r project; do
    [[ $project =~ ^[A-Z][A-Z0-9]{1,9}$ ]] ||
      die "seed: the production seed $production on the $LOAD_VM VM names the project '$project', which is no Dispatch project key, so it is no seed for run $RUN to adopt."
    list+="${list:+, }'$project'"
  done < <(jq -r '.projects[]' <<<"$PRODUCTION_SEED_JSON")
  issues=$(psql_at "$template" "select count(*) from public.issues where project_key in ($list)") || issues=""
  { [[ $issues =~ ^[0-9]+$ ]] && ((issues >= named)); } ||
    die "seed: the template database $template holds '${issues:-nothing}' issues of the projects $list, and the production seed $production on the $LOAD_VM VM names $named of them. The baseline population of every step writes on those issues, so this deployment is seeded in part at most and run $RUN has nothing to adopt. Seed a deployment that holds no template database $template."
  SEED_EVIDENCE=$(jq -n --arg at "$(utc_now)" --arg template "$template" \
    --argjson loop_ids "$loop_ids" --argjson issues "$issues" --argjson named "$named" \
    --arg production "$production" --arg loop_file "$loop_file" --argjson proposals "$proposals" \
    --argjson projects "$(jq -c '.projects' <<<"$PRODUCTION_SEED_JSON")" \
    '{read_at: $at, template: $template, loop_ids: $loop_ids, issues: $issues,
      production_seed: {path: $production, projects: $projects, issues: $named},
      loop_seed: {path: $loop_file, proposals: $proposals}}')
}

seed_adopt() {
  local template=$1 work=$2 t0=$3
  seed_template_check psql_at "$template" "$(vm_build_migration_versions)"
  seed_proof "$template" "$work"
  jq -n --arg at "$(utc_now)" --argjson seconds "$(elapsed_since "$t0")" --arg template "$template" \
    --argjson evidence "$SEED_EVIDENCE" \
    '{finished: $at, seconds: $seconds, template: $template, adopted: true, phases: [],
      embed_progress: null, evidence: $evidence}' >"$RUN_DIR/seed.json"
  note "seed: run $RUN adopts the seeding this deployment holds already and writes none of its own: template database $template, $(jq -r .loop_ids <<<"$SEED_EVIDENCE") rows in the loop seed's id map, $(jq -r .issues <<<"$SEED_EVIDENCE") issues of the production seed, $(jq -r .loop_seed.proposals <<<"$SEED_EVIDENCE") proposals in $(jq -r .loop_seed.path <<<"$SEED_EVIDENCE") and $(jq -r .production_seed.issues <<<"$SEED_EVIDENCE") issues named in $(jq -r .production_seed.path <<<"$SEED_EVIDENCE"); $RUN_DIR/seed.json"
}


vm_build_migration_versions() {
  local image commit
  image=$(container_image dispatch)
  commit=$(docker_on "$DISPATCH_VM" image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image") ||
    die "cannot read Dispatch image $image's revision, which names the build a seed is made or reused with. If the $DISPATCH_VM VM has not pulled that image yet, run vm.sh up first"
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "Dispatch image $image has no full revision label, which names the build a seed is made or reused with"
  commit_migration_versions "$REPO_DIR" "$commit"
}

reset_deployment() {
  local record=$1 template database started t0=$EPOCHREALTIME role steps=()
  template=$(cfg .cloudsql.template dispatch_seed)
  database=$(cfg .cloudsql.database dispatch)
  started=$(utc_now)
  db_exists "$template" || die "the instance has no template database $template; vm.sh seed first"
  seed_template_check psql_at "$template" "$(vm_build_migration_versions)"

  for role in "${DB_HOLDERS[@]}"; do
    container_stop "$role"
    steps+=("stop $role")
  done
  db_drop "$database"
  steps+=("drop database $database")
  db_create_from "$database" "$template" ||
    die "create database $database from $template failed"
  steps+=("create database $database template $template")
  container_stop nats
  # shellcheck disable=SC2016 # expanded by that machine's sh
  on_vm "$(container_vm nats)" sh -c 'sudo rm -rf -- "$1" && mkdir -p -- "$1"' sh "$(nats_store)" ||
    die "emptying the JetStream store $(nats_store) on the $(container_vm nats) VM failed"
  steps+=("fresh jetstream store $(nats_store)")
  container_start nats
  steps+=("start nats")
  nats_provision
  steps+=("provision nats")
  container_start hub-listener
  steps+=("start hub-listener")
  for role in "${LOAD_LISTENERS[@]}" dispatch-listener; do
    container_start "$role"
    steps+=("start $role")
  done
  wait_hub_listener_ready
  steps+=("hub-listener ready")
  container_start dispatch
  steps+=("start dispatch")
  wait_healthz
  steps+=("healthz ok")

  jq -n --arg started "$started" --arg ended "$(utc_now)" --argjson seconds "$(elapsed_since "$t0")" \
    --arg template "$template" --arg database "$database" \
    --argjson steps "$(printf '%s\n' "${steps[@]}" | jq -R . | jq -s .)" \
    '{started: $started, ended: $ended, seconds: $seconds, template: $template, database: $database, steps: $steps}' >"$record"
  note "reset done in $(jq -r .seconds "$record") s: database $database from $template, a fresh JetStream store, the listeners and Dispatch ready"
}

cmd_reset() {
  parse "config run" "" "$@"
  positional 0 "no positional arguments"
  use_run
  oslogin_ready
  mkdir -p -- "$RUN_DIR/logs"
  reset_deployment "$RUN_DIR/logs/reset-$(date -u +%Y%m%dt%H%M%S).json"
}


sampler_targets() {
  local vm role id pattern spec roles
  pattern=$(cfg .paths.cgroup '/sys/fs/cgroup/system.slice/docker-%s.scope')
  SAMPLER_TARGETS=()
  for vm in "${VM_NAMES[@]}"; do
    roles=""
    for role in "${CONTAINERS[@]%% *}"; do
      [ "$(container_vm "$role")" = "$vm" ] || continue
      id=$(docker_on "$vm" inspect -f '{{.Id}}' "$role" 2>/dev/null) || id=""
      [ -n "$id" ] || {
        note "the sampler leaves $role out: the $vm VM gave no container id for it"
        continue
      }
      # shellcheck disable=SC2059 # the pattern is the deployment's, with one %s for the id
      roles+="${roles:+,}$role=$(printf "$pattern" "$id")"
    done
    [ -n "$roles" ] || continue
    spec="$(vm_ssh "$vm"):$roles"
    SAMPLER_TARGETS+=(-vm "$spec")
  done
  ((${#SAMPLER_TARGETS[@]})) || die "the sampler has no machine to read: no container answered docker inspect"
}

sampler_start() {
  local bin
  sampler_targets
  ssh_cmd
  bin=$(loadgen_bin)
  LOADTEST_ROOT=$RUN_DIR "$bin" vm-sample -out "$CGROUP_JSONL" -ssh "${SSH[*]}" "${SAMPLER_TARGETS[@]}" \
    >>"$RUN_DIR/logs/vm-sample.log" 2>&1 &
  SAMPLER_PID=$!
  note "the sampler reads $((${#SAMPLER_TARGETS[@]} / 2)) machines of this deployment into $CGROUP_JSONL (pid $SAMPLER_PID)"
}

sampler_stop() {
  [ -n "${SAMPLER_PID:-}" ] || return 0
  kill -TERM "$SAMPLER_PID" 2>/dev/null || true
  wait "$SAMPLER_PID" 2>/dev/null || true
  SAMPLER_PID=""
}



pprof_tunnel_port() { cfg_valid port .ports.pprof_tunnel "$PPROF_TUNNEL_PORT_DEFAULT"; }

pprof_tunnel_url() { printf 'http://127.0.0.1:%s\n' "$(pprof_tunnel_port)"; }

pprof_tunnel_pid_file() { printf '%s/pprof-tunnel.pid\n' "$(remote_work)"; }
pprof_tunnel_log() { printf '%s/pprof-tunnel.log\n' "$(remote_work)"; }

tunnel_kill() {
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  on_vm "$LOAD_VM" sh -c '
    pid=$(cat "$1" 2>/dev/null)
    if [ -n "$pid" ]; then
      kill -TERM "$pid" 2>/dev/null
      i=0
      while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 10 ]; do
        sleep 1
        i=$((i + 1))
      done
      kill -KILL "$pid" 2>/dev/null
    fi
    rm -f "$1"
    exit 0' sh "$(pprof_tunnel_pid_file)" >/dev/null 2>&1 || true
  return 0
}

tunnel_identity() {
  local key
  [ -n "$SSH_KEY" ] || die "tunnel_identity: no OS Login key yet; oslogin_ready runs before the first ssh of a subcommand"
  key=$(cat -- "$SSH_KEY") || die "reading the run's OS Login key $SSH_KEY failed"
  remote_secret oslogin "$key"
}

tunnel_start() {
  local name=$1 port remote_port probe raw cmd=() identity waited=0
  TUNNEL_REFUSAL=""
  port=$(pprof_tunnel_port)
  remote_port=$(port_of pprof)
  raw=$(cfg .pprof_tunnel_command "$PPROF_TUNNEL_COMMAND_DEFAULT")
  read -r -a cmd <<<"$raw"
  ((${#cmd[@]})) || die "the deployment file $CONFIG gives an empty pprof_tunnel_command"
  if ! on_vm "$LOAD_VM" mkdir -p -- "$(remote_work)"; then
    TUNNEL_REFUSAL="making $(remote_work) on the $LOAD_VM VM failed."
    return 1
  fi
  identity=$(tunnel_identity)
  tunnel_kill
  TUNNEL_OPEN=1
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  if ! on_vm "$LOAD_VM" sh -c 'pid_file=$1 log=$2; shift 2; rm -f "$pid_file"; nohup "$@" >"$log" 2>&1 </dev/null & echo "$!" >"$pid_file"' \
    sh "$(pprof_tunnel_pid_file)" "$(pprof_tunnel_log)" \
    "${cmd[@]}" -i "$identity" -o StrictHostKeyChecking=accept-new \
    -o "UserKnownHostsFile=$(remote_run)/known_hosts" \
    -L "$port:127.0.0.1:$remote_port" "$(vm_ssh "$DISPATCH_VM")"; then
    TUNNEL_REFUSAL="starting the profiling tunnel on the $LOAD_VM VM failed (its output is $(pprof_tunnel_log) there)."
    return 1
  fi
  probe="$(pprof_tunnel_url)/debug/pprof/goroutine?debug=1"
  until on_vm "$LOAD_VM" curl -fsS --max-time 10 "$probe" >/dev/null 2>&1; do
    if ((waited >= TUNNEL_SECONDS)); then
      TUNNEL_REFUSAL="the $LOAD_VM VM could not read $probe through the profiling tunnel to port $remote_port on the $DISPATCH_VM VM within $TUNNEL_SECONDS s (the tunnel's output is $(pprof_tunnel_log) there)."
      return 1
    fi
    sleep "$TUNNEL_POLL_SECONDS"
    waited=$((waited + TUNNEL_POLL_SECONDS))
  done
  note "step $name: the profiling tunnel answers $probe on the $LOAD_VM VM, which reaches Dispatch's port $remote_port on the $DISPATCH_VM VM's loopback"
}

tunnel_stop() {
  [ -n "${TUNNEL_OPEN:-}" ] || return 0
  TUNNEL_OPEN=""
  tunnel_kill
  return 0
}


pg_step_secret() {
  PG_STEP_FILE=$(local_secret .step-pg-url "$(pg_url "$(cfg .cloudsql.database dispatch)")")
}

pg_step_secret_remove() {
  [ -n "${PG_STEP_FILE:-}" ] || return 0
  rm -f -- "$PG_STEP_FILE"
  PG_STEP_FILE=""
}

pg_collect_start() {
  local name=$1 dir=$2 database
  database=$(cfg .cloudsql.database dispatch)
  psql_at "$database" 'create extension if not exists pg_stat_statements' >/dev/null ||
    note "step $name: creating the pg_stat_statements extension in the database $database failed; loadgen pg-statements will refuse at its start and the step will keep no statements"
  pg_step_secret
  loadgen_local pg-size -step "$dir" -pg-file "$PG_STEP_FILE" -phase start ||
    note "step $name: loadgen pg-size -phase start failed; the step records no size for its database"
  pg_watch_start "$name" "$dir"
}

pg_watch_start() {
  local name=$1 dir=$2 bin
  bin=$(loadgen_bin)
  LOADTEST_ROOT=$RUN_DIR "$bin" pg-statements -step "$dir" -pg-file "$PG_STEP_FILE" \
    >>"$RUN_DIR/logs/pg-statements.log" 2>&1 &
  PG_WATCH_PID=$!
  note "step $name: Postgres's statements and lock waits are read into $dir/pg-statements.json (pid $PG_WATCH_PID)"
}

pg_watch_stop() {
  [ -n "${PG_WATCH_PID:-}" ] || return 0
  local pid=$PG_WATCH_PID rc=0
  PG_WATCH_PID=""
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || rc=$?
  ((rc == 0)) ||
    note "loadgen pg-statements ended with exit $rc (its output is $RUN_DIR/logs/pg-statements.log); the step keeps whatever it wrote"
}

pg_collect_end() {
  local name=$1 dir=$2
  pg_watch_stop
  [ -n "${PG_STEP_FILE:-}" ] || return 0
  loadgen_local pg-size -step "$dir" -pg-file "$PG_STEP_FILE" -phase end ||
    note "step $name: loadgen pg-size -phase end failed; the step records no end size for its database"
}


load_pid_file() { printf '%s/loadgen-run.pid\n' "$(remote_run)"; }

load_start() {
  local dir=$1 seconds=$2 remote_cmd
  shift 2
  ssh_cmd
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  remote_cmd=$(remote_argv sh -c 'pid_file=$1; shift; echo $$ >"$pid_file"; exec "$@"' sh "$(load_pid_file)" "$@")
  timeout "$seconds" "${SSH[@]}" "$(vm_ssh "$LOAD_VM")" "$remote_cmd" >"$dir/loadgen.out" 2>&1 &
  LOAD_SSH_PID=$!
  LOAD_REMOTE=1
}

load_wait() {
  local pid=${LOAD_SSH_PID:-} rc=0
  [ -n "$pid" ] || return 0
  wait "$pid" || rc=$?
  LOAD_SSH_PID=""
  return "$rc"
}

load_stop() {
  local pid=${LOAD_SSH_PID:-}
  if [ -n "$pid" ]; then
    LOAD_SSH_PID=""
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  [ -n "${LOAD_REMOTE:-}" ] || return 0
  LOAD_REMOTE=""
  load_kill
  return 0
}

load_kill() {
  # shellcheck disable=SC2016 # expanded by the load machine's sh
  on_vm "$LOAD_VM" sh -c '
    pid=$(cat "$1" 2>/dev/null)
    if [ -n "$pid" ]; then
      kill -TERM "$pid" 2>/dev/null
      i=0
      while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 10 ]; do
        sleep 1
        i=$((i + 1))
      done
      kill -KILL "$pid" 2>/dev/null
    fi
    rm -f "$1"
    exit 0' sh "$(load_pid_file)" >/dev/null 2>&1 || true
  return 0
}

step_cleanup() {
  load_stop
  sampler_stop
  pg_watch_stop
  pg_step_secret_remove
  tunnel_stop
  return 0
}

step_interrupt() {
  local signal=$1 code=143
  trap - EXIT INT TERM
  [ "$signal" != INT ] || code=130
  note "step ${STEP_NAME:-} is stopped by SIG$signal: the load on the $LOAD_VM VM, the profiling tunnel, the sampler and Postgres's collector are ended with it"
  step_cleanup
  exit "$code"
}


load_value() { cfg ".load.$1" "$2"; }

step_rates() {
  local f=$1 be br bs lw lr lu
  be=$(load_value baseline.events 4) br=$(load_value baseline.requests 60) bs=$(load_value baseline.sessions 400)
  lw=$(load_value loop.writes 3.5) lr=$(load_value loop.reads 38.5) lu=$(load_value loop.unit_starts 1.75)
  local v
  for v in "baseline.events=$be" "baseline.requests=$br" "baseline.sessions=$bs" \
    "loop.writes=$lw" "loop.reads=$lr" "loop.unit_starts=$lu"; do
    valid number "${v#*=}" ||
      die "the deployment file $CONFIG gives .load.${v%%=*} as '${v#*=}', which is not a number"
  done
  BASELINE_EVENTS=$be
  BASELINE_REQUESTS=$br
  EVENTS=$(awk -v b="$be" -v l="$lw" -v f="$f" 'BEGIN { printf "%g", b + l * f }')
  REQUESTS=$(awk -v b="$br" -v l="$lr" -v f="$f" 'BEGIN { printf "%g", b + l * f }')
  SESSIONS=$bs
  UNIT_STARTS=$(awk -v l="$lu" -v f="$f" 'BEGIN { printf "%g", l * f }')
}

step_mixes() {
  EVENT_MIX=$(load_value baseline.event_mix production-2026-10-26)
  LOOP_EVENT_MIX=$(load_value loop.event_mix spec-loop-2026-11-03)
  ROUTE_MIX=$(loop_route_mix)
}

push_route_mix() {
  local value=$1 work=$2 path
  path=$(route_mix_path "$value")
  ROUTE_MIX_REMOTE=$work/${path##*/}
  [ "${ROUTE_MIX_PUT[$ROUTE_MIX_REMOTE]-}" != "$path" ] || return 0
  put_file "$LOAD_VM" "$path" "$ROUTE_MIX_REMOTE"
  ROUTE_MIX_PUT[$ROUTE_MIX_REMOTE]=$path
}

loop_listener_urls() {
  local role out=""
  for role in "${LOAD_LISTENERS[@]}"; do
    out+="${out:+,}http://$(vm_host "$(container_vm "$role")"):$(listener_port "$role")"
  done
  printf '%s\n' "$out"
}

profiles_keep() {
  local dir=$1 file covers rows=()
  for file in "${PPROF_FILES[@]}"; do
    covers="Dispatch's state at the end of that window, read from inside the run"
    [ "$file" != "$PPROF_CPU_FILE" ] ||
      covers="the whole of the measured window, profiled from inside the run"
    if [ -e "$dir/$file" ]; then
      rows+=("$file	loadgen run	$covers")
    else
      rows+=("$file	none	loadgen run wrote none and vm.sh reads none of Dispatch's profiles; the step is whole without it")
    fi
  done
  printf '%s\n' "${rows[@]}" >"$dir/profiles.txt"
}

run_step() {
  local name=$1 factor=$2 duration=$3 warmup=$4
  STEP_NAME=$name
  valid step "$name" || die "step name '$name' may hold only letters, digits, '.', '_' and '-', and at most 63 of them"
  valid factor "$factor" || die "factor '$factor' is not a number"
  valid duration "$duration" || die "--duration '$duration' is not a whole number of s, m or h"
  valid duration "$warmup" || die "--warmup '$warmup' is not a whole number of s, m or h"
  local dir=$RUN_DIR/steps/$name work remote seconds rc=0
  [ ! -e "$dir" ] || die "$dir exists: name another step, or remove it"
  [ -f "$RUN_DIR/seed.json" ] || die "no $RUN_DIR/seed.json: vm.sh seed first"
  oslogin_ready
  if ! vms_running; then
    note "step $name is discarded before it started: $VMS_STOPPED. A machine that Google stopped at its 72-hour run-time limit is not a Dispatch failure; start it again and run this step over."
    return 3
  fi
  work=$(remote_work) remote=$(remote_loadgen)
  step_rates "$factor"
  step_mixes
  mkdir -p -- "$dir" "$RUN_DIR/logs"
  note "step $name: factor $factor, $EVENTS events/s ($BASELINE_EVENTS of them production's own), $REQUESTS requests/s ($BASELINE_REQUESTS production's own), $SESSIONS sessions, $UNIT_STARTS unit starts/s, window $duration after $warmup"
  ROUTE_MIX_REMOTE=""
  [ -z "$ROUTE_MIX" ] || push_route_mix "$ROUTE_MIX" "$work"

  reset_deployment "$dir/reset.json"
  endpoints "$(pprof_tunnel_url)"
  seconds=$(($(duration_seconds "$warmup") + $(duration_seconds "$duration") + 20 + RUN_SLACK_SECONDS))
  trap step_cleanup EXIT
  trap 'step_interrupt INT' INT
  trap 'step_interrupt TERM' TERM
  if ! tunnel_start "$name"; then
    step_cleanup
    rm -rf -- "$dir"
    die "step $name is refused: $TUNNEL_REFUSAL Without the profiling tunnel loadgen's sampler reads no goroutines, no pool acquire waiters and no heap while the step runs, so pass criterion (e), Dispatch's pool acquire waiters p50 = 0, is FAIL for want of a measurement and the step measures nothing. Its directory is removed, so the step runs again under its own name once the tunnel can be opened."
  fi
  sampler_start
  pg_collect_start "$name" "$dir"
  local args=(
    run -name "$name" -out "$work/steps/$name"
    -seed "$(production_seed)"
    -baseline-events "$BASELINE_EVENTS" -baseline-requests "$BASELINE_REQUESTS"
    -loop-seed "$work/loopseed.seed.json" -loop-factor "$factor"
    -generator-role "vm-$(vm_host "$LOAD_VM")"
    -events "$EVENTS" -requests "$REQUESTS" -sessions "$SESSIONS"
    -unit-starts "$UNIT_STARTS" -unit-life "$(load_value unit_life 5m)"
    -loop-listeners "$(loop_listener_urls)" -driver-topics "$(load_value driver_topics 614)"
    -receipt-deadline "$(load_value receipt_deadline 1s)"
    -event-mix "$EVENT_MIX" -loop-event-mix "$LOOP_EVENT_MIX"
    -duration "$duration" -warmup "$warmup" -grace 20s
  )
  [ -z "$ROUTE_MIX_REMOTE" ] || args+=(-route-mix "$ROUTE_MIX_REMOTE")
  args+=("${ENDPOINTS[@]}")
  load_start "$dir" "$seconds" "$remote" "${args[@]}"
  load_wait || rc=$?
  pg_collect_end "$name" "$dir"
  step_cleanup
  trap - EXIT INT TERM
  if ! vms_running; then
    note "step $name is discarded: $VMS_STOPPED. A machine that Google stopped at its 72-hour run-time limit is not a Dispatch failure; start it again and run this step over."
    rm -rf -- "$dir"
    return 3
  fi
  ((rc == 0)) || note "step $name: loadgen run ended with exit $rc (see $dir/loadgen.out)"
  step_copy_back "$name" "$dir"
  profiles_keep "$dir"
  loadgen_local cgroup-merge "$dir" "$CGROUP_JSONL" || note "step $name: loadgen cgroup-merge failed"
  loadgen_local cloudsql-cpu -step "$dir" -project "$(cfg_valid name .project)" \
    -instance "$(cfg_valid name .cloudsql.instance)" -vcpus "$(cfg .cloudsql.vcpus 16)" ||
    note "step $name: loadgen cloudsql-cpu failed"
  loadgen_local tables "$dir" || note "step $name: loadgen tables failed"
  note "step $name done: $dir"
}

step_copy_back() {
  local name=$1 dir=$2 src
  src=$(remote_work)/steps/$name
  if on_vm_for 3600 "$LOAD_VM" tar -C "$src" -czf - . | tar -C "$dir" -xzf -; then
    on_vm "$LOAD_VM" rm -rf -- "$src" >/dev/null 2>&1 || true
  else
    note "step $name: copying $src back from the $LOAD_VM VM failed; its files stay there"
  fi
}

cmd_step() {
  parse "config run loadgen duration warmup" "" "$@"
  positional 2 "NAME FACTOR"
  use_run
  oslogin_ready
  local rc=0
  run_step "${POS[0]}" "${POS[1]}" "${OPT[duration]:-10m}" "${OPT[warmup]:-30s}" || rc=$?
  return "$rc"
}


steps_in_run_order() {
  local d key
  DIRS=()
  while IFS=$'\t' read -r key d; do
    DIRS+=("$d")
  done < <(
    for d in "$RUN_DIR"/steps/*/; do
      [ -d "$d" ] || continue
      d=${d%/}
      key=$(jq -r '.start // empty' "$d/meta.json" 2>/dev/null || true)
      [ -n "$key" ] || key=$(jq -r '.started // empty' "$d/reset.json" 2>/dev/null || true)
      printf '%s\t%s\n' "${key:-~}" "$d"
    done | sort
  )
}

curves_run() {
  steps_in_run_order
  ((${#DIRS[@]})) || die "no step of run $RUN has a directory, so there is nothing to draw"
  loadgen_local curves -series loop -out "$RUN_DIR/curves" "${DIRS[@]}" || die "loadgen curves failed"
}

step_verdict() {
  local csv=$RUN_DIR/curves/curves.csv
  [ -f "$csv" ] || die "loadgen curves wrote no $csv"
  awk -F, -v name="$1" '$1 == name { print $NF }' "$csv" | tail -n1
}

run_series() {
  local long=$1 long_warmup=$2 duration=$3 f verdict rc
  local -a head=("baseline 0" "1x 1" "2x 2")
  local entry name factor
  for entry in "${head[@]}"; do
    name=${entry%% *} factor=${entry##* }
    rc=0
    run_step "$name" "$factor" "$long" "$long_warmup" || rc=$?
    ((rc != 3)) || return 3
    ((rc == 0)) || note "series: step $name ended with exit $rc; the series goes on"
  done
  for f in 3 4 6 8 12 16 20; do
    rc=0
    run_step "${f}x" "$f" "$duration" 30s || rc=$?
    ((rc != 3)) || return 3
    ((rc == 0)) || note "series: step ${f}x ended with exit $rc; the series goes on"
    curves_run
    verdict=$(step_verdict "${f}x")
    case $verdict in
      true) note "series: step ${f}x passes" ;;
      void)
        note "series: step ${f}x is void (its own generator was starved), so it ends no bracket and the series stops here; run it again with a larger load machine"
        return 0
        ;;
      *)
        note "series: step ${f}x is the first failing step (curves.csv passes $verdict); the grid stops here and the refinement follows"
        break
        ;;
    esac
  done
  refine_run "$duration"
}

refine_run() {
  local duration=$1 f factors=() rc
  while :; do
    curves_run
    [ -f "$RUN_DIR/curves/refine.txt" ] || die "refinement: loadgen curves wrote no $RUN_DIR/curves/refine.txt"
    mapfile -t factors < <(grep -v '^[[:space:]]*$' "$RUN_DIR/curves/refine.txt")
    ((${#factors[@]})) || break
    note "refinement: refine.txt names the factors ${factors[*]}"
    for f in "${factors[@]}"; do
      valid factor "$f" || die "refinement: refine.txt line '$f' is not a factor"
      [ ! -e "$RUN_DIR/steps/${f}x" ] || die "refinement: refine.txt names factor $f again, but step ${f}x has run; stopping"
      rc=0
      run_step "${f}x" "$f" "$duration" 30s || rc=$?
      ((rc != 3)) || return 3
      [ -d "$RUN_DIR/steps/${f}x" ] || die "refinement: step ${f}x did not start; stopping"
    done
  done
  note "refinement done: refine.txt is empty; $RUN_DIR/curves/KNEES.md names the knees"
}

cmd_series() {
  parse "config run loadgen duration long long-warmup" "" "$@"
  positional 0 "no positional arguments"
  use_run
  oslogin_ready
  local duration=${OPT[duration]:-10m} long=${OPT[long]:-60m} long_warmup=${OPT[long-warmup]:-5m} rc=0
  valid duration "$duration" || die "series: --duration '$duration' is not a whole number of s, m or h"
  valid duration "$long" || die "series: --long '$long' is not a whole number of s, m or h"
  valid duration "$long_warmup" || die "series: --long-warmup '$long_warmup' is not a whole number of s, m or h"
  run_series "$long" "$long_warmup" "$duration" || rc=$?
  if ((rc == 3)); then
    note "series: the run stopped because a machine is not running (above); no false step was recorded"
    return 3
  fi
  return "$rc"
}


cmd_collect() {
  parse "config run loadgen" "" "$@"
  positional 0 "no positional arguments"
  use_run
  curves_run
  note "collect done: $RUN_DIR/curves"
}


cmd_down() {
  parse "config run" "" "$@"
  positional 0 "no positional arguments"
  use_run
  oslogin_ready
  local role
  stub_embed_stop
  for ((i = ${#CONTAINERS[@]} - 1; i >= 0; i--)); do
    role=${CONTAINERS[i]%% *}
    container_stop "$role"
  done
  remote_secrets_remove
  note "down done: every container of run $RUN is stopped and the run's credential files are gone from the $LOAD_VM VM. The machines and the Cloud SQL instance are left as they are: dispatch://INFRA-1051's merge removes them."
}

main() {
  CMD=${1:-}
  [ $# -eq 0 ] || shift
  case $CMD in
    up) cmd_up "$@" ;;
    check) cmd_check "$@" ;;
    seed) cmd_seed "$@" ;;
    reset) cmd_reset "$@" ;;
    step) cmd_step "$@" ;;
    series) cmd_series "$@" ;;
    collect) cmd_collect "$@" ;;
    down) cmd_down "$@" ;;
    -h | --help) help_text ;;
    *) usage ;;
  esac
}

# vm_sql.test.sh sources this file for its database helpers and runs no subcommand.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
