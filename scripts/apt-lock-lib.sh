#!/bin/sh
# Shared, non-executing parsers for apt-lock.sh and apt-install-locked.sh.
#
# Requests are a flat, deliberately non-YAML format: one `key: value` per line,
# no quoting, expansion, indentation or continuations. Blank lines and # comments
# are allowed. Required scalars: base (image@index digest), suite, snapshot
# (YYYYMMDDTHHMMSSZ), architectures and packages (space-separated names).
# Optional scalars: after (ordered earlier stems), pgdg_suite and pgdg_key
# (`https://www.postgresql.org/media/keys/ACCC4CF8.asc <Dockerfile path>`).
# `files: <repository path> <absolute image path>` may repeat, once per destination.
# PGDG archives have no timestamp; snapshot applies only to Debian and security.
#
# A lock starts with `# apt-lock-v2`, followed by the request fields prefixed
# with `# `, and architecture, index_digest and platform_digest provenance fields.
# PGDG locks also hold pgdg_key_sha256, read from the request's Dockerfile.
# After `# packages`, rows are sorted in the C locale, with six space-separated
# fields: name version architecture sha256 filename url. url is the https URI the
# .deb is downloaded from: the URI apt-get --print-uris printed, with
# http://snapshot.debian.org/ written as https://snapshot.debian.org/, so a
# repository rule (bazel/oci/inputs.bzl apt_lock_debs) fetches each row by its
# sha256 and the image build installs those files with no network. An empty
# download closure is valid when the pinned base or earlier transactions already
# supply the request. Versions retain Debian epochs. No parser evaluates input as
# shell code.

apt_die() { printf 'apt lock: %s\n' "$*" >&2; exit 1; }

