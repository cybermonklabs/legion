# shellcheck shell=bash disable=SC2154 # root, work, evidence and daemon_home are the caller's and lib/pane-rig.sh's (see the header)
# The box the live proofs of a deployment whose panes run as a Unix user of their own run on, and
# the start of the run each of them makes as the daemon user: pane-user-sudo.sh, which reads what a
# pane of that user can read, and pane-user-hostile.sh, which reads what such a pane can do to the
# daemon. Both provision the box the one way docs/deployment.md tells an operator to, so the way is
# here:
#
#   - tmux, which the daemon supervises its panes under, sudo, which a pane switches user
#     through, and PostgreSQL, its store, are installed, and so are the tools a boot whose
#     configuration names a project resolves beside git: the pinned jj and Debian's gh;
#   - a PostgreSQL cluster whose pg_hba asks the daemon's role for a password, so that the
#     daemon's `~/.pgpass` is a key it really reads;
#   - a daemon user, a pane user with a group of its own, and the daemon user in that group;
#   - the pane user's own Oh My Pi profile, holding the two plugin manifests the boot gate reads
#     as that user, installed as that user's own, as an operator installs a pane user's plugins;
#   - the sudo rule, `<daemon user> ALL=(<pane user>) NOPASSWD:SETENV: <legion> worker-shim *`, in
#     a file of /etc/sudoers.d that `visudo -c` accepts;
#   - `legion` built where both users can run it, at the path that rule names, from a disposable
#     copy of the checkout made inside the container, which the run builds and tests in place of
#     the checkout itself, so nothing of a host's bind-mounted checkout changes;
#   - the daemon's keys as an operator writes them, each the daemon user's and 0600: the
#     legion.yaml that holds `postgres_dsn`, the operator bearer's file, a NATS seed of the
#     daemon's own, `~/.pgpass` and `~/.postgresql/postgresql.key`.
#
# Sourced by the entry script after lib/pane-rig.sh, never run: it takes that file's begin, note,
# pass, refuse and fail, lib/rig.sh's until_true, and the layout pane_rig_setup settles. The entry
# script calls, as root:
#
#   pane_user_box_provision SLUG EVIDENCE            everything above but the daemon's keys
#   pane_user_box_become_the_daemon_user SCRIPT NAME=VALUE…
#                                                    the rest of the run, SCRIPT again as the
#                                                    daemon user, with the names given set
#
# and, in the run that second call execs:
#
#   pane_user_box_daemon LABEL SLUG EVIDENCE SETTING…
#                                                    the daemon's keys, and the rig's daemon under
#                                                    the pane user (pane_rig_daemon) with SETTING
#                                                    lines in its legion.yaml beside the NATS seed's
#
# The box is a throwaway container: each account, path and name here is a plain name of these
# proofs' own, and none of it names a deployment.

daemon_user=legiondaemon
pane_account=legionpane
pane_group=legionpane
# legion_binary, not legion_path: the rig's lib/rig.sh defines a legion_path function, which a
# variable of that name would read as the same thing to a reader of either file.
legion_binary=/usr/local/bin/legion
sudoers_file=/etc/sudoers.d/legion-panes
sudo_path=/usr/bin/sudo

# What pane_user_box_daemon reads of the pane user, and where pane_user_box_keys writes each key of
# the daemon's own.
pane_uid=''
pane_home=''
pgpass=''
client_key=''
nats_seed=''
# The checkout the entry script ran from, which the run only reads: provisioning builds and tests
# a disposable copy of it (pane_user_box_provision), and root names that copy from then on.
pane_user_box_source=''

