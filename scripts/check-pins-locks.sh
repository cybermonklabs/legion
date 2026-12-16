#!/bin/sh
# check-pins-locks.sh [--module <MODULE.bazel>] <Dockerfile> <lock>...
# check-pins-locks.sh --expand <Dockerfile> <lock>
#
# A pins lock (packages/daemon/docker/pins/<context>.lock) is all that dockerfile_fetch reads: a row
# per file, its checksums and its URLs. The rule reads no Dockerfile, so a Dockerfile edit alone
# fetches nothing again, and the remote downloader serves a blob by its sha256 alone. So a version
# bump that leaves the lock behind would build with the old bytes. This gate fails it by name: it
# expands each `# template` of the lock from the Dockerfile's ARG defaults and the lock's `# pin`
# files, and requires the row's URLs to be that expansion and the row's checksum to be the value of
# the template's checksum ARG (its sha512 where the ARG ends in _SHA512). With --module it also
# holds MODULE.bazel's dockerfile_fetch calls to the given locks, so a lock no rule reads, or a rule
# that reads a lock this gate was not given, fails too.
#
# A template names a value as ${NAME}: the one `ARG NAME=<value>` default of the Dockerfile, or the
# value of the lock's `# pin NAME <path>` file. ${NAME.<field>} names a part of either:
#   .repo .version  of a `github:<owner>/<repo>@<version>` or `<name>@<version>` value, the part
#                   before and after its last @ (github: dropped);
#   .tag            v<version>, the tag a GitHub release of that version carries;
#   .upstream       of a Debian version `<upstream>-<revision>`, the part before its last -.
# So a tool pinned by an ARG such as JJ_TOOL is held by its ARG as a pin file's tool is by its pin.
#
# --expand prints each template expanded, `<file> <ARG> <url>...`, and fails like the gate on a
# name it cannot expand. relock.sh reads it, so the gate and relock share one expansion.
#
# A pin file is read from the current directory: every caller runs this from the repository root.
# Exit 0 on a pass; 1 on a failure, each printed on stderr as `<file>:<line>: <reason>`; 2 on a
# usage error.
set -eu
# The name and label patterns below are ASCII ranges, whatever the caller's locale.
export LC_ALL=C

usage() {
  printf '%s\n' 'usage: check-pins-locks.sh [--module <MODULE.bazel>] <Dockerfile> <lock>...' \
    '       check-pins-locks.sh --expand <Dockerfile> <lock>' >&2
  exit 2
}

# Reads the Dockerfile (ARGV[1]) and each lock (the rest) and checks them; mode=expand prints the
# expansion instead of checking the rows. Everything runs in BEGIN, reading files with getline, so
# an empty lock is still read and still fails.
# shellcheck disable=SC2016 # an awk program: its $ and ${ are the lock's text, not the shell's
lock_check='
function fail(message) {
  print message > "/dev/stderr"
  failed = 1
}

# join_and("2 5 9") is "2, 5 and 9".
function join_and(list,    items, n, i, out) {
  n = split(list, items, " ")
  out = items[1]
  for (i = 2; i <= n; i++) out = out (i == n ? " and " : ", ") items[i]
  return out
}

function is_hex(text, size) {
  return length(text) == size && text ~ /^[0-9a-f]+$/
}

# Records each ARG name, and each default with its line. Docker reads one pair of quotes around a
# default as quoting, so they are dropped. A default still holding a quote or a $ would need the
# shell rules Docker applies, which this does not copy; arg_value refuses one.
function read_dockerfile(    line, n, k, f, i, item, eq, name, value, q) {
  n = 0
  while ((getline line < dockerfile) > 0) {
    n++
    k = split(line, f)
    if (k < 2 || toupper(f[1]) != "ARG") continue
    for (i = 2; i <= k; i++) {
      item = f[i]
      eq = index(item, "=")
      if (eq == 0) {
        declared[item] = 1
        continue
      }
      name = substr(item, 1, eq - 1)
      value = substr(item, eq + 1)
      declared[name] = 1
      defaults[name]++
      if (defaults[name] == 1) {
        default_line[name] = n
        default_lines[name] = n
      } else default_lines[name] = default_lines[name] " " n
      raw_default[name] = value
      q = substr(value, 1, 1)
      if ((q == "\"" || q == "\047") && length(value) >= 2 && substr(value, length(value), 1) == q)
        value = substr(value, 2, length(value) - 2)
      unreadable[name] = index(value, "\"") || index(value, "\047") || index(value, "$")
      default_value[name] = value
    }
  }
  close(dockerfile)
}

