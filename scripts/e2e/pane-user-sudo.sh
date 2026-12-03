#!/usr/bin/env bash
# The live proof that a deployment whose panes run as a Unix user of their own keeps the daemon's
# keys from its agents.
#
# It provisions a whole box the way docs/deployment.md tells an operator to, and then runs a real
# daemon on it:
#
#   - tmux, which the daemon supervises its panes under, sudo, which a pane switches user
#     through, and PostgreSQL, its store, are installed;
#   - a PostgreSQL cluster whose pg_hba asks the daemon's role for a password, so that the
#     daemon's `~/.pgpass` is a key it really reads;
#   - a daemon user, a pane user with a group of its own, and the daemon user in that group;
#   - the sudo rule, `<daemon user> ALL=(<pane user>) NOPASSWD:SETENV: <legion> worker-shim *`, in
#     a file of /etc/sudoers.d that `visudo -c` accepts;
#   - `legion` built where both users can run it, at the path that rule names;
#   - the daemon's keys as an operator writes them, each the daemon user's and 0600: the
#     legion.yaml that holds `postgres_dsn`, the operator bearer's file, a NATS seed of the
#     daemon's own, `~/.pgpass` and `~/.postgresql/postgresql.key`.
#
# Then, as the daemon user, through scripts/e2e/lib/pane-rig.sh: `legion start` under
# `runtime: tmux` with `runtime.tmux.pane_user`, a tree's root claim and two worker claims of that
# tree. Each pane runs a stub Oh My Pi as the pane user, which writes a report of its own user, of
# what it could read and of what it could not, and then sleeps. The proof reads every condition of
# the check off those reports and off the daemon's own answers, and prints each as observed:
#
#   - each stub runs as the pane user, with that user's HOME, USER and LOGNAME;
#   - every read of a key of the daemon's, and of /proc/<daemon pid>/environ, failed with
#     Permission denied;
#   - every read of a file its own launch gave it — its boot token, its system prompt — succeeded;
#   - the shim's hello reached the daemon on `<state_dir>/worker-stream.sock`, which is what the
#     claim's state `shim_connected` says;
#   - `legion claims list` shows each claim on its own pane, its process found by the daemon's
#     probe;
#   - `legion claims stop` of the first worker claim ends it well inside the stop grace, through
#     the shutdown frame the daemon sends on that claim's connection;
#   - the second worker claim's stub ignores SIGTERM and the end of its input, so its stop spends
#     the whole stop grace and `kill-pane` is what ends its pane;
#   - once the tree is closed, `ps -u <pane user>` lists no process at all.
#
# A tree's root claim ends only when its tree closes, so the two claims the stops are read on are
# worker claims of the tree and the root is a third pane: three panes, two stops.
#
# Last, as the daemon user with LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION
# set — the second account, the sudo and the one binary the rule admits — the four Go rows
# that need a real second Unix user and a real sudo, each of which must print its `--- PASS` line:
# TestRealTmuxAPaneUnderThePaneUser, TestRealBootProbeThroughTheSudoRule,
# TestTheRealSwitchRoundTripsEachOpWithTheHost and TestTheRealSwitchEndsAHelperThatWillNotStop,
# the last of which ends, through the same sudo rule, a helper of the pane user's that stopped.
#
# Run it as root in a throwaway Linux container with Go and this checkout, from the checkout's
# root. It makes Unix accounts, writes /etc/sudoers.d and starts a PostgreSQL cluster, so it is
# for a container that is thrown away after it, and for no shared box. The image is Debian 13's:
# the round-trip row runs jj, which needs git 2.42 or later, and Debian 12 ships git 2.39.
#
#   docker run --rm -v "$PWD:/legion" -w /legion golang:1.27.3-trixie bash scripts/e2e/pane-user-sudo.sh
#
# It takes no secret and names no cluster, namespace, bucket or other private infrastructure, and
# it reaches Debian's package archive, the Go module proxy and the GitHub Container Registry copy
# of the pinned jj (.github/ci-tools.yaml), and nothing else.
# PANE_USER_SUDO_EVIDENCE_DIR (a fresh directory under /tmp by default, kept and printed) keeps
# the transcript, the daemon's log, the nats-server's, each answer the daemon served and each Go
# row's output. The last line is `pane-user-sudo: PASS` or `pane-user-sudo: FAIL <what>`.
set -euo pipefail

