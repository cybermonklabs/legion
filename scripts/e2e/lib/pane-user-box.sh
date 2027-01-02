# shellcheck shell=bash disable=SC2154 # root, work, evidence and daemon_home are the caller's and lib/pane-rig.sh's (see the header)

daemon_user=legiondaemon
pane_account=legionpane
pane_group=legionpane
legion_binary=/usr/local/bin/legion
sudoers_file=/etc/sudoers.d/legion-panes
sudo_path=/usr/bin/sudo

pane_uid=''
pane_home=''
pgpass=''
client_key=''
nats_seed=''
pane_user_box_source=''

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

  pane_user_box_source=$root
  # git also checks the .git directory itself when the fetch below runs upload-pack in it, so both are named.
  if ! git config --system --add safe.directory "$pane_user_box_source" ||
    ! git config --system --add safe.directory "$pane_user_box_source/.git"; then
    fail "the source checkout could not be named a safe directory for git"
  fi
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
  apt-get install -y --no-install-recommends tmux sudo postgresql postgresql-client python3 \
    python3-yaml curl procps ca-certificates gh >>"$evidence/logs/apt.log" 2>&1 ||
    fail "the packages this proof needs did not install; see $evidence/logs/apt.log"
  note "installed $(tmux -V), $(sudo --version | sed -n 1p), $(psql --version) and $(gh --version | sed -n 1p)"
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

  version=$(pg_lsclusters -h | awk 'NR == 1 { print $1 }')
  [ -n "$version" ] || fail "postgresql-common lists no cluster, so the packages installed none"
  cat >"/etc/postgresql/$version/main/pg_hba.conf" <<'EOF'
local   all   postgres                 peer
host    all   all        127.0.0.1/32  scram-sha-256
host    all   all        ::1/128       scram-sha-256
EOF
  pg_ctlcluster "$version" main start >>"$evidence/logs/postgres.log" 2>&1 ||
    fail "the PostgreSQL $version cluster did not start; see $evidence/logs/postgres.log"
  until_true 60 "the PostgreSQL cluster to be ready" pg_isready -h 127.0.0.1 -p 5432

  groupadd --system "$pane_group" || fail "the pane user's group $pane_group was not made"
  useradd --create-home --gid "$pane_group" --shell /bin/bash "$pane_account" ||
    fail "the pane user $pane_account was not made"
  useradd --create-home --shell /bin/bash "$daemon_user" || fail "the daemon user $daemon_user was not made"
  usermod --append --groups "$pane_group" "$daemon_user" ||
    fail "the daemon user $daemon_user was not put in the pane user's group $pane_group"
  note "the daemon user is $(id "$daemon_user"), and the pane user $(id "$pane_account")"

  chown -hR "$daemon_user" "$root" || fail "the disposable checkout could not be given to the daemon user"
  for ancestor in $(pane_user_box_ancestors_of "$root"); do
    sudo -n -u "$daemon_user" test -x "$ancestor" && sudo -n -u "$pane_account" test -x "$ancestor" ||
      fail "$ancestor, above the disposable checkout, does not let the daemon user and the pane user walk through"
  done
  chmod -R a+rX "$root" || fail "the disposable checkout could not be made readable to the pane user"

  pane_home=$(pane_rig_home_of "$pane_account") || fail "the pane user's home could not be read: $pane_home"
  chmod 0750 "$pane_home" || fail "the pane user's home $pane_home could not be opened to its group"
  mkdir -p "$pane_home/.omp" || fail "the pane user's profile $pane_home/.omp could not be made"
  chown -R "$pane_account:$pane_group" "$pane_home/.omp" ||
    fail "the pane user's profile $pane_home/.omp could not be given to the pane user"
  note "the pane user's profile is $pane_home/.omp, its own: $(stat -c '%U %A' "$pane_home/.omp")"

  password=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  sql=$(mktemp "/root/$slug-sql.XXXXXXXX")
  printf "create role %s login createdb password '%s';\ncreate database %s owner %s;\n" \
    "$daemon_user" "$password" "$daemon_user" "$daemon_user" >"$sql"
  su postgres -s /bin/sh -c "psql -v ON_ERROR_STOP=1 -q" <"$sql" >>"$evidence/logs/postgres.log" 2>&1 ||
    { rm -f "$sql" && fail "the daemon's PostgreSQL role was not made; see $evidence/logs/postgres.log"; }
  rm -f "$sql"
  daemon_account_home=$(pane_rig_home_of "$daemon_user") ||
    fail "the daemon user's home could not be read: $daemon_account_home"
  (umask 077 && printf '127.0.0.1:5432:*:%s:%s\n' "$daemon_user" "$password" >"$daemon_account_home/.pgpass")
  chown "$daemon_user" "$daemon_account_home/.pgpass"
  note "the cluster asks every loopback connection for a password, the daemon's role is $daemon_user, and its password is in that user's ~/.pgpass alone"

  go -C "$root/packages/daemon" build -o "$legion_binary" ./cmd/legion >>"$evidence/logs/build.log" 2>&1 ||
    fail "packages/daemon/cmd/legion did not build; see $evidence/logs/build.log"
  go -C "$root/packages/daemon" build -o "$(dirname "$legion_binary")/legiond" ./cmd/legiond >>"$evidence/logs/build.log" 2>&1 ||
    fail "packages/daemon/cmd/legiond did not build; see $evidence/logs/build.log"
  chmod 0755 "$legion_binary" "$(dirname "$legion_binary")/legiond"
  note "legion is $legion_binary, with legiond beside it, built from the disposable checkout $root"

  printf '%s ALL=(%s) NOPASSWD:SETENV: %s worker-shim *, %s pane-host *\n' "$daemon_user" "$pane_account" "$legion_binary" "$legion_binary" \
    >"$sudoers_file"
  chmod 0440 "$sudoers_file"
  visudo -c >>"$evidence/logs/sudoers.log" 2>&1 ||
    fail "visudo -c refused the rule in $sudoers_file; see $evidence/logs/sudoers.log"
  note "the sudo rule is: $(cat "$sudoers_file")"
  note "visudo -c accepts it: $(tail -n 1 "$evidence/logs/sudoers.log")"
}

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

pane_user_box_ancestors_of() {
  local at=$1
  while [ "$at" != / ] && [ "$(dirname "$at")" != / ]; do
    at=$(dirname "$at")
    printf '%s\n' "$at"
  done
}

pane_user_box_daemon() {
  local label=$1 slug=$2 evidence_dir=$3
  shift 3
  pane_rig_print_logs=1
  pane_rig_keep_pgpassword_out=1
  pane_rig_setup "$label" "$slug" "$evidence_dir"
  pane_uid=$(id -u "$pane_account") || fail "this box has no pane user $pane_account"
  pane_home=$(pane_rig_home_of "$pane_account") || fail "the pane user's home could not be read: $pane_home"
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

pane_user_box_gone() { [ "$(proc_start "$1")" != "$2" ]; }

pane_user_box_nothing_left() { ! ps -u "$pane_account" -o pid= >/dev/null 2>&1; }
