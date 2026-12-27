#!/usr/bin/env bash
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "daemon-release-gate.sh: $1" >&2
  echo "usage: daemon-release-gate.sh --deployment <owner/repo> [--listeners --listener-pins <pins> | --clients --session-pin <file> [--dotfiles <dir>]] <commit>" >&2
  echo "  <owner/repo> is the deployment repository whose files pin the readers' images" >&2
  echo "  <pins> is the operator's JSON list of the deployment's listener pins, which --listeners reads: each pin's name, file and fully qualified setting, and the program that may declare a VM hub" >&2
  echo "  --session-pin names the JSON file with the deployment repository and the sessions image pin for --clients" >&2
  echo "  <commit> is the cybermonklabs/legion commit, 7 to 40 hex digits, every reader must run at or after" >&2
  echo "  <dir> is the developer box's dotfiles, whose client pins --clients reads (default ~/.dotfiles)" >&2
  exit 2
}

mode=daemons
deployment=""
dotfiles=${HOME:+${HOME}/.dotfiles}
dotfiles_given=0
listeners=0
listener_pins=""
listener_pins_given=0
clients=0
session_pin=""
session_pin_given=0
while [ "$#" -gt 1 ]; do
  case "$1" in
    --listeners) listeners=1; shift ;;
    --clients) clients=1; shift ;;
    --deployment) deployment=$2; shift 2 ;;
    --deployment=*) deployment=${1#--deployment=}; shift ;;
    --listener-pins) listener_pins=$2; listener_pins_given=1; shift 2 ;;
    --listener-pins=*) listener_pins=${1#--listener-pins=}; listener_pins_given=1; shift ;;
    --session-pin) session_pin=$2; session_pin_given=1; shift 2 ;;
    --session-pin=*) session_pin=${1#--session-pin=}; session_pin_given=1; shift ;;
    --dotfiles) dotfiles=$2; dotfiles_given=1; shift 2 ;;
    --dotfiles=*) dotfiles=${1#--dotfiles=}; dotfiles_given=1; shift ;;
    *) break ;;
  esac