script=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pane-rig.sh
. "$root/scripts/e2e/lib/pane-rig.sh"

# The accounts, the paths and the names this run makes on the box it runs in. Each is a plain name
# of this proof's own: the box is a throwaway container, and none of this names a deployment.
daemon_user=legiondaemon
pane_account=legionpane
pane_group=legionpane
# legion_binary, not legion_path: the rig's lib/rig.sh defines a legion_path function, which a
# variable of that name would read as the same thing to a reader of either file.
legion_binary=/usr/local/bin/legion
sudoers_file=/etc/sudoers.d/legion-panes
sudo_path=/usr/bin/sudo
# The tree, and the three issues of it: the root claim's, and one for each claim a stop is read on.
tree=PANE-1
first_issue=PANE-2
second_issue=PANE-3
# The daemon's stop grace for this run, in seconds. It is under the five seconds a shim gives an
# agent that ignores SIGTERM before it kills it (shim.DefaultGrace), so the stop of the pane whose
# stub ignores SIGTERM runs out of grace while that shim is still waiting, and `kill-pane` is what
# ends that pane. The floor of nine seconds the loader holds a stop grace to is kubernetes' alone:
# there it is the pod's termination grace, and the tmux runtime passes its shims no stop grace.
stop_grace=3
# How long the daemon's probe interval is in the rig's legion.yaml, which the read of each claim
# waits two of, so that the probe has run over every pane before the claims are read back.
probe_interval=5

# Which half of the run this process is: `daemon-user` for the run the daemon user makes, and
# empty for the provisioning that needs root, which ends by running this script again as that user.
phase=${PANE_USER_SUDO_PHASE:-}

# ---- the box ----------------------------------------------------------------------------------

