#!/usr/bin/env bash
# A closed command boundary, not an APT implementation. Only recorded invocations
# are accepted. Archive bytes are bounded captured package-record text, not debs.
set -euo pipefail
export LC_ALL=C

unexpected() {
  printf 'unexpected replay command: %s' "${0##*/}" >&2
  printf ' <%s>' "$@" >&2
  printf '\n' >&2
  printf '%s\n' "${0##*/} $*" >> "$REPLAY_STATE/unexpected"
  exit 97
}

stdout_of() { awk 'NR > 1' "$1"; }

# The work directories differ from run to run: apt's private lists and archives, the
# checksum list, and the directory the .debs are fetched into or bound at.
normalize_command() {
  sed -E "s#Dir::State::lists=[^']*#Dir::State::lists=@WORK@/lists#g; s#Dir::Cache::archives=[^']*#Dir::Cache::archives=@WORK@/archives#g; s#'[^']*/debs.sha256'#'@WORK@/debs.sha256'#g; s#'[^']*/debs/#'@DEBS@/#g"
}

expect_command() {
  local fixture=$1 argument actual='# command:' expected
  shift
  [[ -f $fixture ]] || unexpected "$@"
  IFS= read -r expected < "$fixture"
  for argument do
    [[ $argument != *"'"* ]] || unexpected "$@"
    actual+=" '$argument'"
  done
  [[ $(normalize_command <<< "$actual") == "$(normalize_command <<< "$expected")" ]] || unexpected "$@"
}

event() { printf '%s\n' "$1" >> "$REPLAY_STATE/events"; }

replay() {
  local label=$1
  shift
  expect_command "$REPLAY_CAPTURE/$label.txt" "$@"
  event "$label"
  stdout_of "$REPLAY_CAPTURE/$label.txt"
}