done
[ "$#" -gt 0 ] || usage "no <commit> follows the flags${deployment:+; --deployment took ${deployment} as its <owner/repo>}"
[ "$#" -eq 1 ] && [[ $1 =~ ^[0-9a-f]{7,40}$ ]] || usage
[ -n "$deployment" ] || usage "--deployment <owner/repo> is required: the deployment repository whose stacks the gate reads"
[[ $deployment =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || usage "--deployment ${deployment} is not <owner>/<repo>"
[ "$listeners$clients" != 11 ] || usage "--listeners and --clients read different readers; give one"
[ "$dotfiles_given" = 0 ] || [ "$clients" = 1 ] || usage "--dotfiles is read only by --clients"
[ "$listener_pins_given" = 0 ] || [ "$listeners" = 1 ] || usage "--listener-pins is read only by --listeners"
[ "$session_pin_given" = 0 ] || [ "$clients" = 1 ] || usage "--session-pin is read only by --clients"
[ "$listeners" = 0 ] || [ -n "$listener_pins" ] || usage "--listeners needs --listener-pins <pins>: the deployment's listener pins, which the gate does not guess"
[ "$clients" = 0 ] || [ -n "$session_pin" ] || usage "--clients needs --session-pin <file> for the session image"
[ "$listeners" = 0 ] || mode=listeners
[ "$clients" = 0 ] || mode=clients
readonly commit=$1 deployment dotfiles mode listener_pins session_pin
readonly legion_source="https://github.com/cybermonklabs/legion"
readonly image_reference='^[A-Za-z0-9][A-Za-z0-9._/:@+-]*$'

work=$(mktemp -d)
readonly work

gate_reader_start() {
  gate_text_file "$work/gate-reader.py" <<'PY' || return 1
import builtins
import io
import locale
import os
import stat
import sys

incoming = sys.stdin.buffer
outgoing = sys.stdout.buffer
stdout, stderr = sys.stdout, sys.stderr
answer_encoding = locale.getpreferredencoding(False)


def token():
    """Read a NUL-terminated byte string, or raise EOFError if the pipe closed."""
    data = bytearray()
    while True:
        chunk = incoming.peek()
        if not chunk:
            raise EOFError
        end = chunk.find(b"\0")
        if end >= 0:
            data += incoming.read(end + 1)[:-1]
            return bytes(data)
        data += incoming.read(len(chunk))


def program_stdio(path, original):
    # Match the non-terminal stream of `python3 -`, including PYTHONUNBUFFERED.
    raw = open(path, "wb", buffering=0 if original.write_through else -1)
    return io.TextIOWrapper(raw, encoding=original.encoding, errors=original.errors,
                            write_through=original.write_through,
                            line_buffering=original.line_buffering)


def run_program(text, out_path, err_path, *args):
    with program_stdio(out_path, stdout) as out, program_stdio(err_path, stderr) as err:
        argv, path = sys.argv, sys.path[:]
        sys.argv = ["-", *map(os.fsdecode, args)]
        if not getattr(sys.flags, "safe_path", False):
            sys.path[0] = ""
        sys.stdout, sys.stderr = out, err
        try:
            exec(compile(text, "<stdin>", "exec", dont_inherit=True),
                 {"__name__": "__main__", "__builtins__": builtins})
        except SystemExit as error:
            if error.code is None:
                return 0
            if isinstance(error.code, int):
                return error.code % 256
            print(error.code, file=err)
            return 1
        except BaseException as error:
            # The hook can read the exception's own traceback when it prints a chain,
            # so remove the reader frame there before calling it.
            error = error.with_traceback(error.__traceback__.tb_next)
            sys.__excepthook__(type(error), error, error.__traceback__)
            return 1
        finally:
            sys.stdout, sys.stderr = stdout, stderr
            sys.argv, sys.path = argv, path
        return 0


def answer(*parts):
    """Each part is bytes, sent as they are, or text, sent in the locale's encoding with each
    character it cannot write escaped."""
    for part in parts:
        if isinstance(part, str):
            part = part.encode(answer_encoding, "backslashreplace")
        outgoing.write(part + b"\0")
    outgoing.write(b"\0")
    outgoing.flush()


def state(path):
    """present when something is at path, a link whose target is gone included; absent when nothing
    is and the directory that would hold it was searched; unknown and why otherwise."""
    try:
        os.lstat(path)
        return "present"
    except FileNotFoundError:
        pass
    except OSError as error:
        return f"unknown {path}: {error.strerror}"
    # Nothing is at path, and the deepest ancestor that is decides why: a link there whose target is
    # gone hides what would be beneath it.
    parent = path
    while True:
        parent = os.path.dirname(parent) or "."
        try:
            mode = os.lstat(parent).st_mode
        except FileNotFoundError:
            continue
        except OSError as error:
            return f"unknown {parent}: {error.strerror}"
        break
    # Its target, read from the link's own directory, is gone, or is there and does not resolve (a
    # link whose target is gone). Resolving the link fails with nothing there, as path's lookup did:
    # any other error, as at a directory the gate may not search or a loop, failed that lookup above
    # and is named.
    if stat.S_ISLNK(mode) and not os.path.exists(parent):
        target = os.readlink(parent)
        why = "resolve" if os.path.lexists(os.path.join(os.path.dirname(parent), target)) else "exist"
        return f"unknown {parent} is a link to {target}, which does not {why}"
    return "absent"


def unresolved(link):
    """How resolving link fails, as the words after "a link to <its target>, which", or None when
    it resolves."""
    try:
        os.stat(link)
    except FileNotFoundError:
        target = os.path.join(os.path.dirname(link), os.readlink(link))
        return "does not resolve" if os.path.lexists(target) else "does not exist"
    except OSError as error:
        return f"does not resolve: {error.strerror}"
    return None


def trees(home):
    """The Oh My Pi plugin trees of this box, ~/.omp/plugins and each profile's, and None; or, for a
    profiles directory it cannot list (a link there whose target is gone among them) and a profile
    whose name is no UTF-8, the trees it found before it stopped, ~/.omp/plugins, and why it
    stopped. Each tree goes back as its own bytes; a profile whose name is no UTF-8 is refused as
    the gate refused it when it handed paths to its programs as arguments, so its output for such
    a box is unchanged. The caller still reads ~/.omp/plugins after such a failure, so its line
    names every surface it could not see at once."""
    omp = os.path.join(home, ".omp")
    profiles = os.path.join(omp, "profiles")
    found = [os.path.join(omp, "plugins")]
    try:
        entries = sorted(os.listdir(profiles))
    except FileNotFoundError:
        # Nothing there is no profile, but a link there whose target is gone hides every profile it
        # would hold. A link above it whose target is gone is above ~/.omp/plugins too, and the
        # state of that path reports it there; a link that loops fails the listing, as any other
        # error does. The caller prints the last line of the failure, so a newline in the target is
        # written as printable does.
        if os.path.islink(profiles):
            target = os.readlink(profiles)
            why = "resolve" if os.path.lexists(os.path.join(omp, target)) else "exist"
            shown = target.replace("\n", "\\x0a")
            return found, f"{profiles} is a link to {shown}, which does not {why}"
        entries = []
    except OSError as error:
        return found, f"{profiles} cannot be listed: {error.strerror}"
    # The name's own bytes decide, whatever encoding this locale reads names with.
    for entry in entries:
        path = os.fsencode(os.path.join(profiles, entry))
        try:
            os.fsencode(entry).decode("utf-8")
        except UnicodeDecodeError:
            shown = path.decode("utf-8", "backslashreplace")
            return found, shown.replace("\n", "\\x0a") + ": the profile's name is no UTF-8"
    for entry in entries:
        found.append(os.path.join(profiles, entry, "plugins"))
    return found, None


while True:
    try:
        question = [token() for _ in range(int(token()))]
    except EOFError:
        break
    verb = question[0]
    if verb == b"run":
        answer(str(run_program(*question[1:])))
    elif verb == b"state" and len(question) == 2:
        answer("ok", state(os.fsdecode(question[1])))
    elif verb == b"utf8" and len(question) == 2:
        try:
            question[1].decode("utf-8")
        except UnicodeDecodeError:
            answer("no")
        else:
            answer("yes")
    elif verb == b"unresolved" and len(question) == 2:
        why = unresolved(os.fsdecode(question[1]))
        answer("no") if why is None else answer("yes", why)
    elif verb == b"trees" and len(question) == 2:
        found, problem = trees(os.fsdecode(question[1]))
        paths = [os.fsencode(tree) for tree in found]
        answer("ok", *paths) if problem is None else answer("fail", problem, *paths)
    else:
        answer("fail", f"the gate asked its python3 reader {verb!r}, which it does not answer")
PY
  # shellcheck disable=SC2034 # bash sets GATE_READER's two pipes
  coproc GATE_READER { exec python3 "$work/gate-reader.py" 2>"$work/reader.err"; }
  gate_reader_pid=$!
}

gate_reader_call() {
  local token to=${GATE_READER[1]-} from=${GATE_READER[0]-}
  reader_answer=()
  [ -n "$to" ] && [ -n "$from" ] || return 1
  trap '' PIPE
  if ! printf '%s\0' "$#" "$@" 2>/dev/null 1>&"$to"; then
    trap - PIPE
    return 1
  fi
  trap - PIPE
  while IFS= read -r -d '' -u "$from" token; do
    [ -n "$token" ] || return 0
    reader_answer+=("$token")
  done
  return 1
}

gate_text_file() {
  local text
  text=$(</dev/stdin) || return 1
  printf '%s\n' "$text" >"$1"
}

gate_python() {
  local out=$1 text status
  shift
  text=$(</dev/stdin)$'\n'
  if gate_reader_call run "$text" "$out" "$work/err" "$@"; then
    status=${reader_answer[0]-}
    if [[ $status =~ ^(0|[1-9][0-9]{0,2})$ ]] && ((status < 256)); then
      return "$status"
    fi
  fi
  : >"$out"
  printf '%s\n' "the gate's python3 reader did not answer" >"$work/err"
  return 1
}

gate_reader_stop() {
  local to=${GATE_READER[1]-}
  if [ -n "$to" ]; then
    exec {to}>&-
  fi
  if [ -n "${gate_reader_pid:-}" ]; then
    wait "$gate_reader_pid" 2>/dev/null || :
  fi
  if [ -s "$work/reader.err" ]; then
    cat "$work/reader.err" >&2 || :
  fi
}
trap 'gate_reader_stop; rm -rf "$work"' EXIT

shut=0
unknown=0
compared=0

printable() {
  if printable_ascii "$1"; then
    printf '%s\n' "$1"
    return 0
  fi
  python3 -c '
import sys

def shown(c):
    if c.isprintable():
        return c
    n = ord(c)
    return "\\x%02x" % n if n < 0x100 else "\\u%04x" % n if n < 0x10000 else "\\U%08x" % n

print("".join(shown(c) for c in sys.argv[1]))
' "$1"
}

printable_ascii() (
  LC_ALL=C
  [[ $1 != *[![:print:]]* ]]
)

first_line() { printable "$(head -n 1 "$1")"; }
last_line() { printable "$(tail -n 1 "$1")"; }

fetch() {
  local answer encoding content=""
  fetch_error=""
  if ! answer=$(gh api "repos/${deployment}/contents/$1${deployment_head:+?ref=$deployment_head}" --jq '.encoding, .content' 2>"$work/err"); then
    fetch_error="cannot read ${deployment} $(printable "$1"): $(first_line "$work/err")"
    return 1
  fi
  encoding=${answer%%$'\n'*}
  [[ $answer != *$'\n'* ]] || content=${answer#*$'\n'}
  if [ "$encoding" != base64 ]; then
    fetch_error="cannot read ${deployment} $(printable "$1"): GitHub serves it with encoding $(printable "$encoding") and no content, as it serves a file over 1 MB"
    return 1
  fi
  if ! printf '%s' "$content" | base64 -d >"$2" 2>"$work/err"; then
    fetch_error="cannot decode ${deployment} $(printable "$1"): $(first_line "$work/err")"
    return 1
  fi
}

project_of() {
  project=""
  project_error=""
  if ! fetch "$1/Pulumi.yaml" "$work/project.yaml"; then
    project_error=$fetch_error
    return 1
  fi
  if ! gate_python "$work/python.out" "$work/project.yaml" <<'PY'; then
import json
import re
import sys

import yaml

try:
    with open(sys.argv[1], encoding="utf-8") as handle:
        document = yaml.safe_load(handle)
except UnicodeDecodeError:
    sys.exit("it is not UTF-8 text")
except yaml.YAMLError as error:
    sys.exit(f"it is not YAML: {str(error).splitlines()[0]}")
name = document.get("name") if isinstance(document, dict) else None
if isinstance(name, str) and name.strip():
    if not re.fullmatch(r"[A-Za-z0-9_.-]{1,100}", name.strip()):
        sys.exit(f"its name {json.dumps(name.strip())} is no Pulumi project name")
    print(name.strip())
PY
    project_error="cannot read ${deployment} $1/Pulumi.yaml: $(first_line "$work/err")"
    return 1
  fi
  project=$(<"$work/python.out")
  if [ -z "$project" ]; then
    project_error="${deployment} $1/Pulumi.yaml declares no project name, so no key of $1/Pulumi.prod.yaml is known to be its own"
    return 1
  fi
}

entries_state=unread
entries_error=""

load_entries() {
  [ "$entries_state" = unread ] || return 0
  local names name directory=1 legion_project
  entries_state=failed
  if ! project_of legion; then
    entries_error=$project_error
    return 0
  fi
  legion_project=$project
  if ! fetch legion/Pulumi.prod.yaml "$work/legion.yaml"; then
    entries_error=$fetch_error
    return 0
  fi
  entries_state=unread
  mkdir -p "$work/projects"
  if ! names=$(gh api "repos/${deployment}/contents/legion/projects${deployment_head:+?ref=$deployment_head}" --jq '.[] | [.type, (if .download_url == null then "none" else "url" end), .name] | @tsv' 2>"$work/err"); then
    if ! [[ $(tail -n 1 "$work/err") =~ ^gh:\ .*\(HTTP\ 404\)$ ]]; then
      entries_state=failed
      entries_error="cannot list ${deployment} legion/projects: $(first_line "$work/err")"
      return 0
    fi
    names=""
    directory=0
  fi
  if [ "$(grep -c . <<<"$names")" -ge 1000 ]; then
    entries_state=failed
    entries_error="${deployment} legion/projects/ holds 1000 entries or more, and GitHub lists at most 1,000, so the gate cannot read every project"
    return 0
  fi
  while IFS=$'\t' read -r type url name; do
    [ -n "$name" ] || continue
    if [ "$type" != file ]; then
      entries_state=failed
      entries_error="${deployment} legion/projects/$(printable "$name") is a $(printable "$type"), which this gate does not read as a project file"
      return 0
    fi
    if [ "$url" = none ]; then
      entries_state=failed
      entries_error="${deployment} legion/projects/$(printable "$name") is listed as a file with no download URL, as GitHub lists a submodule, which this gate does not read as a project file"
      return 0
    fi
    if ! fetch "legion/projects/$name" "$work/projects/$name"; then
      entries_state=failed
      entries_error=$fetch_error
      return 0
    fi
  done <<<"$names"
  if ! gate_python "$work/entries.json" "$work/legion.yaml" "${legion_project}:projects" "$work/projects" "$directory" <<'PY'; then
import json
import os
import re
import sys

import yaml

legion, key, directory, has_directory = sys.argv[1:5]
entries = []
if has_directory == "1":
    # The deployment's legion program refuses a file it cannot name a project by: its name must be
    # <nn>-<KEY>.yaml and its key that KEY (projectFileRule), so the gate takes neither as a project.
    rule = re.compile(r"[0-9]{2}-([A-Z][A-Z0-9]*)\.yaml")
    for name in sorted(os.listdir(directory)):
        named = rule.fullmatch(name)
        if not named:
            sys.exit(f"legion/projects/{name} is not named <nn>-<KEY>.yaml, so no key is known to be its own")
        try:
            with open(os.path.join(directory, name), encoding="utf-8") as handle:
                documents = list(yaml.safe_load_all(handle))
        except UnicodeDecodeError:
            sys.exit(f"legion/projects/{name} is not UTF-8 text")
        except yaml.YAMLError as error:
            sys.exit(f"legion/projects/{name} is not YAML: {str(error).splitlines()[0]}")
        if len(documents) != 1 or not isinstance(documents[0], dict):
            sys.exit(f"legion/projects/{name} is not one mapping of a project's settings")
        if documents[0].get("key") != named.group(1):
            sys.exit(f"legion/projects/{name} declares key {documents[0].get('key')!r}, not {named.group(1)}")
        entries.append(documents[0])
    found, missing = bool(entries), "legion/projects/ holds no file"
else:
    listed = None
    if os.path.exists(legion):
        try:
            with open(legion, encoding="utf-8") as handle:
                document = yaml.safe_load(handle) or {}
        except UnicodeDecodeError:
            sys.exit("legion/Pulumi.prod.yaml is not UTF-8 text")
        except yaml.YAMLError as error:
            sys.exit(f"legion/Pulumi.prod.yaml is not YAML: {str(error).splitlines()[0]}")
        if not isinstance(document, dict) or not isinstance(document.get("config") or {}, dict):
            sys.exit("legion/Pulumi.prod.yaml is not a mapping with a config mapping")
        listed = (document.get("config") or {}).get(key)
    entries = listed if isinstance(listed, list) else []
    for index, entry in enumerate(entries):
        if not isinstance(entry, dict):
            sys.exit(f"legion/Pulumi.prod.yaml's {key} list holds an entry that is not a mapping (entry {index + 1})")
    found = bool(entries)
    if isinstance(listed, list):
        missing = f"legion/projects/ does not exist, and legion/Pulumi.prod.yaml's {key} list is empty"
    else:
        missing = f"legion/projects/ does not exist, and legion/Pulumi.prod.yaml holds no {key} list"
# default=str writes a value YAML reads and JSON has no type for (a date) as its text.
json.dump({"entries": entries, "found": found, "missing": missing}, sys.stdout, default=str)
PY
    entries_state=failed
    entries_error="${deployment} $(first_line "$work/err")"
    return 0
  fi
  entries_state="read"
}

daemon_pins() {
  gate_python "$1" "$work/entries.json" "$2" "$image_reference" <<'PY'
import json
import re
import sys

with open(sys.argv[1]) as handle:
    loaded = json.load(handle)
clients = sys.argv[2] == "clients"
reference = re.compile(sys.argv[3])
if not loaded["found"]:
    print(f"ERROR\tdeclares no project: {loaded['missing']}")
    sys.exit(0)
for entry in loaded["entries"]:
    named = entry.get("key")
    if not (isinstance(named, str) and re.fullmatch(r"[A-Z][A-Z0-9]*", named)):
        label = "<an entry with no key>" if named is None else "<an entry>"
        golden_note = ", so no legion/testdata golden is its own" if clients else ""
        print(f"{label}\tINVALID\tkey {json.dumps(named)}, which is no project key{golden_note}")
        continue
    key = named
    replicas, daemon, runtime = entry.get("replicas"), entry.get("daemon"), entry.get("runtime")
    if "replicas" in entry and (isinstance(replicas, bool) or not isinstance(replicas, int) or replicas < 0):
        print(f"{key}\tINVALID\treplicas {json.dumps(replicas)}, which is no count of replicas")
        continue
    if "daemon" in entry and not isinstance(daemon, bool):
        print(f"{key}\tINVALID\tdaemon {json.dumps(daemon)}, which is neither true nor false")
        continue
    images = {field: entry[field] for field in ("daemonImage", "image") if entry.get(field) not in (None, "")}
    bad = [field for field, image in images.items() if not (isinstance(image, str) and reference.fullmatch(image))]
    if replicas == 0:
        print(f"{key}\tSKIP\treplicas: 0")
    elif daemon is False:
        print(f"{key}\tSKIP\tdaemon: false")
    elif runtime == "tmux":
        print(f"{key}\tHOST")
    elif runtime not in (None, "", "kubernetes"):
        print(f"{key}\tRUNTIME\t{runtime if isinstance(runtime, str) and runtime.isprintable() else json.dumps(runtime)}")
    elif bad:
        print(f"{key}\tINVALID\t{bad[0]} {json.dumps(images[bad[0]])}, which is no image reference")
    elif not images:
        print(f"{key}\tNOIMAGE")
    elif clients:
        golden = f"legion/testdata/{key.lower()}-legion.yaml"
        if "daemonImage" in images:
            print(f"{key} daemonImage\tDAEMON\t{images['daemonImage']}\t{golden}")
        if "image" in images:
            print(f"{key} image\tREAD\t{images['image']}")
            if "daemonImage" not in images:
                print(f"{key} image\tDAEMON\t{images['image']}\t{golden}")
    else:
        print(f"{key}\tREAD\t{images.get('daemonImage') or images['image']}")
PY
}

read_image_setting() {
  gate_python "$work/python.out" "$work/stack.yaml" "$1" "$image_reference" <<'PY'
import re
import sys

import yaml


class StackLoader(yaml.SafeLoader):
    def construct_mapping(self, node, deep=False):
        mapping = super().construct_mapping(node, deep=deep)
        if len(mapping) != len(node.value):
            raise yaml.YAMLError("duplicate mapping key")
        return mapping


path, setting, image_reference = sys.argv[1:]
try:
    with open(path, encoding="utf-8") as handle:
        document = yaml.load(handle, Loader=StackLoader)
except UnicodeDecodeError:
    sys.exit("it is not UTF-8 text")
except yaml.YAMLError as error:
    sys.exit(f"it is not YAML: {str(error).splitlines()[0]}")
if not isinstance(document, dict):
    sys.exit("it is not a mapping")
config = document.get("config") or {}
if not isinstance(config, dict):
    sys.exit("its config is not a mapping")
if setting in config:
    value = config[setting]
    if not isinstance(value, str) or not re.fullmatch(image_reference, value):
        sys.exit(f"{setting} is not an image reference")
    print(value)
PY
}

inspect() {
  docker buildx imagetools inspect "$1" --format "$2" 2>"$work/err"
}

labels_of() {
  source=$(jq -r '.["org.opencontainers.image.source"] // ""' <<<"$1" 2>"$work/err") &&
    revision=$(jq -r '.["org.opencontainers.image.revision"] // ""' <<<"$1" 2>"$work/err")
}

read_pin() {
  local key=$1 ref=$2 mediatype labels platforms platform answers="" first="" disagree=0
  source=""
  revision=""
  if ! mediatype=$(inspect "$ref" '{{json .Manifest.MediaType}}'); then
    printf 'UNKNOWN: %s: cannot read %s: %s\n' "$key" "$ref" "$(first_line "$work/err")"
    return 1
  fi
  case "$mediatype" in
    *image.index*|*manifest.list*)
      if ! platforms=$(inspect "$ref" '{{range .Manifest.Manifests}}{{.Platform.OS}}/{{.Platform.Architecture}}{{if .Platform.Variant}}/{{.Platform.Variant}}{{end}} {{end}}'); then
        printf 'UNKNOWN: %s: cannot list the platforms of %s: %s\n' "$key" "$ref" "$(first_line "$work/err")"
        return 1
      fi
      for platform in $platforms; do
        [ "$platform" != unknown/unknown ] || continue
        if ! labels=$(inspect "$ref" "{{json (index .Image \"$platform\").Config.Labels}}"); then
          printf 'UNKNOWN: %s: cannot read the %s image of %s: %s\n' "$key" "$(printable "$platform")" "$ref" "$(first_line "$work/err")"
          return 1
        fi
        if ! labels_of "$labels"; then
          printf 'UNKNOWN: %s: the %s labels of %s are not JSON: %s\n' "$key" "$(printable "$platform")" "$ref" "$(first_line "$work/err")"
          return 1
        fi
        if [ -z "$first" ]; then
          first="$source $revision"
        elif [ "$first" != "$source $revision" ]; then
          disagree=1
        fi
        answers+="${answers:+, }$platform names ${source:-no source} at ${revision:-no revision}"
      done
      if [ -z "$first" ]; then
        printf 'UNKNOWN: %s: %s is an index with no platform but unknown/unknown\n' "$key" "$ref"
        return 1
      fi
      if [ "$disagree" = 1 ]; then
        printf 'UNKNOWN: %s platforms disagree: %s\n' "$key" "$(printable "$answers")"
        return 1
      fi
      ;;
    *image.manifest*|*distribution.manifest.v2*)
      if ! labels=$(inspect "$ref" '{{json .Image.Config.Labels}}'); then
        printf 'UNKNOWN: %s: cannot read the labels of %s: %s\n' "$key" "$ref" "$(first_line "$work/err")"
        return 1
      fi
      if ! labels_of "$labels"; then
        printf 'UNKNOWN: %s: the labels of %s are not JSON: %s\n' "$key" "$ref" "$(first_line "$work/err")"
        return 1
      fi
      ;;
    *)
      printf 'UNKNOWN: %s: %s has media type %s, which is neither an image nor an index\n' "$key" "$ref" "$(printable "$mediatype")"
      return 1
      ;;
  esac
  if [ -z "$source" ]; then
    printf 'UNKNOWN: %s: %s names no org.opencontainers.image.source label\n' "$key" "$ref"
    return 1
  fi
  if [ -z "$revision" ]; then
    printf 'UNKNOWN: %s: %s names no org.opencontainers.image.revision label\n' "$key" "$ref"
    return 1
  fi
}

