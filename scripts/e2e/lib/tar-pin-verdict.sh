# shellcheck shell=bash

tar_pin_error() {
  local escaped=${1//%/%25}
  escaped=${escaped//$'\r'/%0D}
  escaped=${escaped//$'\n'/%0A}
  printf '%s\n::error title=tar pin::%s\n' "$1" "$escaped"
}

tar_pin_note() { printf 'tar pin: %s\n' "$1"; }

tar_pin_inputs() {
  printf '%s\n' indextargets.txt sources-tar.txt newest.txt newest-updates.txt statuses.txt \
    ubuntu-imports.txt ubuntu-kernel.txt ubuntu-enosys.txt debian-kernel.txt debian-enosys.txt
}

tar_pin_version_ok() {
  case $1 in [0-9]*-*) ;; *) return 1 ;; esac
  case $1 in *[!A-Za-z0-9.+~-]* | *-) return 1 ;; esac
}

tar_pin_parse() {
  local file=$1 line i problems=''
  local names=(TAR_VERSION TAR_ORIG_SHA256 TAR_DEBIAN_SHA256) counts=(0 0 0) values=('' '' '')
  if [ ! -r "$file" ]; then
    echo "$file: it cannot be read"
    return 1
  fi
  while IFS= read -r line || [ -n "$line" ]; do
    for i in 0 1 2; do
      if [[ $line == "ARG ${names[i]}="* ]]; then
        counts[i]=$((counts[i] + 1))
        values[i]=${line#"ARG ${names[i]}="}
      fi
    done
  done < "$file"
  for i in 0 1 2; do
    if [ "${counts[i]}" -ne 1 ]; then
      problems+="; it holds ${counts[i]} ARG ${names[i]}= lines, where a pin holds one"
    elif [ "$i" -eq 0 ] && ! tar_pin_version_ok "${values[i]}"; then
      problems+="; ARG TAR_VERSION is '${values[i]}', which is no <upstream>-<revision> version of [A-Za-z0-9.+~-] without an epoch"
    elif [ "$i" -gt 0 ] && ! [[ ${values[i]} =~ ^[0-9a-f]{64}$ ]]; then
      problems+="; ARG ${names[i]} is '${values[i]}', which is no SHA-256 of 64 lowercase hex characters"
    fi
  done
  if [ -n "$problems" ]; then
    echo "$file: ${problems#; }"
    return 1
  fi
  printf '%s %s %s\n' "${values[@]}"
}

tar_pin_lines() {
  printf 'ARG TAR_VERSION=%s\nARG TAR_ORIG_SHA256=%s\nARG TAR_DEBIAN_SHA256=%s\n' "$1" "$2" "$3"
}

tar_pin_index_file() {
  [ -r "$1" ] || return 1
  SUITE=$2 COMPONENT=$3 awk '
    /^#/ { next }
    NF == 3 && $1 == ENVIRON["SUITE"] && $2 == ENVIRON["COMPONENT"] { file = $3; found++ }
    END {
      if (found == 1) print file
      exit found == 1 ? 0 : 1
    }
  ' < "$1"
}

tar_pin_versions() {
  [ -r "$1" ] || return 0
  awk '
    function flush() {
      if (package == "tar" && version != "") print version
      package = ""; version = ""
    }
    /^#/ { next }
    /^[ \t]*$/ { flush(); next }
    $1 == "Package:" { package = $2 }
    $1 == "Version:" { version = $2 }
    END { flush() }
  ' < "$1"
}

tar_pin_sha256() {
  local sha
  [ -r "$1" ] || return 1
  sha=$(VERSION=$2 FILE=$3 awk '
    function flush() {
      if (package == "tar" && version == ENVIRON["VERSION"] && sha != "" && answer == "") answer = sha
      package = ""; version = ""; sha = ""; field = ""
    }
    /^#/ { next }
    /^[ \t]*$/ { flush(); next }
    /^[^ \t]/ { field = $1 }
    $1 == "Package:" { package = $2 }
    $1 == "Version:" { version = $2 }
    /^[ \t]/ && field == "Checksums-Sha256:" && NF == 3 && $3 == ENVIRON["FILE"] { sha = $1 }
    END {
      flush()
      if (answer != "") print answer
    }
  ' < "$1")
  [[ $sha =~ ^[0-9a-f]{64}$ ]] || return 1
  echo "$sha"
}

tar_pin_answer() {
  [ -r "$1" ] || return 1
  KEY=$2 awk '
    /^#/ { next }
    NF == 2 && $1 == ENVIRON["KEY"] { value = $2; found++ }
    END {
      if (found == 1) print value
      exit found == 1 ? 0 : 1
    }
  ' < "$1"
}

tar_pin_cases() {
  if [ ! -r "$1" ]; then
    echo "no output"
    return 0
  fi
  awk '
    index($0, "tar-check: ") != 1 { next }
    {
      if (label == "") label = $2
      if ($2 == label) {
        words = $3
        for (i = 4; i <= NF; i++) words = words " " $i
      } else {
        words = $0
      }
      cases = cases (cases == "" ? "" : ", ") words
    }
    END { print (cases == "" ? "no tar-check: line" : cases) }
  ' < "$1"
}

tar_pin_expected() {
  case $1 in
    pass) echo "create pass, extract pass, create-gzip pass, extract-gzip pass, create-nested pass, list-nested pass, tree-plain pass, tree-gzip pass, jail-rel pass, jail-abs pass, PASS" ;;
    escapes) echo "create pass, extract pass, create-gzip pass, extract-gzip pass, create-nested pass, list-nested pass, tree-plain pass, tree-gzip pass, jail-rel escaped, jail-abs escaped, FAIL" ;;
    no-fallback) echo "create pass, extract fail, create-gzip pass, extract-gzip fail, create-nested fail, list-nested fail, tree-plain fail, tree-gzip fail, jail-rel fail, jail-abs fail, FAIL" ;;
  esac
}

