#!/usr/bin/env bash
# Container-only driver for the real generator/installer over native captures.
# This replays command boundaries; it neither installs debs nor builds an image.
# The installer reads a debs directory this driver fills with the captured
# package-record surrogates, one per lock row, as the image build binds a context.
set -euo pipefail
shopt -s inherit_errexit
[[ ${BASH_SOURCE[0]} == /src/scripts/testdata/apt-lock/replay-test.sh && -f /.dockerenv && -d /scratch ]] || {
  printf 'APT replay must run through the disposable-container launcher\n' >&2
  exit 2
}
[[ $# -eq 2 ]] || exit 2
mode=$1
architecture=$2
case $mode in generator|installer) ;; *) exit 2 ;; esac
case $architecture in amd64) other_architecture=arm64 ;; arm64) other_architecture=amd64 ;; *) exit 2 ;; esac
# shellcheck source=.github/scripts/test-lib.sh
source /src/.github/scripts/test-lib.sh
# shellcheck source=scripts/apt-lock-lib.sh
source /src/scripts/apt-lock-lib.sh
export LC_ALL=C TMPDIR=/scratch/tmp
mkdir -p "$TMPDIR" /scratch/bin /scratch/reference
export REPLAY_CAPTURE="/src/scripts/testdata/apt-lock/native/$architecture"
golden="/src/scripts/testdata/apt-lock/listener-runtime.$architecture.lock"
apt_metadata lock "$golden" > /scratch/reference/metadata
apt_lock_rows "$golden" "$architecture" > /scratch/reference/rows
awk '{print $5}' /scratch/reference/rows > /scratch/reference/expected-files
awk 'NR > 1 { sub(/^.*\//, ""); print }' "$REPLAY_CAPTURE/install/deb-inventory.txt" | sort > /scratch/reference/inventory
cmp /scratch/reference/expected-files /scratch/reference/inventory
while read -r name version arch digest filename _; do
  record="$REPLAY_CAPTURE/package-$name-$arch.txt"
  [[ $(apt_package_sha256 "$record" "$name" "$version" "$arch") == "$digest" ]]
  payload_digest=$(/usr/bin/sha256sum "$record")
  printf '%s %s %s %s\n' "$digest" "${payload_digest%% *}" "$filename" "$record" >> /scratch/reference/payloads
done < /scratch/reference/rows
# The generator downloads each row with /usr/lib/apt/apt-helper, which replay-lib.sh
# binds to this same stand-in; the other commands are found on PATH.
for command in apt-get apt-cache dpkg dpkg-query sha256sum; do
  ln -s /src/scripts/testdata/apt-lock/replay-command.sh "/scratch/bin/$command"
done
export PATH="/scratch/bin:$PATH"

snapshot_sources() {
  local path
  for path in /etc/apt/sources.list /etc/apt/sources.list.d /etc/apt/targets; do
    if [[ -e $path || -L $path ]]; then
      # Atime changes when assertions read files; inode identity can change when
      # mv crosses the container's separate bounded tmpfs mounts.
      find -P "$path" -printf '%p %y %m %U %G %T@ %l\n'
      find -P "$path" -type f -exec /usr/bin/sha256sum '{}' +
    else
      printf 'absent %s\n' "$path"
    fi
  done | sort
}

snapshot_transients() {
  local path
  for path in /var/log/apt /var/log/dpkg.log /var/log/alternatives.log /var/cache/ldconfig/aux-cache; do
    if [[ -e $path || -L $path ]]; then
      # These entries are copied/restored, so inode identity is not promised.
      find -P "$path" -printf '%p %y %m %U %G %T@ %l\n'
      find -P "$path" -type f -exec /usr/bin/sha256sum '{}' +
    else
      printf 'absent %s\n' "$path"
    fi
  done | sort
}

prepare_sources() {
  local state=$1
  # These are only paths created by this driver in this container's tmpfs.
  rm -rf -- /etc/apt/sources.list /etc/apt/sources.list.d /etc/apt/targets \
    /var/log/apt /var/log/dpkg.log /var/log/alternatives.log /var/cache/ldconfig/aux-cache
  if [[ $state != absent ]]; then
    mkdir -p /etc/apt/targets/parts /var/log/apt /var/cache/ldconfig
    printf 'original source\n' > /etc/apt/targets/list
    printf 'original deb822 source\n' > /etc/apt/targets/parts/original.sources
    ln -s missing.sources /etc/apt/targets/parts/dangling.sources
    printf 'original history\n' > /var/log/apt/history.log
    printf 'original dpkg log\n' > /var/log/dpkg.log
    ln -s apt/history.log /var/log/alternatives.log
    printf 'original cache\n' > /var/cache/ldconfig/aux-cache
    chmod 0640 /etc/apt/targets/list /var/log/dpkg.log /var/cache/ldconfig/aux-cache
    chmod 0750 /etc/apt/targets/parts /var/log/apt
    case $state in
      populated)
        cp -a /etc/apt/targets/list /etc/apt/sources.list
        cp -a /etc/apt/targets/parts /etc/apt/sources.list.d
        ;;
      symlink-file)
        ln -s targets/list /etc/apt/sources.list
        cp -a /etc/apt/targets/parts /etc/apt/sources.list.d
        ;;
      symlink-directory)
        cp -a /etc/apt/targets/list /etc/apt/sources.list
        ln -s targets/parts /etc/apt/sources.list.d
        ;;
      dangling)
        ln -s targets/missing-list /etc/apt/sources.list
        ln -s targets/missing-directory /etc/apt/sources.list.d
        ;;
      *) exit 2 ;;
    esac
    find -P /etc/apt /var/log/apt -mindepth 1 -exec touch -h -t 202001020304.05 '{}' +
    touch -h -t 202001020304.05 /var/log/apt /var/log/dpkg.log /var/log/alternatives.log /var/cache/ldconfig/aux-cache
  fi
}