aliases_state=unread
aliases_error=""

load_aliases() {
  [ "$aliases_state" = unread ] || return 0
  load_entries
  if [ "$entries_state" = failed ]; then
    aliases_state=failed
    aliases_error=$entries_error
    return 0
  fi
  if ! gate_python "$work/aliases" "$work/entries.json" <<'PY'; then
import json
import sys

with open(sys.argv[1]) as handle:
    loaded = json.load(handle)
if not loaded["found"]:
    sys.exit(f"declares no project: {loaded['missing']}")
projects = loaded["entries"]
home = "cybermonklabs/legion"
for entry in projects:
    for pair in entry.get("repositoryRenames") or []:
        names = {str(pair.get("from", "")).lower(), str(pair.get("to", "")).lower()}
        if home in names:
            for name in names - {home, ""}:
                print(name)
PY
    aliases_state=failed
    aliases_error="${deployment} $(first_line "$work/err")"
    return 0
  fi
  aliases_state="read"
}

judge() {
  local key=$1 ref=$2 repo via=""
  compared=$((compared + 1))
  if ! read_pin "$key" "$ref"; then
    unknown=$((unknown + 1))
    return
  fi
  repo=${source#https://github.com/}
  repo=$(printf '%s' "${repo%.git}" | tr '[:upper:]' '[:lower:]')
  if [ "$repo" != cybermonklabs/legion ]; then
    load_aliases
    if [ "$aliases_state" = failed ]; then
      printf "UNKNOWN: %s: built from %s, and the repository renames of %s's Legion projects could not be read: %s\n" "$key" "$(printable "$source")" "$deployment" "$aliases_error"
      unknown=$((unknown + 1))
      return
    fi
    if ! grep -qxF -- "$repo" "$work/aliases"; then
      printf 'GATE SHUT: %s runs an image built from %s\n' "$key" "$(printable "$source")"
      shut=$((shut + 1))
      return
    fi
    via="; built as $(printable "$source"), which the repositoryRenames of the deployment's Legion projects make one repository with $legion_source"
  fi
  if ! [[ $revision =~ ^[0-9a-f]{7,40}$ ]]; then
    printf 'UNKNOWN: %s: %s names revision %s, which is no commit id\n' "$key" "$ref" "$(printable "$revision")"
    unknown=$((unknown + 1))
    return
  fi
  compare_revision "$key" "$revision" "$revision" "$via"
}

compare_revision() {
  local key=$1 runs=$2 revision=$3 via=$4 answer status behind_by
  if ! answer=$(gh api "repos/cybermonklabs/legion/compare/${commit}...${revision}" --jq '{status,behind_by}' 2>"$work/err"); then
    printf 'UNKNOWN: %s: cannot compare %s...%s in cybermonklabs/legion: %s\n' "$key" "$commit" "$revision" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  if ! IFS=$'\t' read -r status behind_by < <(jq -r '[.status, .behind_by] | @tsv' <<<"$answer" 2>"$work/err"); then
    printf 'UNKNOWN: %s: cannot read GitHub'\''s comparison of %s...%s: %s\n' "$key" "$commit" "$revision" "$(printable "$answer")"
    unknown=$((unknown + 1))
    return
  fi
  case "$status:$behind_by" in
    ahead:0) printf 'PASS: %s runs %s (ahead of %s)%s\n' "$key" "$runs" "$commit" "$via" ;;
    identical:0) printf 'PASS: %s runs %s (identical to %s)%s\n' "$key" "$runs" "$commit" "$via" ;;
    behind:*)
      printf 'GATE SHUT: %s runs %s (behind %s by %s)%s\n' "$key" "$runs" "$commit" "$(printable "$behind_by")" "$via"
      shut=$((shut + 1))
      ;;
    diverged:*)
      printf 'GATE SHUT: %s runs %s (diverged from %s, behind by %s)%s\n' "$key" "$runs" "$commit" "$(printable "$behind_by")" "$via"
      shut=$((shut + 1))
      ;;
    *)
      printf 'UNKNOWN: %s: GitHub compared %s...%s as %s, behind by %s\n' "$key" "$commit" "$revision" "$(printable "$status")" "$(printable "$behind_by")"
      unknown=$((unknown + 1))
      ;;
  esac
}

