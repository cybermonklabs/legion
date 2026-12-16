#!/bin/sh
# apt-lock-check.sh <Dockerfile> <apt directory>
#
# Holds each apt lock of an image, <apt directory>/<stem>.amd64.lock, to what it was written from,
# so that a lock an edit left behind fails here by name, and no build installs the old set:
#   1. the lock starts `# apt-lock-v2`;
#   2. each request field the lock's header holds (`# <field>: <value>`, every header line but the
#      architecture, index_digest, platform_digest and pgdg_key_sha256 that scripts/apt-lock.sh
#      adds) equals that field of <stem>.request, whose comment and blank lines are no fields:
#      `<lock>: packages differs from <stem>.request`;
#   3. the lock's base is the FROM reference of each stage whose RUN binds the context debs-<stem>
#      (a --mount=…,from=debs-<stem>), followed through `FROM <stage> AS <name>` lines:
#      `<lock>: base <reference> is not the FROM of stage <stage>, <reference>`; and a lock that
#      no RUN binds fails, since no stage installs it;
#   4. a PGDG lock's pgdg_key_sha256 is the Dockerfile's `ARG PGDG_KEY_SHA256=<sha256>`.
# A request with no lock fails too. Each failure line ends with the remedy,
# `run packages/daemon/docker/relock.sh apt <stem>`, and goes to stderr; the exit is 1. With
# every lock held, it prints `apt locks: N locks, each held to its request and its stage's FROM`
# and exits 0. A directory with no lock fails (`read no lock`), since an empty enumeration checked
# nothing.
#
# It reads the Dockerfile as BuildKit does, as scripts/check-dockerfile-contexts.sh does: an
# instruction ends at a line without a trailing `\`, comment and blank lines inside a continued
# instruction are dropped, instructions and AS are read in any case, and a heredoc's body is
# skipped to the line that is its word alone.
set -eu
export LC_ALL=C

if [ "$#" -ne 2 ]; then
  echo 'usage: apt-lock-check.sh <Dockerfile> <apt directory>' >&2
  exit 2
fi
dockerfile=$1
dir=${2%/}
[ -r "$dockerfile" ] || { echo "apt-lock-check: cannot read $dockerfile" >&2; exit 2; }
[ -d "$dir" ] || { echo "apt-lock-check: $dir is no directory" >&2; exit 2; }