# arg_value(name, where, label, from_template): the one default of ARG name. On none, or on more
# than one, it prints why and sets bad. Two defaults fail even when equal: the gate cannot tell
# which one a stage reads, and the next edit would move only one.
function arg_value(name, where, label, from_template) {
  if (!(name in defaults)) {
    bad = 1
    if (name in declared) fail(where ": ARG " name " has no default in " dockerfile_base)
    else if (from_template) fail(where ": " label " is neither an ARG of " dockerfile_base " nor a pin of this lock")
    else fail(where ": " label " is no ARG of " dockerfile_base)
    return ""
  }
  if (defaults[name] > 1) {
    bad = 1
    if (!(name in reported)) {
      reported[name] = 1
      fail(dockerfile ":" default_line[name] ": ARG " name " has a default on each of lines " join_and(default_lines[name]) ": keep one")
    }
    return ""
  }
  if (unreadable[name]) {
    bad = 1
    if (!(name in reported)) {
      reported[name] = 1
      fail(dockerfile ":" default_line[name] ": the default of ARG " name ", " raw_default[name] ", holds a quote or a $, which this check does not expand")
    }
    return ""
  }
  return default_value[name]
}

# field_of(value, owner, name, field, where): the part of value that the field of ${name} names;
# owner says where value came from, `pin OMP_PIN` or `ARG JJ_TOOL`, for a failure to name.
function field_of(value, owner, name, field, where,    held, at, dash, i) {
  held = value
  if (field == "upstream") {
    dash = 0
    for (i = length(value); i > 0; i--)
      if (substr(value, i, 1) == "-") {
        dash = i
        break
      }
    if (dash <= 1 || dash == length(value)) {
      bad = 1
      fail(where ": ${" name "}: " owner " holds " held ", not <upstream>-<revision>")
      return ""
    }
    return substr(value, 1, dash - 1)
  }
  if (field != "repo" && field != "version" && field != "tag") {
    bad = 1
    fail(where ": ${" name "} names no field of " owner "; a field is .repo, .version, .tag or .upstream")
    return ""
  }
  if (substr(value, 1, 7) == "github:") value = substr(value, 8)
  at = 0
  for (i = length(value); i > 0; i--)
    if (substr(value, i, 1) == "@") {
      at = i
      break
    }
  if (at <= 1 || at == length(value)) {
    bad = 1
    fail(where ": ${" name "}: " owner " holds " held ", not <name>@<version>")
    return ""
  }
  if (field == "repo") return substr(value, 1, at - 1)
  if (field == "version") return substr(value, at + 1)
  return "v" substr(value, at + 1)
}

# resolve(lock, name, where): the value of ${name}: a pin of the lock, an ARG, or a field of one.
function resolve(lock, name, where,    dot, base, field, value, before, failed_here) {
  dot = index(name, ".")
  base = dot ? substr(name, 1, dot - 1) : name
  field = dot ? substr(name, dot + 1) : ""
  if ((lock, base) in pin_line) {
    # Its pin line already failed, naming why.
    if ((lock, base) in pin_broken) {
      bad = 1
      return ""
    }
    if (!dot && (base in declared)) {
      bad = 1
      fail(where ": ${" name "} is both a pin of this lock and an ARG of " dockerfile_base)
      return ""
    }
    value = pin_value[lock, base]
    if (!dot) return value
    return field_of(value, "pin " base, name, field, where)
  }
  if (!dot) return arg_value(name, where, "${" name "}", 1)
  # arg_value names its own failure and sets bad; a failure of this call alone stops the field.
  before = bad
  bad = 0
  value = arg_value(base, where, "${" name "}", 1)
  failed_here = bad
  bad = before || failed_here
  if (failed_here) return ""
  return field_of(value, "ARG " base, name, field, where)
}

