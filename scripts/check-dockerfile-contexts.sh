#!/bin/sh
# Holds a Dockerfile to the named build contexts it is built from, offline. Every download of the
# worker image is a Bazel repository rule that checks the bytes' sha256, and buildx gets each one as
# a named build context, from the two tables of packages/daemon/docker/contexts.bzl. A RUN that can
# reach the network, or a name the build resolves outside those tables, makes the image depend on
# what a server answers that day, and its bytes are then no function of its declared inputs.
#
#   scripts/check-dockerfile-contexts.sh <Dockerfile> <contexts.json>
#
# <contexts.json> is {"bases": {"<FROM reference>": "<label>"}, "contexts": {"<name>": "<label>"}},
# the two tables as Bazel's json.encode writes them, on one line. This gate fails on:
#   1. a RUN whose own options, the --flag words before its command, lack --network=none;
#   2. a COPY --from= or a mount's from= that names neither an earlier stage nor a table key, or that
#      names a base, which only a FROM reads;
#   3. a FROM whose reference is neither an earlier stage, scratch nor a base, or is a context: a
#      context is a directory, not an image;
#   4. a COPY --from= a context without --chmod: Bazel makes every file of a context 0555, and the
#      COPY would keep that mode;
#   5. a base no FROM names, a context no COPY --from= or mount reads, and a label that is not a
#      context repository's, @worker_<kind>_<name>//:context;
#   6. a Dockerfile with no RUN, since a gate that read none checked nothing; and a heredoc that no
#      line closes, since it would hide every instruction after it.
# Each failure is one line, `<file>:<line>: <reason>`, and every one is printed. A failure about an
# instruction names its first line, one about the table names the table's one line, and one about
# the whole Dockerfile names its line 0. On a pass, it prints one line that counts what it read.
#
# It reads the Dockerfile as BuildKit does: an instruction ends at a line without a trailing `\`,
# comment and blank lines inside a continued instruction are dropped, instructions and AS are read in
# any case, and the body of each heredoc of a RUN, COPY or ADD (<<WORD, <<'WORD', <<"WORD",
# <<-WORD, more than one to an instruction) is skipped to the line that is its word alone, so no body
# line is read as an instruction.
#
# POSIX sh, awk and jq. Exit 0 on a pass, 1 on a failure, 2 on a usage error.
set -eu

usage='usage: scripts/check-dockerfile-contexts.sh <Dockerfile> <contexts.json>'
if [ "$#" -ne 2 ]; then
  echo "$usage" >&2
  exit 2
fi
dockerfile=$1
table=$2
for file in "$dockerfile" "$table"; do
  if [ ! -f "$file" ] || [ ! -r "$file" ]; then
    echo "check-dockerfile-contexts: $file is not a file this gate can read" >&2
    echo "$usage" >&2
    exit 2
  fi
done