tar_pin_shape() {
  local cases shape status
  if [ "$2" = 3 ]; then
    echo void
    return 0
  fi
  cases=$(tar_pin_cases "$1")
  for shape in pass escapes no-fallback; do
    status=1
    [ "$shape" != pass ] || status=0
    if [ "$2" = "$status" ] && [ "$cases" = "$(tar_pin_expected "$shape")" ]; then
      echo "$shape"
      return 0
    fi
  done
  echo other
}

tar_pin_imports() {
  local cases
  cases=$(tar_pin_cases "$1")
  if [ "$2" = 0 ] && [ "$cases" = PASS ]; then
    echo pass
  elif [ "$2" = 1 ] && [ "$cases" = FAIL ]; then
    echo refused
  else
    echo other
  fi
}

tar_pin_status() { tar_pin_answer "$1/statuses.txt" "$2" || echo none; }

tar_pin_probe() {
  if [ ! -r "$1" ]; then
    echo "the run left no output"
    return 0
  fi
  awk '
    /^tar-check \([^)]*\): probe: / {
      sub(/^tar-check \([^)]*\): probe: /, "")
      print "the probe answered " $0
      found = 1
      exit
    }
    /^tar-check/ { last = $0 }
    END {
      if (!found) print (last == "" ? "the run printed no tar-check line" : "no probe answered, and the last line of the run is: " last)
    }
  ' < "$1"
}

tar_pin_run_shape() { tar_pin_shape "$1/$2.txt" "$(tar_pin_status "$1" "$2")"; }

tar_pin_run() {
  case $3 in
    pass) echo "$2 passes every case" ;;
    escapes) echo "$2 passes every case but jail-rel and jail-abs, which escape" ;;
    no-fallback) echo "$2 passes create and create-gzip and fails every other case" ;;
    void) echo "$2 exited 3, which tar-check.sh does when its probe does not answer as the run's path needs: $(tar_pin_probe "$1/$2.txt")" ;;
    *) echo "$2 exited $(tar_pin_status "$1" "$2") with: $(tar_pin_cases "$1/$2.txt")" ;;
  esac
}

tar_pin_voids() {
  local dir=$1 run voids=''
  shift
  for run in "$@"; do
    [ "$(tar_pin_run_shape "$dir" "$run")" != void ] || voids+="; $(tar_pin_run "$dir" "$run" void)"
  done
  echo "${voids#; }"
}