# expand(lock, template, where): the template with each ${NAME} replaced. A $ outside ${...} fails
# rather than pass through, since Docker would expand it and this would not.
function expand(lock, template, where,    rest, out, start, literal, close_at) {
  rest = template
  out = ""
  while (1) {
    start = index(rest, "${")
    literal = start ? substr(rest, 1, start - 1) : rest
    if (index(literal, "$")) {
      bad = 1
      fail(where ": " template " holds a $ outside ${NAME}")
      return ""
    }
    out = out literal
    if (!start) return out
    rest = substr(rest, start + 2)
    close_at = index(rest, "}")
    if (!close_at) {
      bad = 1
      fail(where ": " template " opens ${ and does not close it")
      return ""
    }
    out = out resolve(lock, substr(rest, 1, close_at - 1), where)
    rest = substr(rest, close_at + 1)
  }
}

# check_sums(sums, arg, argument, arg_bad, where): the row holds the checksums its ARG asks for,
# and the one the ARG holds equals the ARG.
function check_sums(sums, arg, argument, arg_bad, where,    want512, form, parts, n, kind, held) {
  if (substr(sums, 1, 7) != "sha256:") {
    fail(where ": the row holds no sha256:")
    return
  }
  want512 = (arg ~ /_SHA512$/)
  form = want512 ? "sha256:<64 hex>,sha512:<128 hex>" : "sha256:<64 hex>"
  n = split(sums, parts, ",")
  if (!is_hex(substr(parts[1], 8), 64) || n != (want512 ? 2 : 1) ||
      (want512 && (substr(parts[2], 1, 7) != "sha512:" || !is_hex(substr(parts[2], 8), 128)))) {
    fail(where ": the row holds " sums ", and a row for " arg " holds " form)
    return
  }
  if (arg_bad) return
  kind = want512 ? "sha512" : "sha256"
  held = want512 ? substr(parts[2], 8) : substr(parts[1], 8)
  if (held != argument)
    fail(where ": the lock holds " kind ":" held ", and " arg " is " argument ": set " arg " to the checksum relock fetched")
}