has_event() { grep -qx -- "$1" "$REPLAY_STATE/events" && echo true || echo false; }

# fill_debs DIRECTORY: the debs directory the installer reads, with the lock beside
# the surrogates as the debs-<stem> context holds it, changed as the control asks.
fill_debs() {
  local directory=$1 digest payload_digest filename record first=1
  mkdir "$directory"
  while read -r digest payload_digest filename record; do
    if [[ $REPLAY_CONTROL != offline_missing_deb_refused || $first -ne 1 ]]; then
      cp "$record" "$directory/$filename"
      if [[ $REPLAY_CONTROL == offline_changed_sha_refused && $first -eq 1 ]]; then
        printf 'changed\n' >> "$directory/$filename"
      fi
    fi
    first=0
  done < /scratch/reference/payloads
  if [[ $REPLAY_CONTROL == offline_extra_deb_refused ]]; then
    cp "$REPLAY_CAPTURE/install/deb-inventory.txt" "$directory/unrecorded_1_all.deb"
  fi
}

run_case() {
  local control=$1 sources=$2 status=0 output lock expected_error=''
  echo "case: $architecture $mode $control with $sources sources"
  export REPLAY_CONTROL=$control
  REPLAY_STATE=$(mktemp -d /scratch/case.XXXXXXXX)
  export REPLAY_STATE
  cp /scratch/reference/rows /scratch/reference/payloads /scratch/reference/expected-files "$REPLAY_STATE/"
  : > "$REPLAY_STATE/events"
  mkdir "$REPLAY_STATE/out"
  if [[ $mode == installer ]]; then fill_debs "$REPLAY_STATE/debs"; fi
  lock="$REPLAY_STATE/debs/listener-runtime.$architecture.lock"
  case $control in
    missing-lock) ;;
    wrong-architecture)
      cp "/src/scripts/testdata/apt-lock/listener-runtime.$other_architecture.lock" "$lock"
      ;;
    wrong-sha)
      awk '$1 == "ca-certificates" { $4=sprintf("%064d",0) } {print}' "$golden" > "$lock"
      ;;
    *) if [[ $mode == installer ]]; then cp "$golden" "$lock"; fi ;;
  esac
  prepare_sources "$sources"
  snapshot_sources > "$REPLAY_STATE/sources.before"
  snapshot_transients > "$REPLAY_STATE/transients.before"
  if [[ $mode == generator ]]; then
    sh /src/scripts/apt-lock.sh /src/scripts/testdata/apt-lock/listener-runtime.request "$architecture" \
      "$(apt_field /scratch/reference/metadata index_digest)" \
      "$(apt_field /scratch/reference/metadata platform_digest)" "$REPLAY_STATE/out" \
      > "$REPLAY_STATE/output" 2>&1 || status=$?
  elif [[ $control == no_debs_dir_exits_2 ]]; then
    sh /src/scripts/apt-install-locked.sh "$REPLAY_STATE/debs" listener-runtime > "$REPLAY_STATE/output" 2>&1 || status=$?
  else
    sh /src/scripts/apt-install-locked.sh "$REPLAY_STATE/debs" listener-runtime "$REPLAY_STATE/debs" > "$REPLAY_STATE/output" 2>&1 || status=$?
  fi
  output=$(cat "$REPLAY_STATE/output")
  snapshot_sources > "$REPLAY_STATE/sources.after"
  snapshot_transients > "$REPLAY_STATE/transients.after"
  if [[ $mode == generator ]]; then
    check 'restores source contents, absence, symlinks, modes, ownership and timestamps' "$(cmp -s "$REPLAY_STATE/sources.before" "$REPLAY_STATE/sources.after" && echo true || echo false)"
  else
    check 'leaves source contents, absence, symlinks, modes, ownership and timestamps alone' "$(cmp -s "$REPLAY_STATE/sources.before" "$REPLAY_STATE/sources.after" && echo true || echo false)"
    check 'restores pre-existing logs/cache or removes newly generated state' "$(cmp -s "$REPLAY_STATE/transients.before" "$REPLAY_STATE/transients.after" && echo true || echo false)"
  fi
  check 'accepts no unrecorded command or arguments' "$([[ ! -s $REPLAY_STATE/unexpected ]] && echo true || echo false)"
  if [[ $control == baseline ]]; then
    check 'succeeds' "$(is "$status" 0)"
    check 'reaches the install transaction' "$(has_event install)"
    check 'finishes every installed/requested-package check' "$(has_event installed-packages)"
    if [[ $mode == generator ]]; then
      check 'downloads each row from its URL' "$(is "$(grep -c '^fetch-' "$REPLAY_STATE/events")" "$(wc -l < "$REPLAY_STATE/rows")")"
      check 'publishes the byte-exact native lock' "$(cmp -s "$golden" "$REPLAY_STATE/out/listener-runtime.$architecture.lock" && echo true || echo false)"
    else
      {
        printf 'architecture\nchecksum\ninstall\n'
        awk '{print "after-" $1 "-" $3}' "$REPLAY_STATE/rows"
        printf 'requested-ca-certificates\nrequested-curl\ninstalled-packages\n'
      } > "$REPLAY_STATE/expected-events"
      check 'executes the complete recorded transaction in order, with no update or download' "$(cmp -s "$REPLAY_STATE/expected-events" "$REPLAY_STATE/events" && echo true || echo false)"
    fi
  else
    check 'fails' "$([[ $status -ne 0 ]] && echo true || echo false)"
    case $control in
      no-sha) expected_error='authenticated package record has no valid SHA256' ;;
      wrong-sha | offline_changed_sha_refused)
        expected_error='FAILED'
        check 'calls the strict checksum boundary' "$(has_event checksum)"
        check 'the real coreutils checker rejects the changed SHA' "$(contains "$(cat "$REPLAY_STATE/checksum.stdout" 2>/dev/null || true)" 'FAILED')"
        ;;
      extra-package | offline_extra_deb_refused | offline_missing_deb_refused) expected_error='extra or missing deb; refusing installation' ;;
      missing-lock) expected_error="missing lock for running architecture $architecture: $lock" ;;
      wrong-architecture) expected_error="names architecture $other_architecture, running architecture is $architecture" ;;
      no_debs_dir_exits_2)
        expected_error='usage: apt-install-locked.sh <lock directory> <stem> <debs directory>'
        check 'exits 2, a usage error' "$(is "$status" 2)"
        check 'runs no command' "$([[ ! -s $REPLAY_STATE/events ]] && echo true || echo false)"
        ;;
      wrong-installed-version)
        expected_error='ca-certificates: expected installed .* got installed .*+mismatch'
        check 'post-install version check follows the transaction' "$(has_event install)"
        check 'stops at the first mismatched installed version' "$(has_event after-ca-certificates-all)"
        check 'does not run later requested-package or complete inventory checks' "$(is "$(has_event installed-packages)" false)"
        check 'makes no command after the mismatched version' "$(is "$(awk 'END {print}' "$REPLAY_STATE/events")" after-ca-certificates-all)"
        ;;
      *) exit 2 ;;
    esac
    check 'reports the intended refusal' "$(contains "$output" "$expected_error")"
    if [[ $control != wrong-installed-version ]]; then
      check 'refuses before the install transaction' "$(is "$(has_event install)" false)"
    fi
    if [[ $mode == generator ]]; then
      check 'publishes no final lock on failure' "$([[ -z $(find "$REPLAY_STATE/out" -maxdepth 1 -name '*.lock' -print) ]] && echo true || echo false)"
      check 'records a failed generator status' "$(is "$(cat "$REPLAY_STATE/out/listener-runtime.$architecture.capture/generator.status")" "$status")"
    fi
  fi
  if [[ $status -ne 0 && $control == baseline || -s $REPLAY_STATE/unexpected ]]; then printf '%s\n' "$output"; fi
}