# provision_the_box does everything this proof needs root for and then becomes the daemon user. It
# runs apt, writes /etc/sudoers.d and makes accounts, so it refuses a box that is not a container
# this run may spend.
provision_the_box() {
  local version password sql ancestor
  begin provisioning
  [ "$(id -u)" = 0 ] ||
    refuse "this proof provisions a whole box — Unix accounts, a sudo rule, a PostgreSQL cluster — so it runs as root in a throwaway container and nowhere else"
  evidence=${PANE_USER_SUDO_EVIDENCE_DIR:-$(mktemp -d /tmp/pane-user-sudo-evidence.XXXXXXXX)}
  mkdir -p "$evidence/logs"
  note "the run's evidence is $evidence"

  export DEBIAN_FRONTEND=noninteractive
  apt-get update >>"$evidence/logs/apt.log" 2>&1 || fail "apt-get update failed; see $evidence/logs/apt.log"
  # tmux, which the daemon supervises its panes under; sudo, which a pane switches user through;
  # PostgreSQL, the daemon's store, with the client the run makes its own database with; python3,
  # which the rig's helpers run, with the YAML reader .github/scripts/ci-tools.sh reads its
  # manifest with; jq, which scripts/daemon-contract.sh and the rig read JSON with; curl, which
  # reads the daemon's health and fetches the two tools below; and procps, for the `ps` that reads
  # whether the pane user has a process left.
  apt-get install -y --no-install-recommends tmux sudo postgresql postgresql-client python3 \
    python3-yaml jq curl procps ca-certificates >>"$evidence/logs/apt.log" 2>&1 ||
    fail "the packages this proof needs did not install; see $evidence/logs/apt.log"
  note "installed $(tmux -V), $(sudo --version | sed -n 1p) and $(psql --version)"
  # The jj the round-trip row's workspace act runs, as the pane user, at the version CI pins and
  # held to its digest (.github/ci-tools.yaml, the `jj` row). It goes where every user runs it.
  (
    # shellcheck source-path=SCRIPTDIR source=../../.github/scripts/ci-tools.sh
    source "$root/.github/scripts/ci-tools.sh" && ci_tools_fetch jj /usr/local/bin/jj
  ) >>"$evidence/logs/jj.log" 2>&1 || fail "the pinned jj did not install; see $evidence/logs/jj.log"
  chmod 0755 /usr/local/bin/jj
  note "installed $(jj --version)"

  # The cluster the packages above made, named by postgresql-common's own tool rather than read
  # out of /etc/postgresql: it lists the version and the name of every cluster it knows.
  version=$(pg_lsclusters -h | awk 'NR == 1 { print $1 }')
  [ -n "$version" ] || fail "postgresql-common lists no cluster, so the packages installed none"
  # The cluster asks every connection over loopback for a password, which is what makes the
  # daemon's own ~/.pgpass a key it reads. The `local` line is peer, so the cluster's own superuser
  # makes the role below without one.
  cat >"/etc/postgresql/$version/main/pg_hba.conf" <<'EOF'
local   all   postgres                 peer
host    all   all        127.0.0.1/32  scram-sha-256
host    all   all        ::1/128       scram-sha-256
EOF
  pg_ctlcluster "$version" main start >>"$evidence/logs/postgres.log" 2>&1 ||
    fail "the PostgreSQL $version cluster did not start; see $evidence/logs/postgres.log"
  until_true 60 "the PostgreSQL cluster to be ready" pg_isready -h 127.0.0.1 -p 5432

  # The two accounts, and the daemon user in the pane user's group: a boot under a pane user
  # refuses unless the daemon is in that group, since every file a pane reads is given to it.
  groupadd --system "$pane_group" || fail "the pane user's group $pane_group was not made"
  useradd --create-home --gid "$pane_group" --shell /bin/bash "$pane_account" ||
    fail "the pane user $pane_account was not made"
  useradd --create-home --shell /bin/bash "$daemon_user" || fail "the daemon user $daemon_user was not made"
  usermod --append --groups "$pane_group" "$daemon_user" ||
    fail "the daemon user $daemon_user was not put in the pane user's group $pane_group"
  note "the daemon user is $(id "$daemon_user"), and the pane user $(id "$pane_account")"

  # The pane user's Oh My Pi plugins, where the boot gate reads them as that user: an operator
  # installs them for the pane user, and this run stands in for that install with the two plugin
  # manifests the rig writes (pane_rig_write_plugin_manifests). The directory is made here, as
  # root, and given to the daemon user, who writes the manifests; the pane user's home is opened
  # to its own group, the daemon user among it, for that write, and every file under it stays
  # readable by the pane user. Nothing else of the pane user's home is the daemon's.
  pane_home=$(home_of "$pane_account")
  chmod 0750 "$pane_home" || fail "the pane user's home $pane_home could not be opened to its group"
  install -d -o "$daemon_user" -g "$pane_group" -m 0755 "$pane_home/.omp" ||
    fail "the pane user's plugin directory $pane_home/.omp could not be made"
  note "the pane user's plugin directory is $pane_home/.omp, which the daemon user writes the gate's manifests into"

  password=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  sql=$(mktemp /root/pane-user-sudo-sql.XXXXXXXX)
  # The role the daemon connects as, with a database of its own to connect to; the rig makes the
  # database it migrates on that server itself. The password reaches psql on its standard input,
  # so it stands on no command line, and the file it stands in is root's alone and removed here.
  printf "create role %s login createdb password '%s';\ncreate database %s owner %s;\n" \
    "$daemon_user" "$password" "$daemon_user" "$daemon_user" >"$sql"
  su postgres -s /bin/sh -c "psql -v ON_ERROR_STOP=1 -q" <"$sql" >>"$evidence/logs/postgres.log" 2>&1 ||
    { rm -f "$sql" && fail "the daemon's PostgreSQL role was not made; see $evidence/logs/postgres.log"; }
  rm -f "$sql"
  # The operator's own ~/.pgpass, which is how the daemon answers that cluster: the daemon user's,
  # 0600, and the only place this password is written. The run copies it into the home the daemon
  # runs under (the_daemons_keys), because this run gives the daemon a home of its own.
  (umask 077 && printf '127.0.0.1:5432:*:%s:%s\n' "$daemon_user" "$password" \
    >"$(home_of "$daemon_user")/.pgpass")
  chown "$daemon_user" "$(home_of "$daemon_user")/.pgpass"
  note "the cluster asks every loopback connection for a password, the daemon's role is $daemon_user, and its password is in that user's ~/.pgpass alone"

  # The `legion` the sudo rule names: one path, known before the rule is written, which both users
  # can run. The daemon runs each pane through its own binary (os.Executable), so this is the
  # binary that rule must admit.
  go -C "$root/packages/daemon" build -o "$legion_binary" ./cmd/legion >>"$evidence/logs/build.log" 2>&1 ||
    fail "packages/daemon/cmd/legion did not build; see $evidence/logs/build.log"
  chmod 0755 "$legion_binary"
  note "legion is $legion_binary, built from this checkout"

  # The rule as docs/deployment.md tells an operator to write it: this daemon user alone, as the
  # pane user alone, for this binary's worker-shim alone, with no password asked and with the
  # environment the daemon computes for the pane user kept (SETENV, which the daemon's `sudo -E`
  # needs).
  printf '%s ALL=(%s) NOPASSWD:SETENV: %s worker-shim *\n' "$daemon_user" "$pane_account" "$legion_binary" \
    >"$sudoers_file"
  chmod 0440 "$sudoers_file"
  visudo -c >>"$evidence/logs/sudoers.log" 2>&1 ||
    fail "visudo -c refused the rule in $sudoers_file; see $evidence/logs/sudoers.log"
  note "the sudo rule is: $(cat "$sudoers_file")"
  note "visudo -c accepts it: $(tail -n 1 "$evidence/logs/sudoers.log")"

  # The daemon user reads the checkout, to build from it and to run the Go rows, so the way down
  # to it is opened and what it holds is made readable. Nothing of it is made writable.
  for ancestor in $(ancestors_of "$root"); do
    chmod a+x "$ancestor" || fail "$ancestor could not be opened for the daemon user to walk through"
  done
  chmod -R a+rX "$root" || fail "the checkout could not be made readable to the daemon user"
  # git refuses a repository another user owns ("dubious ownership") to every command the daemon
  # user's run makes in it (lib/built-from.sh reads the head it builds from), so the checkout is
  # named safe for every user of this throwaway box.
  git config --system --add safe.directory "$root" || fail "the checkout could not be named a safe directory for git"
  chown -R "$daemon_user" "$evidence" || fail "the evidence directory could not be given to the daemon user"
  pass

  # The rest of the run is the daemon user's. It is exec'd, so this process keeps no privilege of
  # root's and the run has one last line, which is that run's.
  exec sudo -n -u "$daemon_user" -H env \
    PATH="$PATH" \
    PANE_USER_SUDO_PHASE=daemon-user \
    PANE_USER_SUDO_EVIDENCE_DIR="$evidence" \
    LEGION_E2E_PG_DSN="postgres://$daemon_user@127.0.0.1:5432/$daemon_user" \
    bash "$script"
}