# The Dockerfile's facts, one a line: `debs <stem> <stage> <FROM reference>` for each RUN that
# binds debs-<stem>, and `pgdg <sha256>` for each `ARG PGDG_KEY_SHA256=<value>`.
facts=$(dockerfile=$dockerfile awk '
function split_words(s,    n, i, c, w, inword, q, len) {
  split("", word)
  n = 0; w = ""; inword = 0; q = ""; len = length(s)
  for (i = 1; i <= len; i++) {
    c = substr(s, i, 1)
    if (q == SQ) { w = w c; if (c == SQ) q = ""; continue }
    if (c == "\\") { w = w c substr(s, i + 1, 1); i++; inword = 1; continue }
    if (q == "\"") { w = w c; if (c == "\"") q = ""; continue }
    if (c == " " || c == "\t") {
      if (inword) { word[++n] = w; w = ""; inword = 0 }
      continue
    }
    if (c == SQ || c == "\"") q = c
    w = w c; inword = 1
  }
  if (inword) word[++n] = w
  return n
}
function unquote(s,    out, i, c, q, len) {
  out = ""; q = ""; len = length(s)
  for (i = 1; i <= len; i++) {
    c = substr(s, i, 1)
    if (q == SQ) { if (c == SQ) q = ""; else out = out c; continue }
    if (c == "\\") { i++; out = out substr(s, i, 1); continue }
    if (q == "\"") { if (c == "\"") q = ""; else out = out c; continue }
    if (c == SQ || c == "\"") { q = c; continue }
    out = out c
  }
  return out
}
function open_heredocs(n,    i, name, dash) {
  heredocs = 0
  at = 1
  for (i = 2; i <= n; i++) {
    if (word[i] !~ /^[0-9]*<</) continue
    name = word[i]
    sub(/^[0-9]*<</, "", name)
    dash = substr(name, 1, 1) == "-"
    if (dash) name = substr(name, 2)
    if (name == "" || name ~ /</) continue
    heredocs++
    chomp[heredocs] = dash
    terminator[heredocs] = unquote(name)
  }
}
function finish(    n, keyword, i, option, ref, name, field, fields, f, key) {
  n = split_words(text)
  keyword = toupper(word[1])
  if (keyword == "RUN" || keyword == "COPY" || keyword == "ADD") open_heredocs(n)
  if (keyword == "FROM") {
    i = 2
    while (i <= n && word[i] ~ /^--/) i++
    ref = unquote(word[i])
    if (tolower(ref) in base) ref = base[tolower(ref)]
    current = ""
    if (i + 2 <= n && tolower(word[i + 1]) == "as") {
      current = tolower(unquote(word[i + 2]))
      base[current] = ref
    }
  } else if (keyword == "RUN") {
    for (i = 2; i <= n && word[i] ~ /^--./; i++) {
      option = unquote(word[i])
      if (option !~ /^--mount=/) continue
      fields = split(substr(option, 9), field, ",")
      for (f = 1; f <= fields; f++) {
        key = field[f]
        sub(/=.*/, "", key)
        name = substr(field[f], length(key) + 2)
        if (tolower(key) == "from" && name ~ /^debs-/) print "debs", substr(name, 6), current, base[current]
      }
    }
  } else if (keyword == "ARG") {
    for (i = 2; i <= n; i++) {
      option = unquote(word[i])
      if (option ~ /^PGDG_KEY_SHA256=/) print "pgdg", substr(option, 17)
    }
  }
}
BEGIN { SQ = "\047" }
{ sub(/\r$/, "") }
heredocs {
  line = $0
  if (chomp[at]) sub(/^\t+/, "", line)
  if (line == terminator[at] && ++at > heredocs) heredocs = 0
  next
}
/^[ \t]*#/ || /^[ \t]*$/ { next }
{
  line = $0
  if (!open) {
    text = ""
    sub(/^[ \t]+/, "", line)
  }
  if (line ~ /\\[ \t]*$/) {
    sub(/\\[ \t]*$/, "", line)
    text = text line
    open = 1
    next
  }
  text = text line
  open = 0
  finish()
}
END { if (open) finish() }
' <"$dockerfile")

failures=0
fail() {
  printf '%s: %s: run packages/daemon/docker/relock.sh apt %s\n' "$1" "$2" "$3" >&2
  failures=$((failures + 1))
}

# The fields of a request, or of a lock's header with apt-lock.sh's own fields left out, one
# `<field>: <value>` a line in file order.
request_fields() { awk '!/^#/ && !/^[ \t]*$/' "$1"; }
lock_fields() {
  awk 'NR == 1 { next } $0 == "# packages" { exit } {
    sub(/^# /, "")
    key = $0; sub(/:.*/, "", key)
    if (key != "architecture" && key != "index_digest" && key != "platform_digest" && key != "pgdg_key_sha256") print
  }' "$1"
}
field_values() { awk -v key="$1" 'index($0, key ": ") == 1 { print substr($0, length(key) + 3) }'; }

pgdg_pins=$(printf '%s\n' "$facts" | awk '$1 == "pgdg" { print $2 }')
locks=0
for lock in "$dir"/*.amd64.lock; do
  [ -f "$lock" ] || continue
  locks=$((locks + 1))
  file=${lock##*/}
  stem=${file%.amd64.lock}
  request=$dir/$stem.request
  if [ "$(sed -n 1p "$lock")" != '# apt-lock-v2' ]; then
    fail "$lock" "the first line is not # apt-lock-v2" "$stem"
  fi
  if [ ! -f "$request" ]; then
    fail "$lock" "there is no $stem.request beside it" "$stem"
  else
    wanted=$(request_fields "$request")
    held=$(lock_fields "$lock")
    keys=$(printf '%s\n%s\n' "$wanted" "$held" | awk 'NF { key = $0; sub(/:.*/, "", key); if (!seen[key]++) print key }')
    for key in $keys; do
      if [ "$(printf '%s\n' "$wanted" | field_values "$key")" != "$(printf '%s\n' "$held" | field_values "$key")" ]; then
        fail "$lock" "$key differs from $stem.request" "$stem"
      fi
    done
  fi
  lock_base=$(lock_fields "$lock" | field_values base)
  stages=$(printf '%s\n' "$facts" | awk -v stem="$stem" '$1 == "debs" && $2 == stem { print $3, $4 }')
  if [ -z "$stages" ]; then
    fail "$lock" "no RUN binds debs-$stem, so no stage installs it" "$stem"
  else
    while read -r stage reference; do
      if [ "$reference" != "$lock_base" ]; then
        fail "$lock" "base $lock_base is not the FROM of stage $stage, ${reference:-none}" "$stem"
      fi
    done <<EOF
$stages
EOF
  fi
  pin=$(awk 'index($0, "# pgdg_key_sha256: ") == 1 { print substr($0, 20) } $0 == "# packages" { exit }' "$lock")
  if [ -n "$pin" ] && [ "$pin" != "$pgdg_pins" ]; then
    fail "$lock" "pgdg_key_sha256 $pin is not $dockerfile's ARG PGDG_KEY_SHA256 ${pgdg_pins:-(none)}" "$stem"
  fi
done
for request in "$dir"/*.request; do
  [ -f "$request" ] || continue
  file=${request##*/}
  stem=${file%.request}
  [ -f "$dir/$stem.amd64.lock" ] || fail "$request" "there is no $stem.amd64.lock beside it" "$stem"
done

if [ "$locks" -eq 0 ]; then
  echo "apt-lock-check: $dir: read no lock" >&2
  exit 1
fi
[ "$failures" -eq 0 ] || exit 1
echo "apt locks: $locks locks, each held to its request and its stage's FROM"