if [[ $mode == generator ]]; then
  run_case baseline populated
  run_case no-sha populated
  run_case extra-package populated
  run_case wrong-installed-version populated
else
  for control in baseline wrong-sha offline_changed_sha_refused offline_extra_deb_refused offline_missing_deb_refused \
    missing-lock wrong-architecture wrong-installed-version no_debs_dir_exits_2; do
    run_case "$control" populated
  done
  # The installer reads no source list: each source-entry shape, including absent
  # and dangling entries, must be left exactly as it was on both exits.
  for sources in symlink-file symlink-directory dangling absent; do
    run_case baseline "$sources"
    run_case wrong-sha "$sources"
  done
fi

# Each stand-in must refuse unknown requests rather than succeed by default.
for command in /scratch/bin/apt-get /scratch/bin/apt-cache /scratch/bin/dpkg /scratch/bin/dpkg-query /scratch/bin/sha256sum /usr/lib/apt/apt-helper; do
  echo "case: $architecture ${command##*/} refuses unrecorded arguments"
  status=0
  "$command" --unrecorded-replay-argument > "$REPLAY_STATE/unknown-output" 2>&1 || status=$?
  check 'exits 97' "$(is "$status" 97)"
  check 'names the unknown request' "$(contains "$(cat "$REPLAY_STATE/unknown-output")" 'unexpected replay command:')"
done
summary "APT $mode captured $architecture command replay (not native execution or image proof)"