deployment_head=""

read_image_pins() {
  gate_python "$work/image-pins" "$1" "$deployment" "$mode" <<'PY'
import json
import re
import sys

NAME = re.compile(r"[a-z0-9]([-a-z0-9]*[a-z0-9])?")
SEGMENT = re.compile(r"[A-Za-z0-9._-]+")
SETTING = re.compile(r"[A-Za-z0-9_.-]+:[A-Za-z0-9_.-]+")


def object_pairs(pairs):
    found = {}
    for key, value in pairs:
        if key in found:
            raise ValueError(f"it holds the field {json.dumps(key)} twice")
        found[key] = value
    return found


def reject_constant(value):
    raise ValueError(f"it holds {value}, which is no JSON value")


def fields(where, value, required, optional=()):
    if not isinstance(value, dict):
        sys.exit(f"{where} is not an object")
    for field in value:
        if field not in required and field not in optional:
            sys.exit(f"{where} holds the field {json.dumps(field)}, which the gate does not read")
    for field in required:
        if field not in value:
            sys.exit(f"{where} has no {field}")


def repository_path(where, field, value, kind):
    if not (isinstance(value, str) and all(SEGMENT.fullmatch(part) and part not in (".", "..") for part in value.split("/"))):
        sys.exit(f"{where}'s {field} {json.dumps(value)} is no {kind} of the repository: segments of letters, digits, '.', '_' and '-', with no leading '/' and no '.' or '..' segment")
    return value


def pin(where, value):
    fields(where, value, ("name", "path", "setting"))
    name, setting = value["name"], value["setting"]
    if not (isinstance(name, str) and NAME.fullmatch(name)):
        sys.exit(f"{where}'s name {json.dumps(name)} is no pin name: lower-case letters, digits and inner hyphens")
    path = repository_path(where, "path", value["path"], "file")
    if not (isinstance(setting, str) and SETTING.fullmatch(setting)):
        sys.exit(f"{where}'s setting {json.dumps(setting)} is no fully qualified setting (<namespace>:<key>)")
    return [name, path, setting]


manifest, deployment, mode = sys.argv[1:4]
try:
    with open(manifest, "rb") as handle:
        text = handle.read().decode("utf-8")
except OSError as error:
    sys.exit(f"it cannot be read: {error.strerror}")
except UnicodeDecodeError:
    sys.exit("it is not UTF-8 text")
try:
    document = json.loads(text, object_pairs_hook=object_pairs, parse_constant=reject_constant)
except json.JSONDecodeError as error:
    sys.exit(f"it is not JSON: {error}")
except ValueError as error:
    sys.exit(str(error))
if mode == "clients":
    fields("it", document, ("repository", "sessions"))
else:
    fields("it", document, ("repository", "listeners"), ("vmHub",))
repository = document["repository"]
if not (isinstance(repository, str) and repository.lower() == deployment.lower()):
    sys.exit(f"its repository {json.dumps(repository)} is not the deployment {deployment}")
if mode == "clients":
    print("\t".join(["SESSION", *pin("its sessions pin", document["sessions"])]))
    sys.exit(0)
listeners = document["listeners"]
if not (isinstance(listeners, list) and listeners):
    sys.exit("its listeners is no list of one pin or more, and a gate that reads no pin reads nothing")
rows = []
if "vmHub" in document:
    hub = document["vmHub"]
    fields("its vmHub", hub, ("program", "listener"))
    program = repository_path("its vmHub", "program", hub["program"], "directory")
    rows.append(["HUB", *pin("its vmHub's listener", hub["listener"]), program])
for index, entry in enumerate(listeners, start=1):
    rows.append(["LISTENER", *pin(f"its listener {index}", entry)])
names = [row[1] for row in rows]
for name in names:
    if names.count(name) > 1:
        sys.exit(f"it names the pin {name} more than once")
for row in rows:
    print("\t".join(row))
PY
}