command=${0##*/}
case $command in
  dpkg)
    replay architecture dpkg "$@"
    ;;
  apt-cache)
    [[ $# -eq 8 && $7 == show ]] || unexpected "$@"
    target=$8
    record=''
    while read -r name version arch _ _ _; do
      if [[ $target == "$name=$version" ]]; then
        record="package-$name-$arch"
        break
      fi
    done < "$REPLAY_STATE/rows"
    [[ -n $record ]] || unexpected "$@"
    expect_command "$REPLAY_CAPTURE/$record.txt" apt-cache "$@"
    event "$record"
    if [[ $REPLAY_CONTROL == no-sha && $record == package-ca-certificates-all ]]; then
      stdout_of "$REPLAY_CAPTURE/$record.txt" | sed '/^SHA256:/d'
    else
      stdout_of "$REPLAY_CAPTURE/$record.txt"
    fi
    ;;
  apt-helper)
    # The generator's download of one lock row into its debs directory.
    [[ $# -eq 4 && $1 == download-file && $4 == SHA256:* ]] || unexpected "$@"
    target=$3
    filename=${target##*/}
    record=''
    while read -r name _ arch _ file _; do
      if [[ $file == "$filename" ]]; then
        record="fetch-$name-$arch"
        break
      fi
    done < "$REPLAY_STATE/rows"
    [[ -n $record && -d ${target%/*} ]] || unexpected "$@"
    expect_command "$REPLAY_CAPTURE/$record.txt" /usr/lib/apt/apt-helper "$@"
    event "$record"
    payload=$(awk -v file="$filename" '$3 == file { print $4 }' "$REPLAY_STATE/payloads")
    [[ -n $payload ]] || unexpected "$@"
    cp "$payload" "$target"
    if [[ $REPLAY_CONTROL == extra-package && ! -e ${target%/*}/unrecorded_1_all.deb ]]; then
      cp "$REPLAY_CAPTURE/install/deb-inventory.txt" "${target%/*}/unrecorded_1_all.deb"
    fi
    stdout_of "$REPLAY_CAPTURE/$record.txt"
    ;;
  apt-get)
    [[ $# -ge 15 && $1 == -o && $2 == Dir::State::lists=*/lists && $3 == -o && $4 == Dir::Cache::archives=*/archives ]] || unexpected "$@"
    archives=${4#Dir::Cache::archives=}
    apt_work=${archives%/archives}
    [[ ${2#Dir::State::lists=} == "$apt_work/lists" && -d $archives ]] || unexpected "$@"
    # The operation and its first option follow the leading -o pairs.
    arguments=("$@")
    i=0
    while [[ $i -lt $# && ${arguments[i]} == -o ]]; do i=$((i + 2)); done
    case "${arguments[i]:-} ${arguments[i + 1]:-}" in
      'update --error-on=any')
        replay update apt-get "$@"
        ;;
      'install --print-uris')
        replay print-uris apt-get "$@"
        ;;
      'install --reinstall')
        expect_command "$REPLAY_CAPTURE/install/install.txt" apt-get "$@"
        event install
        # Simulate only the transient files that the real installer must restore.
        mkdir -p /var/log/apt /var/cache/ldconfig
        printf 'transaction log\n' > /var/log/apt/history.log
        printf 'transaction log\n' > /var/log/dpkg.log
        printf 'transaction log\n' > /var/log/alternatives.log
        printf 'generated cache\n' > /var/cache/ldconfig/aux-cache
        stdout_of "$REPLAY_CAPTURE/install/install.txt"
        ;;
      *) unexpected "$@" ;;
    esac
    ;;
  sha256sum)
    [[ $# -eq 3 && $1 == --check && $2 == --strict && $3 == */debs.sha256 && -f $3 ]] || unexpected "$@"
    expect_command "$REPLAY_CAPTURE/install/deb-check.txt" sha256sum "$@"
    event checksum
    debs=''
    : > "$REPLAY_STATE/submitted-files"
    : > "$REPLAY_STATE/payloads.sha256"
    while read -r digest path; do
      filename=${path##*/}
      [[ -n $debs ]] || debs=${path%/*}
      [[ $path == "$debs/$filename" && -f $path ]] || unexpected "$@"
      mapping=$(awk -v file="$filename" '$3 == file { print $1, $2 }' "$REPLAY_STATE/payloads")
      [[ -n $mapping ]] || unexpected "$@"
      read -r captured_digest payload_digest <<< "$mapping"
      # Translate only the independently captured package SHA into the hash of
      # its text surrogate. A changed lock SHA is NOT translated, and a changed
      # surrogate is checked as it now is. The real coreutils checker below must
      # then reject either; no canned failure is used.
      if [[ $digest == "$captured_digest" ]]; then digest=$payload_digest; fi
      printf '%s  %s\n' "$digest" "$path" >> "$REPLAY_STATE/payloads.sha256"
      printf '%s\n' "$filename" >> "$REPLAY_STATE/submitted-files"
    done < "$3"
    cmp "$REPLAY_STATE/expected-files" "$REPLAY_STATE/submitted-files" || unexpected "$@"
    /usr/bin/sha256sum --check --strict "$REPLAY_STATE/payloads.sha256" > "$REPLAY_STATE/checksum.stdout" 2>&1 || {
      cat "$REPLAY_STATE/checksum.stdout"
      exit 1
    }
    # Keep captured stdout, with only the disposable debs directory relocated.
    awk -v prefix="$debs/" 'NR > 1 { sub(/^.*\/debs\//, prefix); print }' "$REPLAY_CAPTURE/install/deb-check.txt"
    ;;
  dpkg-query)
    [[ -f $REPLAY_STATE/events ]] || unexpected "$@"
    grep -qx install "$REPLAY_STATE/events" || unexpected "$@"
    label=''
    # shellcheck disable=SC2016 # Match recorded dpkg-query formats literally.
    if [[ $# -eq 3 && $1 == -W && $2 == -f && $3 == '${Package} ${Version}\n' ]]; then
      label=installed-packages
    elif [[ $# -eq 4 && $1 == -W && $2 == -f ]]; then
      if [[ $3 == '${db:Status-Status}\n' ]]; then
        case $4 in ca-certificates|curl) label="requested-$4" ;; esac
      elif [[ $3 == '${db:Status-Status} ${Version} ${Architecture}\n' ]]; then
        while read -r name _ arch _ _ _; do
          target=$name
          if [[ $arch != all ]]; then target+=":$arch"; fi
          if [[ $4 == "$target" ]]; then label="after-$name-$arch"; break; fi
        done < "$REPLAY_STATE/rows"
      fi
    fi
    [[ -n $label ]] || unexpected "$@"
    expect_command "$REPLAY_CAPTURE/install/$label.txt" dpkg-query "$@"
    event "$label"
    if [[ $REPLAY_CONTROL == wrong-installed-version && $label == after-ca-certificates-all ]]; then
      stdout_of "$REPLAY_CAPTURE/install/$label.txt" | awk '{$2=$2 "+mismatch"; print}'
    else
      stdout_of "$REPLAY_CAPTURE/install/$label.txt"
    fi
    ;;
  *) unexpected "$@" ;;
esac