tar_pin_updates() {
  local newest against
  if newest=$(tar_pin_answer "$2/newest-updates.txt" newest) &&
    against=$(tar_pin_answer "$2/newest-updates.txt" against-pin); then
    case $against in
      newer) against="newer than the pin $1" ;;
      equal) against="the pin's version" ;;
      *) against="older than the pin $1" ;;
    esac
    tar_pin_note "resolute-updates main holds tar $newest, $against (a fact: only resolute-security moves the pin)"
  else
    tar_pin_note "no tar version was read from resolute-updates main (newest-updates.txt)"
  fi
}

tar_pin_pocket() {
  local version=$1 orig=$2 debian=$3 dir=$4 index versions newest against
  local orig_file debian_file orig_index debian_index missing='' differ=''
  local read_failed="the read of resolute-security main failed"
  tar_pin_updates "$version" "$dir"
  if ! index=$(tar_pin_index_file "$dir/indextargets.txt" resolute-security main); then
    tar_pin_error "$read_failed: apt-get indextargets names no resolute-security main Sources file, or more than one (indextargets.txt)"
    return 1
  fi
  versions=$(tar_pin_versions "$dir/sources-tar.txt")
  if [ -z "$versions" ]; then
    tar_pin_error "$read_failed: its Sources index $index holds no Package: tar stanza (sources-tar.txt)"
    return 1
  fi
  if ! newest=$(tar_pin_answer "$dir/newest.txt" newest) ||
    ! against=$(tar_pin_answer "$dir/newest.txt" against-pin) ||
    ! grep -qxF -e "$newest" <<< "$versions" ||
    ! [[ $against =~ ^(newer|equal|older)$ ]]; then
    tar_pin_error "$read_failed: newest.txt holds no answer of dpkg --compare-versions (\`newest <one of the stanzas' versions>\`, then \`against-pin newer\`, \`equal\` or \`older\`) for the stanzas' versions ${versions//$'\n'/ }"
    return 1
  fi
  if [ "$against" = older ]; then
    tar_pin_error "resolute-security main does not hold the pinned tar $version: its newest tar is $newest, older than the pin; pin a version that pocket publishes"
    return 1
  fi
  orig_file="tar_${newest%-*}.orig.tar.xz"
  debian_file="tar_${newest}.debian.tar.xz"
  orig_index=$(tar_pin_sha256 "$dir/sources-tar.txt" "$newest" "$orig_file") || missing+=" and $orig_file"
  debian_index=$(tar_pin_sha256 "$dir/sources-tar.txt" "$newest" "$debian_file") || missing+=" and $debian_file"
  if [ -n "$missing" ]; then
    tar_pin_error "$read_failed: the stanza of tar $newest holds no SHA-256 line for ${missing# and } (sources-tar.txt)"
    return 1
  fi
  if [ "$against" = newer ]; then
    if ! tar_pin_version_ok "$newest"; then
      tar_pin_error "resolute-security main holds tar $newest, newer than the pin $version, and the tar stage takes no version of that form (<upstream>-<revision> of [A-Za-z0-9.+~-] without an epoch): read its stanza (sources-tar.txt)"
      return 1
    fi
    tar_pin_error "resolute-security main holds tar $newest, newer than the pin $version. Move the pin to it: paste these three lines over the ARG TAR_ lines of packages/daemon/docker/worker.Dockerfile, and set its ARG UBUNTU_SNAPSHOT to the UTC time of that commit in the form YYYYMMDDTHHMMSSZ, in one commit:
$(tar_pin_lines "$newest" "$orig_index" "$debian_index")"
    return 1
  fi
  [ "$orig" = "$orig_index" ] || differ+="; $orig_file is $orig in the pin and $orig_index in the index"
  [ "$debian" = "$debian_index" ] || differ+="; $debian_file is $debian in the pin and $debian_index in the index"
  if [ -n "$differ" ]; then
    tar_pin_error "the pin's SHA-256s differ from the resolute-security main stanza of tar $newest: ${differ#; }; read both before moving either"
    return 1
  fi
  tar_pin_note "the pin, tar $version, is the newest tar of resolute-security main ($index), whose stanza gives the pin's two SHA-256s: $orig for $orig_file and $debian for $debian_file"
}