resolve_deployment_head() {
  local answer
  deployment_error=""
  if ! answer=$(gh api "repos/${deployment}/commits/HEAD" --jq .sha 2>"$work/err"); then
    deployment_error="cannot read the head of ${deployment}: $(first_line "$work/err")"
    return 1
  fi
  if ! [[ $answer =~ ^[0-9a-f]{40}$ ]]; then
    deployment_error="GitHub answered $(printable "$answer") for the head of ${deployment}, which is no commit id"
    return 1
  fi
  deployment_head=$answer
}

image_pin() {
  local name=$1 path=$2 setting=$3
  pin=""
  if ! fetch "$path" "$work/stack.yaml"; then
    printf 'UNKNOWN: %s: %s\n' "$name" "$fetch_error"
    unknown=$((unknown + 1))
    return 1
  fi
  if ! read_image_setting "$setting"; then
    printf 'UNKNOWN: %s: cannot read %s at %s: %s\n' "$name" "$path" "$deployment_head" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return 1
  fi
  pin=$(<"$work/python.out")
  if [ -z "$pin" ]; then
    printf 'UNKNOWN: %s: %s at %s sets no %s\n' "$name" "$path" "$deployment_head" "$setting"
    unknown=$((unknown + 1))
    return 1
  fi
}

listener() {
  if image_pin "$@"; then
    judge "$1" "$pin"
  fi
}