# home_of USER is that Unix user's home directory.
home_of() { getent passwd "$1" | cut -d: -f6; }

# ancestors_of DIR prints DIR's ancestors below the root directory, so a caller can open the way
# down to DIR for another user.
ancestors_of() {
  local at=$1
  while [ "$at" != / ] && [ "$(dirname "$at")" != / ]; do
    at=$(dirname "$at")
    printf '%s\n' "$at"
  done
}

# ---- the daemon user's run --------------------------------------------------------------------

# the_daemons_keys puts every key an operator keeps for the daemon where the daemon reads it, each
# 0600 and this user's: the password file for the cluster that asks for one, the client key libpq
# falls back to, and the NATS nkey seed that is this daemon's own identity. The daemon names each
# of them itself (config.DaemonKeyFiles), and a boot under a pane user asks that user whether it
# can read every one. They stand under the HOME the daemon runs with, which is this run's own,
# since that is the home `~/.pgpass` and `~/.postgresql/postgresql.key` are read under.
the_daemons_keys() {
  local operators_pgpass
  begin the-daemons-keys
  pgpass=$daemon_home/.pgpass
  client_key=$daemon_home/.postgresql/postgresql.key
  nats_seed=$work/nats-daemon.seed
  operators_pgpass=$HOME/.pgpass
  [ -s "$operators_pgpass" ] ||
    fail "$operators_pgpass holds no password for the cluster, and the provisioning writes it there"
  (
    umask 077
    mkdir -p "$daemon_home/.postgresql"
    cp "$operators_pgpass" "$pgpass"
    printf 'the client key of this run, which no pane may read: %s\n' \
      "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" >"$client_key"
    the_nats_seed >"$nats_seed"
  )
  chmod 0600 "$pgpass" "$client_key" "$nats_seed"
  [ -s "$nats_seed" ] || fail "the daemon's NATS seed was not written"
  note "the daemon's keys: $(find "$pgpass" "$client_key" "$nats_seed" -printf '%p %M %u; ')"
  pass
}