# One row a name, `base|context <tab> <name> <tab> <label>`. @tsv writes a tab or a line feed of a
# name as an escape, so each row stays one line.
if ! entries=$(jq -r '
  if type == "object" and (keys == ["bases", "contexts"])
    and (.bases | type) == "object" and (.contexts | type) == "object"
    and ([.bases[], .contexts[]] | all(type == "string"))
  then
    (.bases | to_entries[] | ["base", .key, .value] | @tsv),
    (.contexts | to_entries[] | ["context", .key, .value] | @tsv)
  else error("not a contexts table") end' "$table" 2>/dev/null); then
  echo "$table:1: not a contexts table: {\"bases\": {\"<FROM reference>\": \"<label>\"}, \"contexts\": {\"<name>\": \"<label>\"}}" >&2
  exit 1
fi

# The names go in through the environment, not -v, which would read a backslash as an escape; the
# Dockerfile goes in on stdin, since awk would read an operand with `=` in it as an assignment.
status=0
report=$(dockerfile=$dockerfile table=$table entries=$entries awk '
# The words of s as BuildKit splits an instruction before it drops quotes: whitespace outside quotes
# ends a word, and each quote and backslash stays in its word. Into the array word; returns how many.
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

# A word with its quotes and escapes removed, as the shell reads it.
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

function fail(file, line, reason) {
  print file ":" line ": " reason
  failed = 1
}

# A name a COPY --from= or a mount from= reads. copy is "chmod" for a COPY with --chmod, "copy" for
# one without, and "" for a mount, which places no file of its own.
function read_name(name, copy) {
  if (tolower(name) in stage) return
  if (name in context_label) {
    context_read[name] = 1
    if (copy == "copy") fail(dockerfile, start, "COPY --from=" name " without --chmod")
  } else if (name in base_label) {
    fail(dockerfile, start, name " is a base, read only by FROM")
  } else {
    fail(dockerfile, start, name " is neither a stage nor a context")
  }
}

# The from= of a mount, of any type: its value is comma-separated key=value fields, the key in any
# case.
function read_mount(value,    field, n, i, key) {
  n = split(value, field, ",")
  for (i = 1; i <= n; i++) {
    key = field[i]
    sub(/=.*/, "", key)
    if (tolower(key) == "from") read_name(substr(field[i], length(key) + 2), "")
  }
}

# The heredocs a RUN, COPY or ADD opens: each word <<WORD, <<-WORD, with the word quoted or not, as
# BuildKit matches ^[0-9]*<<-?[^<]+$. Their bodies follow the instruction in order.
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
  heredoc_line = start
}

# One whole instruction, text, which starts on line start.
function finish(    n, keyword, i, option, ref, from, chmod, none) {
  n = split_words(text)
  keyword = toupper(word[1])
  if (keyword == "RUN" || keyword == "COPY" || keyword == "ADD") open_heredocs(n)
  if (keyword == "FROM") {
    i = 2
    while (i <= n && word[i] ~ /^--/) i++
    ref = unquote(word[i])
    # A stage counts from the line after its FROM, as BuildKit names it to later instructions only.
    if (!(tolower(ref) in stage) && tolower(ref) != "scratch") {
      if (ref in base_label) base_read[ref] = 1
      else if (ref in context_label) fail(dockerfile, start, ref " is a context, not an image")
      else fail(dockerfile, start, "FROM " ref " has no base")
    }
    if (i + 2 <= n && tolower(word[i + 1]) == "as") stage[tolower(unquote(word[i + 2]))] = 1
  } else if (keyword == "RUN") {
    runs++
    none = 0
    # The options are the leading --flag words: a --network=none inside the command is no option.
    for (i = 2; i <= n && word[i] ~ /^--./; i++) {
      option = unquote(word[i])
      if (option == "--network=none") none = 1
      else if (option ~ /^--mount=/) read_mount(substr(option, 9))
    }
    if (!none) fail(dockerfile, start, "RUN without --network=none")
  } else if (keyword == "COPY") {
    from = ""
    chmod = 0
    for (i = 2; i <= n && word[i] ~ /^--./; i++) {
      option = unquote(word[i])
      if (option ~ /^--from=/) from = substr(option, 8)
      else if (option ~ /^--chmod=./) chmod = 1
    }
    if (from != "") read_name(from, chmod ? "chmod" : "copy")
  }
}

BEGIN {
  SQ = "\047"
  dockerfile = ENVIRON["dockerfile"]
  table = ENVIRON["table"]
  shape = "^@worker_(base|debs|fetch|src|gomod|npm|bun|pip)_[a-z0-9_]+//:context$"
  rows = split(ENVIRON["entries"], row, "\n")
  for (r = 1; r <= rows; r++) {
    split(row[r], cell, "\t")
    if (cell[1] == "base") {
      base_name[++bases] = cell[2]
      base_label[cell[2]] = cell[3]
    } else {
      context_name[++contexts] = cell[2]
      context_label[cell[2]] = cell[3]
    }
  }
}

{ sub(/\r$/, "") }

# A heredoc body: skipped to the line that is its word alone, after <<- with its leading tabs
# dropped; then the next heredoc of the instruction, if it has another.
heredocs {
  line = $0
  if (chomp[at]) sub(/^\t+/, "", line)
  if (line == terminator[at] && ++at > heredocs) heredocs = 0
  next
}

# A comment or a blank line, between instructions or inside a continued one.
/^[ \t]*#/ || /^[ \t]*$/ { next }

{
  line = $0
  if (!open) {
    start = NR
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

END {
  if (open) finish()
  if (heredocs) fail(dockerfile, heredoc_line, "heredoc " terminator[at] " is never closed")
  if (!runs) fail(dockerfile, 0, "read no RUN")
  for (r = 1; r <= bases; r++) {
    name = base_name[r]
    if (base_label[name] !~ shape) fail(table, 1, "label " base_label[name] " is not a context repository\047s")
    if (!(name in base_read)) fail(table, 1, "base " name " is read by no FROM")
  }
  for (r = 1; r <= contexts; r++) {
    name = context_name[r]
    if (context_label[name] !~ shape) fail(table, 1, "label " context_label[name] " is not a context repository\047s")
    if (!(name in context_read)) fail(table, 1, "context " name " is read by no instruction")
  }
  if (failed) exit 1
  printf "contexts: %d names (%d bases, %d contexts), %d RUNs, all --network=none\n", bases + contexts, bases, contexts, runs
}
' <"$dockerfile") || status=$?

# The report as a whole: on stdout for a pass, on stderr for a failure.
if [ "$status" -eq 0 ]; then
  printf '%s\n' "$report"
else
  printf '%s\n' "$report" >&2
fi
exit "$status"