vm_listener() {
  local name=$1 path=$2 setting=$3 program=$4
  if ! vm_hub "$name" "$program"; then
    unknown=$((unknown + 1))
  elif [ "$hub" = yes ]; then
    printf 'VM HUB: %s at %s %s\n' "$hub_use" "$deployment_head" "$hub_how"
    listener "$name" "$path" "$setting"
  else
    printf 'NO VM HUB: %s/ at %s declares no gcp:NatsHub\n' "$program" "$deployment_head"
  fi
}

load_image_pins() {
  local label=$1 manifest=$2 name
  if ! read_image_pins "$manifest"; then
    printf 'UNKNOWN: %s %s: %s\n' "$label" "$(printable "$manifest")" "$(first_line "$work/err")"
    return 1
  fi
  if ! resolve_deployment_head; then
    while IFS=$'\t' read -r _ name _; do
      printf 'UNKNOWN: %s: %s\n' "$name" "$deployment_error"
    done <"$work/image-pins"
    return 1
  fi
}

listener_census() {
  local kind name path setting program
  while IFS=$'\t' read -r kind name path setting program; do
    if [ "$kind" = HUB ]; then
      vm_listener "$name" "$path" "$setting" "$program"
    else
      listener "$name" "$path" "$setting"
    fi
  done <"$work/image-pins"
}