tar_pin_debian() {
  local dir=$1 kernel enosys voids
  voids=$(tar_pin_voids "$dir" debian-kernel debian-enosys)
  if [ -n "$voids" ]; then
    tar_pin_error "Debian's control proves nothing: $voids"
    return 1
  fi
  kernel=$(tar_pin_run_shape "$dir" debian-kernel)
  enosys=$(tar_pin_run_shape "$dir" debian-enosys)
  case "$kernel $enosys" in
    "escapes escapes")
      tar_pin_note "Debian's control holds: debian-kernel and debian-enosys pass every case but jail-rel and jail-abs, which escape, so Debian 13's stock tar still needs the custom tar"
      return 0
      ;;
    "pass pass")
      tar_pin_error "Debian 13's stock tar passes every case with openat2 answering (debian-kernel) and under openat2-enosys (debian-enosys), both jail cases refused: the custom tar can go for the Debian images"
      return 1
      ;;
  esac
  tar_pin_error "Debian's control changed: $(tar_pin_run "$dir" debian-kernel "$kernel"), and $(tar_pin_run "$dir" debian-enosys "$enosys"), where each should pass every case but jail-rel and jail-abs, which escape; read debian-kernel.txt and debian-enosys.txt in the evidence directory"
  return 1
}

tar_pin_ubuntu() {
  local dir=$1 imports kernel enosys voids said
  voids=$(tar_pin_voids "$dir" ubuntu-kernel ubuntu-enosys)
  if [ -n "$voids" ]; then
    tar_pin_error "Ubuntu's control proves nothing: $voids"
    return 1
  fi
  imports=$(tar_pin_imports "$dir/ubuntu-imports.txt" "$(tar_pin_status "$dir" ubuntu-imports)")
  kernel=$(tar_pin_run_shape "$dir" ubuntu-kernel)
  enosys=$(tar_pin_run_shape "$dir" ubuntu-enosys)
  case "$imports $kernel $enosys" in
    "refused pass no-fallback")
      tar_pin_note "Ubuntu's control holds: --imports refuses Ubuntu's tar, ubuntu-kernel passes every case, and ubuntu-enosys passes create and create-gzip and fails every other case, so Ubuntu 26.04's stock tar still needs the custom tar"
      return 0
      ;;
    "pass pass pass")
      tar_pin_error "Ubuntu 26.04's stock tar passes every case with openat2 answering (ubuntu-kernel) and under openat2-enosys (ubuntu-enosys), and --imports passes it: the custom tar can go for the Ubuntu images"
      return 1
      ;;
  esac
  case $imports in
    pass) said="--imports passes Ubuntu's tar" ;;
    refused) said="--imports refuses Ubuntu's tar" ;;
    *) said="ubuntu-imports exited $(tar_pin_status "$dir" ubuntu-imports) with: $(tar_pin_cases "$dir/ubuntu-imports.txt")" ;;
  esac
  tar_pin_error "Ubuntu's control changed: $said, $(tar_pin_run "$dir" ubuntu-kernel "$kernel"), and $(tar_pin_run "$dir" ubuntu-enosys "$enosys"), where --imports should refuse it, ubuntu-kernel pass every case, and ubuntu-enosys pass create and create-gzip and fail every other case; read ubuntu-imports.txt, ubuntu-kernel.txt and ubuntu-enosys.txt in the evidence directory"
  return 1
}

tar_pin_verdict() {
  local pin version orig debian failed=0
  if ! pin=$(tar_pin_parse "$1"); then
    tar_pin_error "the pin cannot be read: $pin"
    return 1
  fi
  read -r version orig debian <<< "$pin"
  tar_pin_pocket "$version" "$orig" "$debian" "$2" || failed=1
  tar_pin_debian "$2" || failed=1
  tar_pin_ubuntu "$2" || failed=1
  return "$failed"
}