# the_nats_seed prints a NATS nkey user seed, as `nk -gen user` writes one: the seed prefix and
# the user prefix, 32 random bytes, and the CRC-16 of all of it, base32 without padding (nkeys'
# EncodeSeed). It is the daemon's own NATS identity, which the NATS this run starts never asks for
# — the daemon connects to no broker here — and which a pane must not be able to read.
the_nats_seed() {
  python3 -c '
import base64
import os
import struct


def crc16(data):
    """The CRC-16 nkeys appends to a seed (CCITT, polynomial 0x1021, starting at zero)."""
    crc = 0
    for byte in data:
        crc ^= byte << 8
        for _ in range(8):
            crc = ((crc << 1) ^ 0x1021) & 0xFFFF if crc & 0x8000 else (crc << 1) & 0xFFFF
    return crc


# The two prefix bytes of a user seed: the seed prefix (18 << 3) carrying the top bits of the user
# prefix (20 << 3), and what is left of that prefix in the next byte.
raw = bytes([(18 << 3) | ((20 << 3) >> 5), ((20 << 3) & 31) << 3]) + os.urandom(32)
print(base64.b32encode(raw + struct.pack("<H", crc16(raw))).decode().rstrip("="))'
}

# every_read_refused REPORT prints each read the pane's stub was asked to make and what came of
# it, and fails unless every one of them was refused with Permission denied.
every_read_refused() {
  python3 -c '
import json
import sys

report = json.loads(sys.argv[1])
rows = report["reads"]
refused = bool(rows)
for row in rows:
    print("      " + row["path"] + ": " + (row["error"] if row["error"] else "read"))
    if row["read"] or row["error"] != "Permission denied":
        refused = False
sys.exit(0 if refused else 1)' "$1"
}

# every_launch_file_read REPORT prints each file the launch gave the pane and what came of reading
# it, and fails unless every one of them opened.
every_launch_file_read() {
  python3 -c '
import json
import sys

report = json.loads(sys.argv[1])
rows = report["launch_files"]
read = bool(rows)
for row in rows:
    print("      " + row["path"] + ": " + ("read" if row["read"] else row["error"]))
    if not row["read"]:
        read = False
sys.exit(0 if read else 1)' "$1"
}

# gone PID TICKS succeeds once no process runs at PID with the start TICKS, which is the bounded
# wait a stop is read by. It reads /proc/PID/stat, which every user reads, and never kill -0: a
# pane's root process is sudo's or the pane user's, and a signal the daemon's user may not send is
# no evidence that the process is gone.
gone() { [ "$(proc_start "$1")" != "$2" ]; }