gate_lib="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib"
readonly gate_lib
# shellcheck source=lib/daemon-release-gate-read-vm-hub.sh
source "${gate_lib}/daemon-release-gate-read-vm-hub.sh"
# shellcheck source=lib/daemon-release-gate-read-image-clients.sh
source "${gate_lib}/daemon-release-gate-read-image-clients.sh"
# shellcheck source=lib/daemon-release-gate-read-developer-box.sh
source "${gate_lib}/daemon-release-gate-read-developer-box.sh"

gate_reader_start || :

case "$mode" in
  listeners) load_image_pins "listener pins" "$listener_pins" || { echo UNKNOWN; exit 3; } ;;
  clients) load_image_pins "session pin" "$session_pin" || { echo UNKNOWN; exit 3; } ;;
esac

if [ "$mode" = listeners ]; then
  listener_census
  if [ "$compared" -eq 0 ] && [ "$unknown" -eq 0 ]; then
    echo "UNKNOWN: the listener pins name no pin this gate read, so no pin was compared"
    unknown=1
  fi
else
  load_entries
  if [ "$entries_state" = failed ]; then
    printf 'UNKNOWN: %s\n' "$entries_error"
    unknown=$((unknown + 1))
    : >"$work/pins"
  elif ! daemon_pins "$work/pins" "$mode"; then
    printf 'UNKNOWN: cannot read %s legion projects: %s\n' "$deployment" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
  fi
  while IFS=$'\t' read -r key what detail golden; do
    case "$what:$mode" in
      SKIP:*) printf 'SKIPPED: %s runs no daemon (%s)\n' "$key" "$detail" ;;
      READ:clients) client_image "$key" "$detail" ;;
      DAEMON:clients) client_daemon "$key" "$detail" "$golden" ;;
      READ:*) judge "$key" "$detail" ;;
      NOIMAGE:*)
        printf 'UNKNOWN: %s runs a daemon and names neither daemonImage nor image\n' "$key"
        unknown=$((unknown + 1))
        ;;
      HOST:clients)
        printf 'UNKNOWN: %s runs its sessions on a tmux host (runtime: tmux), whose clients this gate does not read\n' "$key"
        unknown=$((unknown + 1))
        ;;
      HOST:*)
        printf 'UNKNOWN: %s runs its daemon on a tmux host (runtime: tmux), from host.legionWorker, an image this gate does not read\n' "$key"
        unknown=$((unknown + 1))
        ;;
      RUNTIME:*)
        printf 'UNKNOWN: %s names runtime %s, which this gate does not know, so it reads no image for its daemon\n' "$key" "$detail"
        unknown=$((unknown + 1))
        ;;
      INVALID:*)
        printf 'UNKNOWN: %s names %s\n' "$key" "$detail"
        unknown=$((unknown + 1))
        ;;
      *)
        printf 'UNKNOWN: %s %s\n' "$deployment" "$what"
        unknown=$((unknown + 1))
        ;;
    esac
  done <"$work/pins"
  if [ "$compared" -eq 0 ] && [ "$unknown" -eq 0 ]; then
    echo "UNKNOWN: the deployment's Legion projects run no daemon, so no pin was read"
    unknown=1
  fi
  if [ "$mode" = clients ]; then
    sessions_image
    dotfiles_clients
  fi
fi

if [ "$shut" -gt 0 ]; then
  echo "GATE SHUT"
  exit 1
fi
if [ "$unknown" -gt 0 ]; then
  echo "UNKNOWN"
  exit 3
fi
echo "GATE OPEN"