# pane_user_box_provision SLUG EVIDENCE does everything a proof of this box needs root for but
# becoming the daemon user: it runs apt, writes /etc/sudoers.d and makes accounts, so it refuses a
# box that is not a container this run may spend. EVIDENCE is the directory the run keeps its
# evidence in, a fresh one under /tmp named for SLUG when it is empty, and is `evidence` from here
# on. It names the run's last line and turns on the printing of each log's end first, so a box that
# fails to provision still ends on `<SLUG>: FAIL …` with the end of each log in the container's own
# output. It begins the provisioning check, and its caller ends it (pass), so a caller that needs
# more of root makes that part of the same check.
pane_user_box_provision() {
  local slug=$1 version password sql ancestor daemon_account_home source_head file jj_url jj_member jj_digest jj_dir
  pane_rig_label=$slug
  pane_rig_print_logs=1
  begin provisioning
  [ "$(id -u)" = 0 ] ||
    refuse "this proof provisions a whole box — Unix accounts, a sudo rule, a PostgreSQL cluster — so it runs as root in a throwaway container and nowhere else"
  evidence=${2:-$(mktemp -d "/tmp/$slug-evidence.XXXXXXXX")}
  mkdir -p "$evidence/logs"
  note "the run's evidence is $evidence"

  # The build and the Go rows run from a disposable checkout under /tmp, never from the checkout
  # the script was run from, which may be the host's own bind-mounted one: no mode, owner, index
  # or .git and .jj file of it is changed, and the documented `docker run` mounts it read-only.
  # The copy is a git repository of its own at the source's HEAD (git's view of a jj working copy
  # is its parent), holding every file the source tracks and every untracked file git does not
  # ignore, as they stand now, and no file it deletes, so the Go toolchain stamps the build with
  # the source's revision and whether it was modified (vcs.revision, vcs.modified), and
  # lib/built-from.sh prints that revision and the working tree's diff. It copies none of the
  # source's git configuration or hooks. git refuses a repository another user owns, which the
  # source is when the host's user owns the mount and the copy is once given to the daemon user,
  # so each is named safe for this throwaway box before git reads it.
  pane_user_box_source=$root
  git config --system --add safe.directory "$pane_user_box_source" ||
    fail "the source checkout could not be named a safe directory for git"
  source_head=$(GIT_OPTIONAL_LOCKS=0 git -C "$pane_user_box_source" rev-parse HEAD) ||
    fail "the source checkout has no git HEAD to stamp the build with"
  root=$(mktemp -d "/tmp/$slug-checkout.XXXXXXXX")
  (
    git init -q "$root" &&
      git -C "$root" -c protocol.file.allow=always fetch -q --depth=1 --no-tags "$pane_user_box_source" "$source_head" &&
      git -C "$root" update-ref --no-deref HEAD "$source_head" &&
      git -C "$root" read-tree "$source_head"
  ) >>"$evidence/logs/checkout.log" 2>&1 ||
    fail "the disposable checkout could not read the source commit; see $evidence/logs/checkout.log"
  GIT_OPTIONAL_LOCKS=0 git -C "$pane_user_box_source" ls-files -z --cached --others --exclude-standard --deduplicate \
    >"$evidence/source-files" 2>>"$evidence/logs/checkout.log" ||
    fail "the source working files could not be listed; see $evidence/logs/checkout.log"
  # Deleted paths stay absent in the copy. NUL delimiters keep every existing path whole.
  while IFS= read -r -d '' file; do
    if [ -e "$pane_user_box_source/$file" ] || [ -L "$pane_user_box_source/$file" ]; then
      printf '%s\0' "$file"
    fi
  done <"$evidence/source-files" >"$evidence/checkout-files"
  tar -C "$pane_user_box_source" -cf - --null --verbatim-files-from -T "$evidence/checkout-files" \
    2>>"$evidence/logs/checkout.log" | tar -C "$root" -xf - 2>>"$evidence/logs/checkout.log" ||
    fail "the source working files could not be copied; see $evidence/logs/checkout.log"
  rm -f "$evidence/source-files" "$evidence/checkout-files"
  git config --system --add safe.directory "$root" ||
    fail "the disposable checkout could not be named a safe directory for git"
  note "the source is $pane_user_box_source at git HEAD $source_head; the build and tests use its working files in $root"

  export DEBIAN_FRONTEND=noninteractive
  apt-get update >>"$evidence/logs/apt.log" 2>&1 || fail "apt-get update failed; see $evidence/logs/apt.log"
  # tmux, which the daemon supervises its panes under; sudo, which a pane switches user through;
  # PostgreSQL, the daemon's store, with the client the run makes its own database with; python3,
  # which the rig's helpers run, with the YAML reader the jj row below is read with; jq, which
  # scripts/daemon-contract.sh reads contract JSON with; curl, which reads the daemon's health and
  # fetches the tools a caller installs; procps, for the `ps` that reads whether the pane user has
  # a process left; and gh, the real one a boot resolves where its configuration names a project
  # (resolveTools, which refuses a gh that is a script): .github/ci-tools.yaml has no gh row, so
  # it is Debian 13's package, pinned by the release as every other package here is.
  apt-get install -y --no-install-recommends tmux sudo postgresql postgresql-client python3 \
    python3-yaml jq curl procps ca-certificates gh >>"$evidence/logs/apt.log" 2>&1 ||
    fail "the packages this proof needs did not install; see $evidence/logs/apt.log"
  note "installed $(tmux -V), $(sudo --version | sed -n 1p), $(psql --version) and $(gh --version | sed -n 1p)"
  # The jj a boot whose configuration names a project resolves (resolveTools, held to
  # checkJJVersion's floor) and pane-user-sudo.sh's round-trip row runs as the pane user, at the
  # version CI pins and held to its digest: the `jj` row of .github/ci-tools.yaml names the release
  # tarball (mirror_from), the member of it that is the binary (mirror_member) and that binary's
  # sha256 (digest). It goes where every user runs it. The box reads the row itself rather than
  # source .github/scripts/ci-tools.sh: that file picks its fetch function at run time, by a name
  # ci_tools__source_fetch writes into a variable, which the source scan of
  # lib/start-settings.test.ts cannot read in any file a script of scripts/e2e sources.
  { read -r jj_url && read -r jj_member && read -r jj_digest; } < <(
    python3 - "$root/.github/ci-tools.yaml" 2>>"$evidence/logs/jj.log" <<'EOF'
import sys
import yaml

with open(sys.argv[1]) as manifest:
    row = next(row for row in yaml.safe_load(manifest)["tools"] if row["name"] == "jj")
for field in ("mirror_from", "mirror_member", "digest"):
    print(row[field])
EOF
  ) && [ -n "$jj_url" ] && [ -n "$jj_member" ] && [ -n "$jj_digest" ] ||
    fail "the jj row of .github/ci-tools.yaml could not be read; see $evidence/logs/jj.log"
  jj_dir=$(mktemp -d "/tmp/$slug-jj.XXXXXXXX") || fail "the box could not make a directory to fetch jj into"
  curl -fsSL --retry 3 -o "$jj_dir/jj.tar.gz" "$jj_url" 2>>"$evidence/logs/jj.log" ||
    fail "the pinned jj could not be fetched from $jj_url; see $evidence/logs/jj.log"
  tar -xzf "$jj_dir/jj.tar.gz" -C "$jj_dir" "$jj_member" 2>>"$evidence/logs/jj.log" ||
    fail "the tarball at $jj_url holds no $jj_member; see $evidence/logs/jj.log"
  echo "$jj_digest  $jj_dir/$jj_member" | sha256sum -c - >>"$evidence/logs/jj.log" 2>&1 ||
    fail "the $jj_member of $jj_url is not the jj .github/ci-tools.yaml pins (sha256 $jj_digest); see $evidence/logs/jj.log"
  install -m 0755 "$jj_dir/$jj_member" /usr/local/bin/jj || fail "the pinned jj could not be put at /usr/local/bin/jj"
  rm -rf -- "$jj_dir"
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

  # The daemon user owns the disposable checkout, so its run's git and go read and refresh it as
  # its own, and every user reads it, the pane user's Go rows among them. Nothing of it is the
  # source's: the source is only read. Each directory above it must let both users walk through.
  chown -hR "$daemon_user" "$root" || fail "the disposable checkout could not be given to the daemon user"
  for ancestor in $(pane_user_box_ancestors_of "$root"); do
    sudo -n -u "$daemon_user" test -x "$ancestor" && sudo -n -u "$pane_account" test -x "$ancestor" ||
      fail "$ancestor, above the disposable checkout, does not let the daemon user and the pane user walk through"
  done
  chmod -R a+rX "$root" || fail "the disposable checkout could not be made readable to the pane user"

  # The pane user's own Oh My Pi profile, where the boot gate reads the plugins as that user: an
  # operator installs a pane user's plugins as that user, so the profile is that user's to write,
  # as every pane's is (docs/deployment.md, "Running panes as their own user"). This run stands
  # in for that install with the two plugin manifests the rig writes
  # (pane_rig_write_plugin_manifests), written here as root and given to the pane user whole. The
  # pane user's home is opened to its own group, the daemon user among it, which reads the
  # manifests and writes nothing there.
  pane_home=$(pane_rig_home_of "$pane_account") || fail "the pane user's home could not be read: $pane_home"
  chmod 0750 "$pane_home" || fail "the pane user's home $pane_home could not be opened to its group"
  pane_rig_write_plugin_manifests "$pane_home"
  chown -R "$pane_account:$pane_group" "$pane_home/.omp" ||
    fail "the pane user's profile $pane_home/.omp could not be given to the pane user"
  note "the pane user's profile is $pane_home/.omp, its own: $(find "$pane_home/.omp" -name package.json -printf '%p %u %M; ')"

  password=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  sql=$(mktemp "/root/$slug-sql.XXXXXXXX")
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
  # runs under (pane_user_box_keys), because this run gives the daemon a home of its own.
  daemon_account_home=$(pane_rig_home_of "$daemon_user") ||
    fail "the daemon user's home could not be read: $daemon_account_home"
  (umask 077 && printf '127.0.0.1:5432:*:%s:%s\n' "$daemon_user" "$password" >"$daemon_account_home/.pgpass")
  chown "$daemon_user" "$daemon_account_home/.pgpass"
  note "the cluster asks every loopback connection for a password, the daemon's role is $daemon_user, and its password is in that user's ~/.pgpass alone"

  # The `legion` the sudo rule names: one path, known before the rule is written, which both users
  # can run. legiond runs each pane through the legion beside it, so this is the binary that rule
  # must admit, and legiond goes beside it.
  go -C "$root/packages/daemon" build -o "$legion_binary" ./cmd/legion >>"$evidence/logs/build.log" 2>&1 ||
    fail "packages/daemon/cmd/legion did not build; see $evidence/logs/build.log"
  go -C "$root/packages/daemon" build -o "$(dirname "$legion_binary")/legiond" ./cmd/legiond >>"$evidence/logs/build.log" 2>&1 ||
    fail "packages/daemon/cmd/legiond did not build; see $evidence/logs/build.log"
  chmod 0755 "$legion_binary" "$(dirname "$legion_binary")/legiond"
  note "legion is $legion_binary, with legiond beside it, built from the disposable checkout $root"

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
}