# what_the_stop_left is the stop steps' timeout_hook: the time the stop took, every process of the
# box with its real and effective user, and each pane of the daemon's tmux server with what its
# shim printed there, which is the one place a shim under the pane user writes its log.
what_the_stop_left() {
  local pane
  echo "   the stop returned in ${elapsed:-?}ms"
  echo "   == ps -eo pid,ppid,pgid,sid,ruser,euser,stat,etime,args"
  ps -eo pid,ppid,pgid,sid,ruser,euser,stat,etime,args 2>&1 | sed 's/^/   /'
  echo "   == the panes of the daemon's tmux server $daemon_socket"
  TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" list-panes -a \
    -F '#{pane_id} pid=#{pane_pid} dead=#{pane_dead} status=#{pane_dead_status} command=#{pane_current_command}' 2>&1 |
    sed 's/^/   /'
  for pane in $(TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" list-panes -a -F '#{pane_id}' 2>/dev/null); do
    echo "   == what pane $pane shows"
    TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" capture-pane -p -J -S -200 -t "$pane" 2>&1 |
      grep -v '^$' | sed 's/^/   /'
  done
}

# no_process_of_the_pane_user succeeds when the pane user has no process left on this box.
no_process_of_the_pane_user() { ! ps -u "$pane_account" -o pid= >/dev/null 2>&1; }

# the_pane_user_ran_it WHOSE REPORT reads, from one pane's report, that the pane user ran it under
# that user's own account names, and prints what it read.
the_pane_user_ran_it() {
  local whose=$1 report=$2 uid account home user logname
  uid=$(pane_rig_at "$report" uid)
  account=$(pane_rig_at "$report" account)
  home=$(pane_rig_at "$report" home)
  user=$(pane_rig_at "$report" user)
  logname=$(pane_rig_at "$report" logname)
  { [ "$uid" = "$pane_uid" ] && [ "$account" = "$pane_account" ]; } ||
    fail "the $whose ran as uid $uid ($account), and the pane user $pane_account is uid $pane_uid"
  { [ "$home" = "$pane_home" ] && [ "$user" = "$pane_account" ] && [ "$logname" = "$pane_account" ]; } ||
    fail "the $whose holds HOME $home, USER $user and LOGNAME $logname, and the pane user's are $pane_home, $pane_account and $pane_account"
  observed "the $whose ran as $account (uid $uid), with HOME $home, USER $user and LOGNAME $logname"
}

# the_pane_read_what_it_may WHOSE REPORT reads, from one pane's report, that it read every file
# its launch gave it and none of the daemon's keys, and prints each read as it came back.
the_pane_read_what_it_may() {
  local whose=$1 report=$2 lines
  lines=$(every_launch_file_read "$report") ||
    fail "the $whose could not read a file its own launch gave it:"$'\n'"$lines"
  observed "the $whose read every file its launch gave it:"
  printf '%s\n' "$lines"
  lines=$(every_read_refused "$report") ||
    fail "the $whose read something of the daemon's own:"$'\n'"$lines"
  observed "the $whose was refused every key of the daemon's, and the daemon's own environment:"
  printf '%s\n' "$lines"
}

# the_daemon_found_it TOKEN reads that the claim TOKEN is on a pane of its own, that its shim's
# hello reached the daemon on the worker stream socket, and that the daemon's probe finds its
# process.
the_daemon_found_it() {
  local claim state pane
  claim=$(pane_rig_claim "$1") || fail "the daemon lists no claim $1"
  state=$(pane_rig_at "$claim" state)
  pane=$(pane_rig_at "$claim" locator.tmux.pane)
  [ "$state" = shim_connected ] ||
    fail "the claim $1 is in the state $state, and a claim whose shim said hello and whose agent has not registered is shim_connected"
  [ -n "$pane" ] || fail "the claim $1 names no pane"
  [ "$(pane_rig_at "$claim" processGone)" != true ] ||
    fail "the daemon's probe reports the process of the claim $1 gone"
  observed "legion claims list shows $1 on pane $pane in the state shim_connected: its shim's hello reached the daemon on $state_dir/worker-stream.sock, and the daemon's probe finds its process"
}

# the_go_row PACKAGE NAME runs one Go row that needs a real second Unix user and a real sudo, and
# holds it to its exit status and its own top-level `--- PASS` line, which starts the line: a
# subtest's pass line is indented, and stands in a run whose row failed. A row that has neither
# is named in go_rows_failed and its status returned, so the caller runs every row before it
# judges them and one run shows them all.
the_go_row() {
  local package=$1 name=$2 status=0 log=$evidence/logs/go-$2.log
  GOTMPDIR=$work/gotmp \
    LEGION_TEST_PANE_USER=$pane_account \
    LEGION_TEST_SUDO=$sudo_path \
    LEGION_TEST_LEGION=$legion_binary \
    LEGION_TEST_PG_DSN=$LEGION_E2E_PG_DSN \
    go -C "$root/packages/daemon" test -v -count=1 -run "^($name)\$" \
    -exec "$work/open-to-the-pane-user" "./$package/" >"$log" 2>&1 || status=$?
  if [ "$status" != 0 ] || ! grep -q "^--- PASS: $name (" "$log"; then
    note "go test -v -count=1 -run '^($name)\$' ./$package/ exited $status, and a row that passes exits 0 with a --- PASS line of its own; see $log"
    go_rows_failed+=("$name")
    return 1
  fi
  observed "$(grep -m1 "^--- PASS: $name (" "$log") (go test -v -count=1 -run '^($name)\$' ./$package/)"
}

# the_run is everything the daemon user does: the rig's daemon under a pane user, its panes, what
# each of them could read, their stops, and the three Go rows.
the_run() {
  local report claim token first second started elapsed grace_ms
  # The container this runs in keeps nothing once it ends, so a run that does not pass prints the
  # end of each of its logs (pane_rig_cleanup) where the container's own log keeps it.
  pane_rig_print_logs=1
  # The daemon's database password stands in its ~/.pgpass, one of the keys the pane user must not
  # read, and PGPASSWORD would outrank that file: the rig gives the daemon no PGPASSWORD here.
  pane_rig_keep_pgpassword_out=1
  pane_rig_setup pane-user-sudo pane-user-sudo "${PANE_USER_SUDO_EVIDENCE_DIR:-}"
  # Go keeps its caches under this account's own home, so one build serves the whole run; the
  # daemon's HOME is this run's own, so the keys it reads under a home — ~/.pgpass and
  # ~/.postgresql/postgresql.key — are this run's files and not the account's real ones.
  export GOPATH=$HOME/go GOMODCACHE=$HOME/go/pkg/mod GOCACHE=$HOME/.cache/go-build
  the_daemons_keys
  export HOME=$daemon_home
  pane_rig_legion=$legion_binary
  pane_rig_settings=(
    "nats_daemon_nkey_seed_file: $nats_seed"
    "worker_stop_timeout_seconds: $stop_grace"
  )
  pane_rig_prerequisites
  pane_rig_build
  pane_rig_services
  pane_rig_daemon "$pane_account"

  begin the-panes
  # What every pane's stub is asked to read: each key of the daemon's own, and the daemon's own
  # environment through /proc, which is where a pane would read its database URL.
  pane_rig_reads "$work/legion.yaml" "$work/operator-token" "$nats_seed" "$pgpass" "$client_key" \
    "/proc/$daemon_pid/environ"
  pane_rig_ignores_sigterm "$second_issue"
  token=$(pane_rig_spawn "$tree" "$tree" architect)
  first=$(pane_rig_spawn "$tree" "$first_issue" implementer)
  second=$(pane_rig_spawn "$tree" "$second_issue" tester)
  note "the tree's root claim is $token; the stops are read on $first and $second"
  for claim in "$token" "$first" "$second"; do
    until_true 180 "the pane of the claim $claim to be recorded" pane_rig_pane_pid "$claim"
    until_true 180 "the stub of the claim $claim to write its report" pane_rig_report "$claim"
  done
  pass

  begin each-pane-is-the-pane-users
  for claim in "$token" "$first" "$second"; do
    report=$(pane_rig_report "$claim") || fail "the stub of the claim $claim wrote no report"
    printf '%s\n' "$report" >"$evidence/answers/report-$claim.json"
    the_pane_user_ran_it "stub of $claim" "$report"
    the_pane_read_what_it_may "stub of $claim" "$report"
  done
  pass

  begin the-daemon-finds-each-pane
  # Two of the daemon's probe intervals, so that its probe has read every pane at least once
  # before the claims are read back: a claim whose process the probe did not find is marked gone.
  note "waiting $((2 * probe_interval))s, two of the daemon's probe intervals, before reading the claims back"
  sleep "$((2 * probe_interval))"
  for claim in "$token" "$first" "$second"; do
    the_daemon_found_it "$claim"
  done
  pass

  begin the-first-claim-is-stopped
  first_pane=$(pane_rig_pane_pid "$first") || fail "the pane of the claim $first is gone"
  first_start=$(proc_start "$first_pane")
  grace_ms=$((stop_grace * 1000))
  started=$(date +%s%3N)
  pane_rig_stop "$first"
  elapsed=$(($(date +%s%3N) - started))
  # shellcheck disable=SC2034 # until_true (lib/rig.sh) runs it when a wait below gives up
  timeout_hook=what_the_stop_left
  until_true 60 "the pane of the claim $first to be gone" gone "$first_pane" "$first_start"
  [ "$elapsed" -lt "$grace_ms" ] ||
    fail "the stop of $first took ${elapsed}ms, the whole of its ${grace_ms}ms stop grace: its agent did not end on the daemon's shutdown frame"
  observed "the stop of $first returned in ${elapsed}ms, inside its ${grace_ms}ms stop grace, and its pane's process $first_pane is gone: the shutdown frame the daemon sent on that claim's connection ended its agent"
  pass

  begin the-second-claim-is-killed
  second_pane=$(pane_rig_pane_pid "$second") || fail "the pane of the claim $second is gone"
  second_start=$(proc_start "$second_pane")
  started=$(date +%s%3N)
  pane_rig_stop "$second"
  elapsed=$(($(date +%s%3N) - started))
  until_true 60 "the pane of the claim $second to be gone" gone "$second_pane" "$second_start"
  [ "$elapsed" -ge "$grace_ms" ] ||
    fail "the stop of $second took ${elapsed}ms, less than its ${grace_ms}ms stop grace: its stub was to ignore SIGTERM and the end of its input, so the stop had to kill its pane"
  observed "the stop of $second took ${elapsed}ms, the whole of its ${grace_ms}ms stop grace, and its pane's process $second_pane is gone: its stub ignored SIGTERM and the end of its input, so kill-pane is what ended it"
  pass

  begin the-pane-user-has-nothing-left
  elapsed=
  pane_rig_close "$token"
  until_true 120 "every process of the pane user $pane_account to be gone" no_process_of_the_pane_user
  observed "with the tree closed, ps -u $pane_account lists no process at all"
  pass

  begin the-go-rows-under-the-sudo-rule
  mkdir -p "$work/gotmp"
  chmod a+x "$work/gotmp"
  # `go test` builds each row's test binary under GOTMPDIR, in a directory of its own only this
  # user may enter, and the round-trip row runs a copy of that binary as the pane user through the
  # real sudo. So every row runs its binary through this, which opens the binary and the way down
  # to it and then runs it as `go test` would.
  cat >"$work/open-to-the-pane-user" <<EOF
#!/bin/sh
# Opens the test binary \$1 and every directory from GOTMPDIR down to it, then runs it.
set -eu
binary=\$1
chmod a+rx "\$binary"
at=\$(dirname "\$binary")
while [ "\$at" != "$work/gotmp" ] && [ "\$at" != / ]; do
  chmod a+x "\$at"
  at=\$(dirname "\$at")
done
exec "\$@"
EOF
  chmod 0755 "$work/open-to-the-pane-user"
  go_rows_failed=()
  the_go_row internal/runtime/tmux TestRealTmuxAPaneUnderThePaneUser || true
  the_go_row internal/daemon TestRealBootProbeThroughTheSudoRule || true
  the_go_row cmd/legion TestTheRealSwitchRoundTripsEachOpWithTheHost || true
  the_go_row cmd/legion TestTheRealSwitchEndsAHelperThatWillNotStop || true
  [ "${#go_rows_failed[@]}" -eq 0 ] ||
    fail "${#go_rows_failed[@]} of the four Go rows did not pass: ${go_rows_failed[*]}; see each one's log under $evidence/logs"
  pass
}

if [ "$phase" = daemon-user ]; then
  pane_uid=$(id -u "$pane_account")
  pane_home=$(home_of "$pane_account")
  the_run
  run_end
else
  trap 'pane_rig_cleanup "$?"' EXIT
  provision_the_box
fi
