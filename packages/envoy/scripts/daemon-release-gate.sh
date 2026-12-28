#!/usr/bin/env bash
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "daemon-release-gate.sh: $1" >&2
  echo "usage: daemon-release-gate.sh --deployment <owner/repo> [--deployment-ref <sha>] [--project <KEY> --context <kube-context> --daemon <namespace>/<deployment> | --listeners | --clients [--dotfiles <dir>]] <commit>" >&2
  echo "  <owner/repo> is the deployment repository for the listener and session stack pins" >&2
  echo "  DAEMON_RELEASE_GATE_PROJECTS names the deployment's JSON project manifest, required for daemon and client checks" >&2
  echo "  DAEMON_RELEASE_GATE_PROJECTS_RENDERER names the trusted deployment executable that renders the same production revision" >&2
  echo "  --deployment-ref selects a candidate deployment commit for daemon checks; the default is the deployment's default branch" >&2
  echo "  --project checks one project: the pin of its daemon, and each daemon that <deployment> runs in the cluster of <kube-context>" >&2
  echo "  <commit> is the cybermonklabs/legion commit, 7 to 40 hex digits, every reader must run at or after" >&2
  echo "  <dir> is the developer box's dotfiles, whose client pins --clients reads (default ~/.dotfiles)" >&2
  exit 2
}

mode=daemons
deployment=""
deployment_ref=HEAD
deployment_ref_given=0
projects_manifest=${DAEMON_RELEASE_GATE_PROJECTS:-}
projects_renderer=${DAEMON_RELEASE_GATE_PROJECTS_RENDERER:-}
dotfiles=${HOME:+${HOME}/.dotfiles}
dotfiles_given=0
listeners=0
clients=0
target_project=""
running_daemon=""
kube_context=""