function check_lock(lock,    n, parts, context, line, k, f, i, j, r, nt, nr, header, name, path, value, count, pin_text, where, urls, arg, argument, url_bad, arg_bad) {
  n = split(lock, parts, "/")
  context = parts[n]
  sub(/\.lock$/, "", context)
  n = 0
  header = 0
  nt = 0
  nr = 0
  while ((getline line < lock) > 0) {
    n++
    if (n == 1 && line == "# pins-lock-v1") {
      header = 1
      continue
    }
    k = split(line, f)
    if (k == 0) continue
    if (f[1] == "#" && f[2] == "pin") {
      if (k != 4 || f[3] !~ /^[A-Za-z_][A-Za-z0-9_]*$/) {
        fail(lock ":" n ": a pin line is # pin <NAME> <path>")
        continue
      }
      name = f[3]
      path = f[4]
      if ((lock, name) in pin_line) {
        fail(lock ":" n ": pin " name " again; line " pin_line[lock, name] " declares it first")
        continue
      }
      pin_line[lock, name] = n
      count = 0
      value = ""
      while ((r = (getline pin_text < path)) > 0) {
        count++
        if (count == 1) value = pin_text
      }
      close(path)
      if (r < 0) {
        pin_broken[lock, name] = 1
        fail(lock ":" n ": pin " name " reads " path ", which cannot be read")
      } else if (count != 1 || value !~ /^[^ \t]+$/) {
        pin_broken[lock, name] = 1
        fail(lock ":" n ": pin " name " reads " path ", which does not hold one value on one line")
      } else pin_value[lock, name] = value
      continue
    }
    if (f[1] == "#" && f[2] == "template") {
      if (k < 5) {
        fail(lock ":" n ": a template line is # template <file> <checksum ARG> <url template>...")
        continue
      }
      if ((lock, f[3]) in template_of) {
        fail(lock ":" n ": " f[3] ": a second template names " f[3] "; line " template_line[lock, template_of[lock, f[3]]] " holds the first")
        continue
      }
      nt++
      template_of[lock, f[3]] = nt
      template_file[lock, nt] = f[3]
      template_arg[lock, nt] = f[4]
      template_line[lock, nt] = n
      urls = f[5]
      for (i = 6; i <= k; i++) urls = urls " " f[i]
      template_urls[lock, nt] = urls
      continue
    }
    if (substr(f[1], 1, 1) == "#") continue
    # The rows are what relock rewrites, so --expand reads none of them.
    if (mode == "expand") continue
    if (k < 3) {
      fail(lock ":" n ": " f[1] ": a row is <file> <checksums> <url>...")
      continue
    }
    if ((lock, f[1]) in row_of) {
      fail(lock ":" n ": " f[1] ": a second row names " f[1] "; line " row_line[lock, row_of[lock, f[1]]] " holds the first")
      continue
    }
    nr++
    row_of[lock, f[1]] = nr
    row_file[lock, nr] = f[1]
    row_sums[lock, nr] = f[2]
    row_line[lock, nr] = n
    urls = f[3]
    for (i = 4; i <= k; i++) urls = urls " " f[i]
    row_urls[lock, nr] = urls
  }
  close(lock)
  if (!header) fail(lock ":1: the first line is not # pins-lock-v1")
  # A lock that holds nothing would pass every check below by holding no row to fail.
  if (!nt) fail(lock ":1: the lock holds no template")

  for (i = 1; i <= nt; i++) {
    name = template_file[lock, i]
    where = lock ":" template_line[lock, i] ": " name
    bad = 0
    k = split(template_urls[lock, i], f, " ")
    urls = ""
    for (j = 1; j <= k; j++) urls = urls (j > 1 ? " " : "") expand(lock, f[j], where)
    url_bad = bad
    arg = template_arg[lock, i]
    if (mode == "expand") {
      if (!url_bad) expansion = expansion name " " arg " " urls "\n"
      continue
    }
    files++
    bad = 0
    argument = arg_value(arg, where, arg, 0)
    arg_bad = bad
    if (!((lock, name) in row_of)) {
      fail(where ": the template has no row: run packages/daemon/docker/relock.sh pins " context)
      continue
    }
    j = row_of[lock, name]
    where = lock ":" row_line[lock, j] ": " name
    if (!url_bad && urls != row_urls[lock, j])
      fail(where ": " dockerfile_base " expands " urls ", and the lock holds " row_urls[lock, j] ": run packages/daemon/docker/relock.sh pins " context)
    check_sums(row_sums[lock, j], arg, argument, arg_bad, where)
  }
  if (mode == "expand") return
  for (j = 1; j <= nr; j++) {
    name = row_file[lock, j]
    if ((lock, name) in template_of) continue
    where = lock ":" row_line[lock, j] ": " name
    fail(where ": the row has no template")
    if (substr(row_sums[lock, j], 1, 7) != "sha256:") fail(where ": the row holds no sha256:")
  }
}

BEGIN {
  dockerfile = ARGV[1]
  n = split(dockerfile, parts, "/")
  dockerfile_base = parts[n]
  read_dockerfile()
  for (a = 2; a < ARGC; a++) {
    if (ARGV[a] in seen) {
      fail(ARGV[a] ":1: the lock is given twice")
      continue
    }
    seen[ARGV[a]] = 1
    locks++
    check_lock(ARGV[a])
  }
  if (failed) exit 1
  if (mode == "expand") printf "%s", expansion
  else print "pins locks: " locks " locks, " (files + 0) " files, each held to its ARG"
  exit 0
}
'

# Reads MODULE.bazel (ARGV[1]) and holds its dockerfile_fetch calls to the given locks (the rest):
# each lock = "<label>" names one of them, and each is named by exactly one call. It reads tokens,
# not lines, so a call spread over lines reads as one, and a comment that looks like a call is none.
module_check='
function fail(message) {
  print message > "/dev/stderr"
  failed = 1
}

function token(kind, value, line) {
  tokens++
  token_kind[tokens] = kind
  token_value[tokens] = value
  token_line[tokens] = line
}

# Splits the file into names, strings and single punctuation characters, and drops comments.
function tokenize(path,    line, n, i, j, len, c, quote, text, start_line, in_string) {
  n = 0
  in_string = 0
  while ((getline line < path) > 0) {
    n++
    len = length(line)
    i = 1
    while (i <= len) {
      c = substr(line, i, 1)
      if (in_string) {
        if (c == "\\") {
          text = text substr(line, i + 1, 1)
          i += 2
          continue
        }
        if (c == quote) {
          in_string = 0
          token("string", text, start_line)
        } else text = text c
        i++
        continue
      }
      if (c == "#") break
      if (c == "\"" || c == "\047") {
        in_string = 1
        quote = c
        text = ""
        start_line = n
        i++
        continue
      }
      if (c ~ /[A-Za-z_]/) {
        j = i + 1
        while (j <= len && substr(line, j, 1) ~ /[A-Za-z0-9_]/) j++
        token("name", substr(line, i, j - i), n)
        i = j
        continue
      }
      if (c != " " && c != "\t") token("punct", c, n)
      i++
    }
    if (in_string) text = text "\n"
  }
  close(path)
}