# pane_user_box_become_the_daemon_user SCRIPT NAME=VALUE… gives the evidence directory to the daemon
# user, ends the provisioning check, and runs SCRIPT again as that user, from the disposable
# checkout (SCRIPT's own path below it, and the directory the run starts in, which the daemon user
# owns where the source mount may let it read nothing), with PATH, the names given and
# LEGION_E2E_PG_DSN, which names the cluster's database of that user's own; every other name of
# root's environment is left behind. It execs, so the process keeps no privilege of root's and the
# run has one last line, which is that run's.
pane_user_box_become_the_daemon_user() {
  local script=$1
  shift
  case $script in
    "$pane_user_box_source"/*) script=$root/${script#"$pane_user_box_source"/} ;;
    *) fail "$script is not below the checkout $pane_user_box_source, so it has no copy in the disposable checkout $root" ;;
  esac
  chown -R "$daemon_user" "$evidence" || fail "the evidence directory could not be given to the daemon user"
  cd "$root" || fail "the disposable checkout $root could not be entered"
  pass
  exec sudo -n -u "$daemon_user" -H env \
    PATH="$PATH" \
    "$@" \
    LEGION_E2E_PG_DSN="postgres://$daemon_user@127.0.0.1:5432/$daemon_user" \
    bash "$script"
}

# pane_user_box_ancestors_of DIR prints DIR's ancestors below the root directory, so a caller can
# open the way down to DIR for another user.
pane_user_box_ancestors_of() {
  local at=$1
  while [ "$at" != / ] && [ "$(dirname "$at")" != / ]; do
    at=$(dirname "$at")
    printf '%s\n' "$at"
  done
}

# pane_user_box_daemon LABEL SLUG EVIDENCE SETTING… is the start of the run the daemon user makes:
# the rig's setup (pane_rig_setup LABEL SLUG EVIDENCE), the daemon's keys where it reads them, and
# the rig's daemon under the pane user, built at the path the sudo rule names, with the daemon's
# NATS seed and each SETTING line in its legion.yaml. The container this runs in keeps nothing once
# it ends, so a run that does not pass prints the end of each of its logs (pane_rig_cleanup) where
# the container's own log keeps it.
pane_user_box_daemon() {
  local label=$1 slug=$2 evidence_dir=$3
  shift 3
  pane_rig_print_logs=1
  # The daemon's database password stands in its ~/.pgpass, one of the keys the pane user must not
  # read, and PGPASSWORD would outrank that file: the rig gives the daemon no PGPASSWORD here.
  pane_rig_keep_pgpassword_out=1
  pane_rig_setup "$label" "$slug" "$evidence_dir"
  pane_uid=$(id -u "$pane_account") || fail "this box has no pane user $pane_account"
  pane_home=$(pane_rig_home_of "$pane_account") || fail "the pane user's home could not be read: $pane_home"
  # Go keeps its caches under this account's own home, so one build serves the whole run; the
  # daemon's HOME is this run's own, so the keys it reads under a home — ~/.pgpass and
  # ~/.postgresql/postgresql.key — are this run's files and not the account's real ones.
  export GOPATH=$HOME/go GOMODCACHE=$HOME/go/pkg/mod GOCACHE=$HOME/.cache/go-build
  pane_user_box_keys
  export HOME=$daemon_home
  pane_rig_legion=$legion_binary
  pane_rig_settings=("nats_daemon_nkey_seed_file: $nats_seed" "$@")
  pane_rig_prerequisites
  pane_rig_build
  pane_rig_services
  pane_rig_daemon "$pane_account"
}

# pane_user_box_keys puts every key an operator keeps for the daemon where the daemon reads it,
# each 0600 and this user's: the password file for the cluster that asks for one, the client key
# libpq falls back to, and the NATS nkey seed that is this daemon's own identity, at pgpass,
# client_key and nats_seed. The daemon names each of them itself (config.DaemonKeyFiles), and a
# boot under a pane user asks that user whether it can read every one. They stand under the HOME
# the daemon runs with, which is this run's own, since that is the home `~/.pgpass` and
# `~/.postgresql/postgresql.key` are read under.
pane_user_box_keys() {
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
    pane_user_box_nats_seed >"$nats_seed"
  )
  chmod 0600 "$pgpass" "$client_key" "$nats_seed"
  [ -s "$nats_seed" ] || fail "the daemon's NATS seed was not written"
  note "the daemon's keys: $(find "$pgpass" "$client_key" "$nats_seed" -printf '%p %M %u; ')"
  pass
}

# pane_user_box_nats_seed prints a NATS nkey user seed, as `nk -gen user` writes one: the seed
# prefix and the user prefix, 32 random bytes, and the CRC-16 of all of it, base32 without padding
# (nkeys' EncodeSeed). It is the daemon's own NATS identity, which the NATS the rig starts never
# asks for — the daemon connects to no broker here — and which a pane must not be able to read.
pane_user_box_nats_seed() {
  python3 -c '
import base64
import binascii
import os
import struct

# The two prefix bytes of a user seed: the seed prefix (18 << 3) carrying the top bits of the user
# prefix (20 << 3), and what is left of that prefix in the next byte.
raw = bytes([(18 << 3) | ((20 << 3) >> 5), ((20 << 3) & 31) << 3]) + os.urandom(32)
print(base64.b32encode(raw + struct.pack("<H", binascii.crc_hqx(raw, 0))).decode().rstrip("="))'
}

# pane_user_box_gone PID TICKS succeeds once no process runs at PID with the start TICKS, which is
# the bounded wait a process of the pane user's is read gone by. It reads /proc/PID/stat, which
# every user reads, and never kill -0: a pane's root process is sudo's or the pane user's, and a
# signal the daemon's user may not send is no evidence that the process is gone.
pane_user_box_gone() { [ "$(proc_start "$1")" != "$2" ]; }

# pane_user_box_nothing_left succeeds when the pane user has no process left on this box.
pane_user_box_nothing_left() { ! ps -u "$pane_account" -o pid= >/dev/null 2>&1; }