renderer_path_valid() {
  [[ $projects_renderer = /* ]] && [ -f "$projects_renderer" ] && [ -x "$projects_renderer" ]
}

while [ "$#" -gt 1 ]; do
  case "$1" in
    --listeners) listeners=1; shift ;;
    --clients) clients=1; shift ;;
    --project) [ -n "$2" ] || usage "--project must not be empty"; target_project=$2; shift 2 ;;
    --daemon) running_daemon=$2; shift 2 ;;
    --context) kube_context=$2; shift 2 ;;
    --deployment) deployment=$2; shift 2 ;;
    --deployment=*) deployment=${1#--deployment=}; shift ;;
    --deployment-ref) deployment_ref=$2; deployment_ref_given=1; shift 2 ;;
    --deployment-ref=*) deployment_ref=${1#--deployment-ref=}; deployment_ref_given=1; shift ;;
    --dotfiles) dotfiles=$2; dotfiles_given=1; shift 2 ;;
    --dotfiles=*) dotfiles=${1#--dotfiles=}; dotfiles_given=1; shift ;;
    *) break ;;
  esac
done
[ "$#" -gt 0 ] || usage "no <commit> follows the flags${deployment:+; --deployment took ${deployment} as its <owner/repo>}"
[ "$#" -eq 1 ] && [[ $1 =~ ^[0-9a-f]{7,40}$ ]] || usage
[ -n "$deployment" ] || usage "--deployment <owner/repo> is required"
[[ $deployment =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || usage "--deployment ${deployment} is not <owner>/<repo>"
[ "$listeners$clients" != 11 ] || usage "--listeners and --clients read different readers; give one"
[ "$dotfiles_given" = 0 ] || [ "$clients" = 1 ] || usage "--dotfiles is read only by --clients"
if [ -n "$target_project" ]; then
  [[ $target_project =~ ^[A-Z][A-Z0-9]{1,9}$ ]] || usage "--project must be a Dispatch project key"
  [ "$listeners$clients" = 00 ] || usage "--project selects a daemon, not listeners or clients"
  [ -n "$running_daemon" ] || usage "--project needs --daemon <namespace>/<deployment>, the Deployment that runs the project's daemon"
  [[ $running_daemon =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?/[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] ||
    usage "--daemon $running_daemon is not <namespace>/<deployment>"
  [ -n "$kube_context" ] || usage "--project needs --context <kube-context>, the cluster of the project's daemon"
else
  [ -z "$running_daemon$kube_context" ] || usage "--daemon and --context are read only with --project"
fi
[ "$listeners" = 0 ] || mode=listeners
[ "$clients" = 0 ] || mode=clients
if [ "$deployment_ref_given" = 1 ]; then
  [ "$mode" = daemons ] || usage "--deployment-ref is for direct daemon checks"
  [[ $deployment_ref =~ ^[0-9a-f]{40}$ ]] || usage "--deployment-ref must be a full lowercase commit ID"
fi
[ "$mode" = listeners ] || [ -n "$projects_manifest" ] || usage "DAEMON_RELEASE_GATE_PROJECTS is required: name the deployment's project manifest"
[ "$mode" = listeners ] || renderer_path_valid || usage "DAEMON_RELEASE_GATE_PROJECTS_RENDERER must name an absolute executable path"
readonly commit=$1 deployment deployment_ref dotfiles mode projects_manifest projects_renderer running_daemon kube_context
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
judged_verb=runs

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

deployment_head=""
deployment_error=""
resolve_deployment_head() {
  [ -z "$deployment_head" ] || return 0
  local answer
  if ! answer=$(gh api "repos/${deployment}/commits/${deployment_ref}" --jq .sha 2>"$work/err"); then
    deployment_error="cannot read ${deployment} at $deployment_ref: $(first_line "$work/err")"
    return 1
  fi
  if ! [[ $answer =~ ^[0-9a-f]{40}$ ]] ||
    { [ "$deployment_ref" != HEAD ] && [ "$answer" != "$deployment_ref" ]; }; then
    deployment_error="cannot identify ${deployment} at $deployment_ref: GitHub answered $(printable "$answer")"
    return 1
  fi
  deployment_head=$answer
}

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

stack_file() {
  if ! fetch "$1" "$work/stack.yaml"; then
    printf 'UNKNOWN: %s\n' "$fetch_error"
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

parse_project_manifest() {
  gate_python "$1" "$2" "$deployment" <<'PY'
import json
import re
import sys


def object_pairs(pairs):
    obj = {}
    for key, value in pairs:
        if key in obj:
            raise ValueError(f"duplicate field {key!r}")
        obj[key] = value
    return obj


def reject_constant(value):
    raise ValueError(f"{value} is not a JSON value")


try:
    with open(sys.argv[1], encoding="utf-8") as handle:
        manifest = json.load(handle, object_pairs_hook=object_pairs, parse_constant=reject_constant)
except (OSError, ValueError) as error:
    sys.exit(str(error))

if not isinstance(manifest, dict) or not isinstance(manifest.get("projects"), list):
    sys.exit("expected an object with a projects array")
if not manifest["projects"]:
    sys.exit("projects array is empty")

repository = manifest.get("repository")
if not isinstance(repository, str) or repository.lower() != sys.argv[2].lower():
    sys.exit(f"repository {repository!r} does not match the selected deployment {sys.argv[2]}")
if manifest.get("stack") != "prod":
    sys.exit("stack must be prod")
revision = manifest.get("revision")
if not isinstance(revision, str) or not re.fullmatch(r"[0-9a-f]{40}", revision):
    sys.exit("revision must be a full lowercase deployment commit ID")

projects = {}
for index, entry in enumerate(manifest["projects"], start=1):
    if not isinstance(entry, dict):
        sys.exit(f"project entry {index} is not an object")
    key = entry.get("key")
    if not isinstance(key, str) or not re.fullmatch(r"[A-Z][A-Z0-9]*", key):
        sys.exit(f"project entry {index} has invalid key {key!r}")
    if key in projects:
        sys.exit(f"project key {key} appears more than once")
    projects[key] = entry

json.dump({"revision": revision, "projects": projects}, sys.stdout, allow_nan=False)
PY
}

load_entries() {
  [ "$entries_state" = unread ] || return 0
  entries_state=failed
  if [ -z "$projects_manifest" ]; then
    entries_error="DAEMON_RELEASE_GATE_PROJECTS is required to read the deployment's project manifest"
    return 0
  fi
  if ! renderer_path_valid; then
    entries_error="DAEMON_RELEASE_GATE_PROJECTS_RENDERER must name an absolute executable path"
    return 0
  fi
  local manifest_label
  manifest_label=$(printable "$projects_manifest")
  if [ ! -f "$projects_manifest" ]; then
    entries_error="cannot read project manifest $manifest_label: expected a regular file"
    return 0
  fi
  if ! parse_project_manifest "$work/candidate.json" "$projects_manifest"; then
    entries_error="cannot read project manifest $manifest_label: $(first_line "$work/err")"
    return 0
  fi
  if ! resolve_deployment_head; then
    entries_error="cannot verify project manifest $manifest_label: $deployment_error"
    return 0
  fi
  local manifest_revision status=0
  if ! manifest_revision=$(jq -er '.revision' "$work/candidate.json" 2>"$work/err"); then
    entries_error="cannot read the revision of project manifest $manifest_label: $(first_line "$work/err")"
    return 0
  fi
  if [ "$manifest_revision" != "$deployment_head" ]; then
    entries_error="project manifest $manifest_label names revision $manifest_revision, but $deployment at $deployment_ref is $deployment_head"
    return 0
  fi
  timeout --kill-after=5s 300s "$projects_renderer" "$deployment" "$deployment_head" prod </dev/null \
    >"$work/rendered-raw.json" 2>"$work/err" || status=$?
  if [ "$status" -ne 0 ]; then
    entries_error="project renderer failed for $deployment at $deployment_head (exit $status): $(first_line "$work/err")"
    return 0
  fi
  if ! parse_project_manifest "$work/entries.json" "$work/rendered-raw.json"; then
    entries_error="cannot read project renderer output: $(first_line "$work/err")"
    return 0
  fi
  if ! gate_python "$work/project-comparison" "$work/candidate.json" "$work/entries.json" "$deployment_head" <<'PY'; then
import json
import sys

candidate_path, rendered_path, revision = sys.argv[1:]
with open(candidate_path, encoding="utf-8") as handle:
    candidate = json.load(handle)["projects"]
with open(rendered_path, encoding="utf-8") as handle:
    rendered = json.load(handle)
if rendered["revision"] != revision:
    sys.exit(f"project renderer returned revision {rendered['revision']}, expected {revision}")
projects = rendered["projects"]
missing = sorted(projects.keys() - candidate.keys())
extra = sorted(candidate.keys() - projects.keys())
if missing or extra:
    differences = []
    if missing:
        differences.append("missing projects " + ", ".join(missing))
    if extra:
        differences.append("unexpected projects " + ", ".join(extra))
    sys.exit(" and ".join(differences))
for key, project in projects.items():
    if json.dumps(candidate[key], sort_keys=True) != json.dumps(project, sort_keys=True):
        sys.exit(f"project {key} does not match the production render")
PY
    entries_error="cannot verify project manifest $manifest_label: $(first_line "$work/err")"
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
    projects = json.load(handle)["projects"]
clients = sys.argv[2] == "clients"
reference = re.compile(sys.argv[3])
for key, entry in projects.items():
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
        if "image" not in images:
            print(f"{key}\tNOWORKER")
        else:
            pin_kind = "daemonImage" if "daemonImage" in images else "image"
            print(f"{key}\tCLIENTS\t{images['image']}\t{images[pin_kind]}\t{pin_kind}")
    else:
        print(f"{key}\tREAD\t{images.get('daemonImage') or images['image']}")
PY
}

config_value() {
  gate_python "$1" "$work/stack.yaml" "${@:2}" <<'PY'
import sys

import yaml

try:
    with open(sys.argv[1], encoding="utf-8") as handle:
        document = yaml.safe_load(handle) or {}
except UnicodeDecodeError:
    sys.exit("it is not UTF-8 text")
except yaml.YAMLError as error:
    sys.exit(f"it is not YAML: {str(error).splitlines()[0]}")
if not isinstance(document, dict):
    sys.exit("it is not a mapping")
config = document.get("config") or {}
if not isinstance(config, dict):
    sys.exit("its config is not a mapping")
for key in sys.argv[2:]:
    if config.get(key):
        print(config[key])
        break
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
import re
import sys

with open(sys.argv[1]) as handle:
    projects = json.load(handle)["projects"]
home = "cybermonklabs/legion"
repository = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
for key, entry in projects.items():
    renames = entry.get("repositoryRenames")
    if renames is None:
        continue
    if not isinstance(renames, list):
        sys.exit(f"{key}: repositoryRenames is not an array")
    for pair in renames:
        if not isinstance(pair, dict):
            sys.exit(f"{key}: repositoryRenames contains an entry that is not an object")
        old, new = pair.get("from"), pair.get("to")
        if not all(isinstance(name, str) and repository.fullmatch(name) for name in (old, new)):
            sys.exit(f"{key}: repositoryRenames has an invalid from or to repository")
        names = {old.lower(), new.lower()}
        if home in names:
            for name in names - {home}:
                print(name)
PY
    aliases_state=failed
    aliases_error=$(first_line "$work/err")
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
      printf 'UNKNOWN: %s: built from %s, and repositoryRenames could not be read: %s\n' "$key" "$(printable "$source")" "$aliases_error"
      unknown=$((unknown + 1))
      return
    fi
    if ! grep -qxF -- "$repo" "$work/aliases"; then
      printf 'GATE SHUT: %s %s an image built from %s\n' "$key" "$judged_verb" "$(printable "$source")"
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
    ahead:0) printf 'PASS: %s %s %s (ahead of %s)%s\n' "$key" "$judged_verb" "$runs" "$commit" "$via" ;;
    identical:0) printf 'PASS: %s %s %s (identical to %s)%s\n' "$key" "$judged_verb" "$runs" "$commit" "$via" ;;
    behind:*)
      printf 'GATE SHUT: %s %s %s (behind %s by %s)%s\n' "$key" "$judged_verb" "$runs" "$commit" "$(printable "$behind_by")" "$via"
      shut=$((shut + 1))
      ;;
    diverged:*)
      printf 'GATE SHUT: %s %s %s (diverged from %s, behind by %s)%s\n' "$key" "$judged_verb" "$runs" "$commit" "$(printable "$behind_by")" "$via"
      shut=$((shut + 1))
      ;;
    *)
      printf 'UNKNOWN: %s: GitHub compared %s...%s as %s, behind by %s\n' "$key" "$commit" "$revision" "$(printable "$status")" "$(printable "$behind_by")"
      unknown=$((unknown + 1))
      ;;
  esac
}

running_images() {
  local namespace=${running_daemon%%/*} name=${running_daemon#*/} selector
  running_error=""
  if ! kubectl --context "$kube_context" --request-timeout=60s -n "$namespace" get deployment "$name" -o json >"$work/deployment.json" 2>"$work/err"; then
    running_error="cannot read the Deployment: $(first_line "$work/err")"
    return 1
  fi
  if ! selector=$(jq -r '.spec.selector | select((.matchExpressions // []) == []) | .matchLabels | to_entries
      | select(length > 0) | map("\(.key)=\(.value)") | join(",")' "$work/deployment.json" 2>"$work/err") || [ -z "$selector" ]; then
    running_error="its Deployment selects its pods by no plain list of labels"
    return 1
  fi
  if ! kubectl --context "$kube_context" --request-timeout=60s -n "$namespace" get pods -l "$selector" -o json >"$work/pods.json" 2>"$work/err"; then
    running_error="cannot list its pods: $(first_line "$work/err")"
    return 1
  fi
  if ! jq -r --arg reference "$image_reference" '
      [.items[] | select(.status.phase != "Succeeded" and .status.phase != "Failed")]
      | if length == 0 then "UNREAD\tno pod of it runs" else .[]
        | .metadata.name as $pod | (.status.containerStatuses // []) as $containers
        | if (.spec.containers | length) != 1 then "UNREAD\tits pod \($pod) runs more than one container, so which is the daemon is unknown"
          elif ($containers | length) != 1 or $containers[0].ready != true or $containers[0].state.running == null then "UNREAD\tits pod \($pod) is not ready"
          elif $containers[0].imageID | test($reference) and test("@sha256:[0-9a-f]{64}$") then "IMAGE\t\($containers[0].imageID)"
          else "UNREAD\tits pod \($pod) names no image digest" end
        end' "$work/pods.json" >"$work/running" 2>"$work/err" || [ ! -s "$work/running" ]; then
    running_error="cannot read its pods: $([ -s "$work/err" ] && first_line "$work/err" || printf 'kubectl listed nothing')"
    return 1
  fi
  sort -u -o "$work/running" "$work/running"
}

project_daemon() {
  local key=$1 pinned=$2 running what detail
  judged_verb=pins
  judge "$key" "$pinned"
  judged_verb=runs
  running="$key ($running_daemon in $(printable "$kube_context"))"
  if ! running_images; then
    printf 'UNKNOWN: %s: %s\n' "$running" "$running_error"
    unknown=$((unknown + 1))
    return
  fi
  while IFS=$'\t' read -r what detail; do
    if [ "$what" = IMAGE ]; then
      judge "$running" "$detail"
    else
      printf 'UNKNOWN: %s: %s\n' "$running" "$(printable "$detail")"
      unknown=$((unknown + 1))
    fi
  done <"$work/running"
}

stack_pin() {
  local key=$1 stack=$2 setting=$3
  pin=""
  if ! project_of "$stack"; then
    printf 'UNKNOWN: %s: %s\n' "$key" "$project_error"
    unknown=$((unknown + 1))
    return 1
  fi
  setting="${project}:${setting}"
  if ! stack_file "$stack/Pulumi.prod.yaml"; then
    unknown=$((unknown + 1))
    return 1
  fi
  if ! config_value "$work/python.out" "$setting"; then
    printf 'UNKNOWN: %s: cannot read %s/Pulumi.prod.yaml: %s\n' "$key" "$stack" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return 1
  fi
  pin=$(<"$work/python.out")
  if [ -z "$pin" ]; then
    printf 'UNKNOWN: %s: %s/Pulumi.prod.yaml sets no %s\n' "$key" "$stack" "$setting"
    unknown=$((unknown + 1))
    return 1
  fi
  if ! [[ $pin =~ $image_reference ]]; then
    printf 'UNKNOWN: %s: %s/Pulumi.prod.yaml sets %s to %s, which is no image reference\n' "$key" "$stack" "$setting" "$(printable "$pin")"
    unknown=$((unknown + 1))
    return 1
  fi
}

listener() {
  if stack_pin "$@"; then
    judge "$1" "$pin"
  fi
}

envoy_infra() {
  if ! fetch "$1/Pulumi.yaml" "$work/project.yaml"; then
    printf 'UNKNOWN: envoy-infra: %s\n' "$fetch_error"
    unknown=$((unknown + 1))
    return
  fi
  if ! gate_python "$work/python.out" "$work/project.yaml" <<'PY'; then
import sys

import yaml

try:
    with open(sys.argv[1], encoding="utf-8") as handle:
        document = yaml.safe_load(handle)
except UnicodeDecodeError:
    sys.exit("it is not UTF-8 text")
except yaml.YAMLError as error:
    sys.exit(f"it is not YAML: {str(error).splitlines()[0]}")
packages = document.get("packages") if isinstance(document, dict) else None
pin = packages.get("envoy-infra") if isinstance(packages, dict) else None
if pin is None:
    sys.exit(0)
if not isinstance(pin, str) or not pin.startswith("envoy-infra@"):
    sys.exit(f"its envoy-infra package is {pin!r}, not envoy-infra@<version>")
print(pin.removeprefix("envoy-infra@"))
PY
    printf 'UNKNOWN: envoy-infra: cannot read %s %s/Pulumi.yaml: %s\n' "$deployment" "$1" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  if [ ! -s "$work/python.out" ]; then
    printf 'UNKNOWN: envoy-infra: %s %s/Pulumi.yaml pins no envoy-infra plugin (packages: envoy-infra: envoy-infra@<version>)\n' "$deployment" "$1"
    unknown=$((unknown + 1))
    return
  fi
  judge_release envoy-infra envoy-infra "$(<"$work/python.out")"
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

if [ "$mode" = listeners ]; then
  if ! vm_hub; then
    unknown=$((unknown + 1))
  elif [ "$hub" = yes ]; then
    deployment_head=$hub_head
    printf 'VM HUB: %s at %s %s\n' "$hub_use" "$hub_head" "$hub_how"
    listener envoy envoy listenerImage
  else
    deployment_head=$hub_head
    printf 'NO VM HUB: envoy/ at %s declares no gcp:NatsHub\n' "$hub_head"
  fi
  listener envoy-cluster envoy-cluster envoyImage
  listener dispatch dispatch listenerImage
  listener dispatch-server dispatch envoyImage
  envoy_infra envoy-cluster
else
  load_entries
  if [ "$entries_state" = failed ]; then
    printf 'UNKNOWN: %s\n' "$entries_error"
    unknown=$((unknown + 1))
    : >"$work/pins"
  elif ! daemon_pins "$work/pins" "$mode"; then
    printf 'UNKNOWN: cannot read projects from %s: %s\n' "$(printable "$projects_manifest")" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
  fi
  listed=0
  while IFS=$'\t' read -r key what detail daemon_pin pin_kind; do
    if [ -n "$target_project" ] && [ "$key" != "$target_project" ]; then
      continue
    fi
    listed=1
    case "$what:$mode" in
      SKIP:*) printf 'SKIPPED: %s runs no daemon (%s)\n' "$key" "$detail" ;;
      CLIENTS:clients) project_clients "$key" "$detail" "$daemon_pin" "$pin_kind" ;;
      NOWORKER:clients)
        printf 'UNKNOWN: %s needs a manifest image to check runtime.kubernetes.image\n' "$key"
        unknown=$((unknown + 1))
        ;;
      READ:*) if [ -n "$target_project" ]; then project_daemon "$key" "$detail"; else judge "$key" "$detail"; fi ;;
      NOIMAGE:*)
        printf 'UNKNOWN: %s runs a daemon and names neither daemonImage nor image\n' "$key"
        unknown=$((unknown + 1))
        ;;
      HOST:clients)
        printf 'UNKNOWN: %s runs its sessions on a tmux host (runtime: tmux), whose clients this gate does not read\n' "$key"
        unknown=$((unknown + 1))
        ;;
      HOST:*)
        printf 'UNKNOWN: %s runs its daemon on a tmux host, whose daemon image this gate does not read\n' "$key"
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
    if [ -n "$target_project" ] && [ "$listed" = 0 ]; then
      printf "UNKNOWN: %s is not in the deployment's list of projects\n" "$target_project"
    elif [ -n "$target_project" ]; then
      printf 'UNKNOWN: %s has no daemon to read\n' "$target_project"
    else
      echo "UNKNOWN: the deployment's Legion projects run no daemon, so no pin was read"
    fi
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