# //<pkg>:<path> is the file <pkg>/<path>, and //:<path> is <path>; anything else is "".
function label_path(label,    rest, colon) {
  if (substr(label, 1, 2) != "//") return ""
  rest = substr(label, 3)
  colon = index(rest, ":")
  if (!colon || colon == length(rest)) return ""
  if (colon == 1) return substr(rest, 2)
  return substr(rest, 1, colon - 1) "/" substr(rest, colon + 1)
}

function named(label, line,    path) {
  path = label_path(label)
  if (path == "")
    fail(module ":" line ": dockerfile_fetch\047s lock \"" label "\" is not //<package>:<path>")
  else if (!(path in given))
    fail(module ":" line ": dockerfile_fetch\047s lock \"" label "\" names " path ", which is no lock given to this check")
  else if (path in named_line)
    fail(module ":" line ": dockerfile_fetch\047s lock \"" label "\" names " path " again; line " named_line[path] " names it first")
  else named_line[path] = line
}

BEGIN {
  module = ARGV[1]
  for (a = 2; a < ARGC; a++) {
    path = ARGV[a]
    while (substr(path, 1, 2) == "./") path = substr(path, 3)
    given[path] = 1
    given_path[a] = path
  }
  tokenize(module)
  for (t = 1; t <= tokens; t++) {
    if (token_kind[t] != "name" || token_value[t] != "dockerfile_fetch") continue
    if (token_kind[t + 1] != "punct" || token_value[t + 1] != "(") continue
    call_line = token_line[t]
    depth = 0
    has_lock = 0
    for (u = t + 1; u <= tokens; u++) {
      if (token_kind[u] == "punct" && index("([{", token_value[u])) depth++
      else if (token_kind[u] == "punct" && index(")]}", token_value[u])) {
        depth--
        if (depth == 0) break
      } else if (depth == 1 && token_kind[u] == "name" && token_value[u] == "lock" &&
                 token_kind[u + 1] == "punct" && token_value[u + 1] == "=") {
        has_lock = 1
        if (token_kind[u + 2] == "string" && token_kind[u + 3] == "punct" &&
            (token_value[u + 3] == "," || token_value[u + 3] == ")"))
          named(token_value[u + 2], token_line[u])
        else fail(module ":" token_line[u] ": dockerfile_fetch\047s lock is not one string label")
      }
    }
    if (!has_lock) fail(module ":" call_line ": the dockerfile_fetch call has no lock")
    t = u
  }
  for (a = 2; a < ARGC; a++)
    if (!(given_path[a] in named_line)) fail(ARGV[a] ":1: no dockerfile_fetch call of " module " names this lock")
  exit (failed ? 1 : 0)
}
'

mode=check
module=
case ${1-} in
  --expand)
    mode='expand'
    shift
    [ "$#" -eq 2 ] || usage
    ;;
  --module)
    [ "$#" -ge 2 ] || usage
    module=$2
    shift 2
    ;;
  -*) usage ;;
esac
[ "$#" -ge 1 ] || usage
# A run that reads no lock has checked nothing, so it is no pass.
if [ "$#" -eq 1 ]; then
  echo 'read no lock' >&2
  exit 1
fi
for input in ${module:+"$module"} "$@"; do
  if [ ! -f "$input" ] || [ ! -r "$input" ]; then
    echo "check-pins-locks.sh: cannot read $input" >&2
    exit 2
  fi
done

dockerfile=$1
shift
status=0
result=$(awk -v mode="$mode" "$lock_check" "$dockerfile" "$@") || status=$?
if [ -n "$module" ] && [ "$mode" = check ]; then
  awk "$module_check" "$module" "$@" || status=1
fi
[ "$status" -eq 0 ] || exit "$status"
printf '%s\n' "$result"