# apt_metadata request|lock FILE emits validated, canonical key/value lines.
# It reports duplicate and unknown fields instead of retaining a last value.
apt_metadata() {
  APT_PARSE_MODE=$1 APT_PARSE_FILE=$2 awk '
    function bad(message) {
      print ENVIRON["APT_PARSE_FILE"] ":" NR ": " message > "/dev/stderr"
      failed = 1
    }
    function digest(s) { return s ~ /^sha256:[0-9a-f]+$/ && length(s) == 71 }
    function hex(s) { return s ~ /^[0-9a-f]+$/ && length(s) == 64 }
    function path(s) {
      return s ~ /^[A-Za-z0-9_.\/-]+$/ && s !~ /(^|\/)\.\.?(\/|$)/ && s !~ /\/\//
    }
    function words(value, kind,    n,a,i,k) {
      n = split(value,a," ")
      for (i=1; i<=n; i++) {
        k = kind SUBSEP a[i]
        if (k in word_seen) bad("duplicate " kind " " a[i])
        word_seen[k] = 1
        if (kind == "architecture" && a[i] != "amd64" && a[i] != "arm64") bad("unsupported architecture " a[i])
        if (kind == "package" && a[i] !~ /^[a-z0-9][a-z0-9+.-]*$/) bad("invalid package " a[i])
        if (kind == "after" && a[i] !~ /^[a-z0-9][a-z0-9-]*$/) bad("invalid earlier stem " a[i])
      }
    }
    BEGIN {
      mode = ENVIRON["APT_PARSE_MODE"]
      required = "base suite snapshot architectures packages"
      allowed = " " required " after files pgdg_suite pgdg_key "
      if (mode == "lock") allowed = allowed "architecture index_digest platform_digest pgdg_key_sha256 "
    }
    {
      text = $0
      if (mode == "lock") {
        if (NR == 1) {
          if (text != "# apt-lock-v2") bad("expected # apt-lock-v2")
          next
        }
        if (text == "# packages") { boundary++; body = 1; next }
        if (body) {
          if (text ~ /^#/) bad("header after package rows")
          next
        }
        if (text !~ /^# /) { bad("expected a lock header field"); next }
        text = substr(text,3)
      } else if (text ~ /^#/ || text ~ /^[ \t]*$/) next
      if (text !~ /^[a-z_][a-z0-9_]*: [^ \t]/ || text ~ /[\r\t]/ || text ~ / $/) {
        bad("expected key: value without tabs or trailing spaces"); next
      }
      key = text; sub(/:.*/,"",key)
      value = substr(text,length(key)+3)
      if (index(allowed," " key " ") == 0) { bad("unknown field " key); next }
      if (key != "files" && count[key]++) { bad("duplicate field " key); next }
      values[key] = value
      if (key == "base") {
        n = split(value,a,"@")
        if (n != 2 || a[1] !~ /^[a-z0-9][a-z0-9.\/:_-]*$/ || !digest(a[2])) bad("base must name image@sha256:<64 lowercase hex>")
      } else if (key == "suite") {
        if (value !~ /^[a-z][a-z0-9-]*$/) bad("invalid Debian suite")
      } else if (key == "snapshot") {
        if (value !~ /^[0-9]+T[0-9]+Z$/ || length(value) != 16 || substr(value,9,1) != "T" || substr(value,16,1) != "Z") bad("snapshot must be YYYYMMDDTHHMMSSZ")
      } else if (key == "architectures") words(value,"architecture")
      else if (key == "packages") words(value,"package")
      else if (key == "after") words(value,"after")
      else if (key == "files") {
        n = split(value,a," ")
        if (n != 2 || !path(a[1]) || substr(a[1],1,1) == "/" || !path(a[2]) || substr(a[2],1,1) != "/") bad("files needs a repository path and an absolute image path")
        if (a[2] in destinations) bad("duplicate files destination " a[2])
        destinations[a[2]] = 1
      } else if (key == "pgdg_key") {
        n = split(value,a," ")
        if (n != 2 || a[1] != "https://www.postgresql.org/media/keys/ACCC4CF8.asc" || !path(a[2]) || substr(a[2],1,1) == "/") bad("pgdg_key needs the PostgreSQL key URL and its pin Dockerfile")
      } else if (key == "architecture") {
        if (value != "amd64" && value != "arm64") bad("unsupported actual architecture")
      } else if (key == "index_digest" || key == "platform_digest") {
        if (!digest(value)) bad("invalid " key)
      } else if (key == "pgdg_key_sha256" && !hex(value)) bad("invalid PGDG key SHA256")
      lines[++total] = key ": " value
    }
    END {
      n = split(required,a," ")
      for (i=1; i<=n; i++) if (!(a[i] in values)) bad("missing required field " a[i])
      if (("pgdg_suite" in values) != ("pgdg_key" in values)) bad("pgdg_suite and pgdg_key must appear together")
      if (("pgdg_suite" in values) && values["pgdg_suite"] != values["suite"] "-pgdg-archive") bad("PGDG suite must be <Debian suite>-pgdg-archive, not a timestamp")
      if (mode == "lock") {
        if (NR == 0) bad("empty lock")
        if (boundary != 1) bad("expected one # packages boundary")
        n = split("architecture index_digest platform_digest",a," ")
        for (i=1; i<=n; i++) if (!(a[i] in values)) bad("missing provenance field " a[i])
        if (index(" " values["architectures"] " "," " values["architecture"] " ") == 0) bad("actual architecture is not requested")
        if (values["base"] !~ ("@" values["index_digest"] "$")) bad("index digest disagrees with base")
        if (("pgdg_suite" in values) != ("pgdg_key_sha256" in values)) bad("PGDG lock needs exactly one pgdg_key_sha256")
      }
      if (failed) exit 1
      for (i=1; i<=total; i++) print lines[i]
    }
  ' < "$2"
}

apt_field() {
  APT_FIELD=$2 awk '
    index($0,ENVIRON["APT_FIELD"] ": ") == 1 { print substr($0,length(ENVIRON["APT_FIELD"])+3) }
  ' < "$1"
}

apt_digest_ok() {
  printf '%s\n' "$1" | awk '/^sha256:[0-9a-f]+$/ && length($0) == 71 { ok=1 } END { exit !ok }'
}

apt_stem_ok() {
  case $1 in ''|*[!a-z0-9-]*|-*) return 1 ;; esac
}

# Validate the lock body independently of I/O, so captured real output can drive tests.
apt_lock_rows() {
  APT_ROWS_FILE=$1 APT_ROWS_ARCH=$2 awk '
    function bad(message) {
      print ENVIRON["APT_ROWS_FILE"] ":" NR ": " message > "/dev/stderr"; failed=1
    }
    /^# packages$/ { body=1; next }
    !body { next }
    {
      if (NF != 6 || $0 != $1 " " $2 " " $3 " " $4 " " $5 " " $6) { bad("expected six single-space-separated package fields"); next }
      if ($1 !~ /^[a-z0-9][a-z0-9+.-]*$/) bad("invalid package name")
      if ($2 !~ /^([0-9]+:)?[0-9][A-Za-z0-9.+:~-]*$/) bad("invalid Debian version")
      if ($3 != ENVIRON["APT_ROWS_ARCH"] && $3 != "all") bad("package architecture disagrees with lock")
      if ($4 !~ /^[0-9a-f]+$/ || length($4) != 64) bad("invalid package SHA256")
      if ($5 !~ /^[A-Za-z0-9][A-Za-z0-9+.%:~_-]*\.deb$/) bad("invalid package filename")
      if ($6 !~ /^https:\/\/[A-Za-z0-9.-]+\/[A-Za-z0-9._~%+:\/-]+\.deb$/) bad("package URL is not an https URL of a .deb")
      if (names[$1 ":" $3]++) bad("duplicate package " $1 ":" $3)
      if (files[$5]++) bad("duplicate filename " $5)
      if (previous != "" && $0 <= previous) bad("package rows are not sorted uniquely in the C locale")
      previous=$0
      print
    }
    END { if (failed) exit 1 }
  ' < "$1"
}

# APT prints its cache filename with the full version, including an escaped epoch.
# The subsequent authenticated apt-cache record must confirm all three fields.
# The print-uris checksum is optional; package identity uses the authenticated SHA256.
# Each row keeps the URI apt printed, unchanged, as its fifth field.
apt_uri_rows() {
  APT_URIS_FILE=$1 awk '
    function bad(message) { print ENVIRON["APT_URIS_FILE"] ":" NR ": " message > "/dev/stderr"; failed=1 }
    BEGIN { quote=sprintf("%c",39) }
    /^#/ { next }
    substr($0,1,1) == quote {
      if ((NF != 3 && NF != 4) || substr($1,length($1),1) != quote || $3 !~ /^[0-9]+$/) { bad("malformed print-uris row"); next }
      uri=substr($1,2,length($1)-2)
      if (uri !~ /^https?:\/\//) { bad("unexpected package URI"); next }
      file=$2
      if (file !~ /^[A-Za-z0-9][A-Za-z0-9+.%:~_-]*\.deb$/) { bad("invalid cache filename"); next }
      n=split(file,a,"_")
      if (n != 3) { bad("package filename needs name_version_arch.deb"); next }
      version=a[2]
      gsub(/%3[aA]/,":",version); gsub(/%2[bB]/,"+",version); gsub(/%7[eE]/,"~",version)
      arch=a[3]; sub(/\.deb$/,"",arch)
      if (seen[file]++) { bad("duplicate download filename " file); next }
      print a[1],version,arch,file,uri
    }
    END { if (failed) exit 1 }
  ' < "$1"
}

# apt_package_sha256 FILE NAME VERSION ARCH reads Debian control stanzas, not the
# print-uris checksum (which may be MD5). Installed status records are not indexes.
apt_package_sha256() {
  APT_PACKAGE=$2 APT_VERSION=$3 APT_ARCH=$4 APT_RECORD_FILE=$1 awk '
    function bad(message) { print ENVIRON["APT_RECORD_FILE"] ": " message > "/dev/stderr"; failed=1 }
    function flush() {
      if (v["Package"] == ENVIRON["APT_PACKAGE"] && v["Version"] == ENVIRON["APT_VERSION"] && v["Architecture"] == ENVIRON["APT_ARCH"] && !("Status" in v)) {
        matched++
        if (v["SHA256"] !~ /^[0-9a-f]+$/ || length(v["SHA256"]) != 64) bad("authenticated package record has no valid SHA256")
        if (v["Filename"] !~ /\.deb$/) bad("authenticated package record has no Filename")
        if (answer != "" && (answer != v["SHA256"] || filename != v["Filename"])) bad("conflicting records for the exact package version")
        answer=v["SHA256"]; filename=v["Filename"]
      }
      for (key in v) delete v[key]
      for (key in count) delete count[key]
    }
    /^#/ { next }
    /^[ \t]*$/ { flush(); next }
    /^[^ \t]/ {
      colon=index($0,":")
      if (!colon) { bad("malformed control field"); next }
      field=substr($0,1,colon-1)
      value=substr($0,colon+1); sub(/^ /,"",value)
      if (field ~ /^(Package|Version|Architecture|SHA256|Filename|Status)$/) {
        if (count[field]++) bad("duplicate control field " field)
        v[field]=value
      }
    }
    END {
      flush()
      if (!matched) bad("no authenticated record for " ENVIRON["APT_PACKAGE"] "=" ENVIRON["APT_VERSION"] " (" ENVIRON["APT_ARCH"] ")")
      if (failed) exit 1
      print answer
    }
  ' < "$1"
}

# One pin with a value; bare ARG declarations in later stages do not count.
apt_pgdg_pin() {
  APT_PIN_FILE=$1 awk '
    /^ARG PGDG_KEY_SHA256=/ { count++; value=substr($0,length("ARG PGDG_KEY_SHA256=")+1) }
    END {
      if (count != 1 || value !~ /^[0-9a-f]+$/ || length(value) != 64) {
        print ENVIRON["APT_PIN_FILE"] ": expected one ARG PGDG_KEY_SHA256=<64 lowercase hex>" > "/dev/stderr"; exit 1
      }
      print value
    }
  ' < "$1"
}

# Logs retain raw stdout/stderr, the exit status, and a fixture with its command
# on the first line. No pipeline substitutes tee/cat status for the real command.
apt_capture() (
  directory=$1; label=$2; shift 2
  mkdir -p "$directory" || return
  {
    printf '# command:'
    for argument do
      escaped=$(printf '%s' "$argument" | sed "s/'/'\\\\''/g")
      printf " '%s'" "$escaped"
    done
    printf '\n'
  } > "$directory/$label.command" || return
  status=0
  "$@" > "$directory/$label.stdout" 2> "$directory/$label.stderr" || status=$?
  cat "$directory/$label.command" "$directory/$label.stdout" > "$directory/$label.txt" || return
  printf '%s\n' "$status" > "$directory/$label.status" || return
  cat "$directory/$label.stdout" || return
  cat "$directory/$label.stderr" >&2 || return
  return "$status"
)

apt_run() {
  if [ -n "${APT_LOCK_CAPTURE_DIR:-}" ]; then
    apt_capture "$APT_LOCK_CAPTURE_DIR" "$@"
  else
    shift
    "$@"
  fi
}

# apt_get LABEL WORK COMMAND... keeps the authenticated, isolated apt options
# identical between resolution, downloading and installation.
apt_get() (
  label=$1; work=$2; shift 2
  apt_run "$label" apt-get \
    -o "Dir::State::lists=$work/lists" \
    -o "Dir::Cache::archives=$work/archives" \
    -o Dir::Cache::pkgcache= -o Dir::Cache::srcpkgcache= \
    -o APT::Get::AllowUnauthenticated=false \
    -o Acquire::AllowInsecureRepositories=false \
    -o Acquire::AllowDowngradeToInsecureRepositories=false "$@"
)

# Move whole source entries, including symlinks, permissions and timestamps.
# The caller arms its exit trap before calling this, and always restores them.
apt_save_sources() {
  mkdir "$1/sources" || return
  if [ -e /etc/apt/sources.list ] || [ -L /etc/apt/sources.list ]; then
    mv /etc/apt/sources.list "$1/sources/sources.list" || return
  fi
  : > "$1/sources/sources.list.replaced" || return
  if [ -e /etc/apt/sources.list.d ] || [ -L /etc/apt/sources.list.d ]; then
    mv /etc/apt/sources.list.d "$1/sources/sources.list.d" || return
  fi
  : > "$1/sources/sources.list.d.replaced" || return
  mkdir /etc/apt/sources.list.d
}

apt_restore_sources() (
  [ -d "$1/sources" ] || return 0
  for entry in sources.list sources.list.d; do
    saved=$1/sources/$entry
    if [ -f "$saved.replaced" ] || [ -e "$saved" ] || [ -L "$saved" ]; then
      rm -rf "/etc/apt/$entry" || return
      # Remove the marker before moving the original back: a retry after a
      # later restore failure must not remove an already-restored original.
      rm -f "$saved.replaced" || return
      if [ -e "$saved" ] || [ -L "$saved" ]; then
        mv "$saved" "/etc/apt/$entry" || return
      fi
    fi
  done
)

# apt_sources SUITE SNAPSHOT PGDG_SUITE KEY_FILE writes only into the fresh dir.
# HTTP bootstraps slim images without CA certificates; signed Release/Packages
# and package hashes remain mandatory. PGDG uses HTTPS and its verified key.
apt_sources() {
  {
    printf 'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/%s/ %s main\n' "$2" "$1"
    printf 'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/%s/ %s-updates main\n' "$2" "$1"
    printf 'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/%s/ %s-security main\n' "$2" "$1"
    if [ -n "$3" ]; then
      printf 'deb [signed-by=%s] https://apt-archive.postgresql.org/pub/repos/apt %s main\n' "$4" "$3"
    fi
  } > /etc/apt/sources.list.d/locked.list
}
