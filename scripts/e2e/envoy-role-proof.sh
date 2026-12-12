#!/usr/bin/env bash
# The shared proof runner of the role-change checks: one entry, whose commands each run one
# check's proof, with each command's code under scripts/e2e/lib/role-proof/.
#
#   bash scripts/e2e/envoy-role-proof.sh run --check roles-v-architecture \
#     --base <commit> --head <commit> --out <directory>
#
# run --check roles-v-architecture runs RoleChangeArchitectureCoverage over the committed range
# from --base to --head, and the existing architecture-check at the head
# (lib/role-proof/architecture.sh). It inventories every changed path with its owning component,
# the Go, TypeScript and wire edges of the changed files, the affected tests with the helpers they
# reach, and the JetStream consumers and stored-message readers of the changed code, and judges six
# rows: path, dependency, schema, boundary, clock and engine. It writes <out>/architecture.json,
# whose bytes the same inputs repeat, and <out>/logs/ with every command's output and exit status;
# <out>/run-times.txt holds how long each took. --base is the merge base with main and --head the
# pull request's head, both full commits or any name git rev-parse reads; --out names a new or
# empty directory. scripts/e2e/docs/envoy-role-proof.md says what each row means and how each
# inventory is read.
#
# It needs a clone whose history holds both commits (a shallow CI checkout holds none but its
# head; a clone made with --filter=blob:none fetches the blobs it lacks), and go, git, tar and
# date on PATH: go builds the inventory from this checkout's lib/role-proof/*.go, runs go list in
# the head's modules (which reads the module proxy or cache for the head's dependencies) and runs
# the head's architecture-check. It starts no NATS, reads no database and reaches no deployed
# service. It reads the head's tree whole, about half a gigabyte, under ${TMPDIR:-/tmp}.
#
# At this head the script has no other command and no other check: first-lease-gate, prepare and
# capture are no commands of it, and roles-v-retention, roles-v-reserve and every id but
# roles-v-architecture are unknown check ids. Each of them, a missing or unreadable input and an
# unknown argument is refused with one line naming it, and exit 2.
#
# Exit 0: every row passed. Exit 1: a row failed, and each finding is printed as
# "<row>: <finding>". Exit 2: refused, or a step the run needs failed, named with its log.
set -euo pipefail

role_proof_root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/role-proof/architecture.sh
. "$role_proof_root/scripts/e2e/lib/role-proof/architecture.sh"

usage() {
  sed -n '2,/^set -euo pipefail$/{/^set -euo/d;s/^# \{0,1\}//;p}' "$0"
}

# role_proof_refuse prints one line that names what the run refused, and exits 2.
role_proof_refuse() {
  printf 'envoy-role-proof: refused: %s\n' "$*" >&2
  exit 2
}

# role_proof_run reads --check and hands every other argument to that check's command.
role_proof_run() {
  local id=''
  local -a rest=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --check)
        [ $# -ge 2 ] || role_proof_refuse "--check takes a check id"
        id=$2
        shift 2
        ;;
      --check=*)
        id=${1#--check=}
        shift
        ;;
      *)
        rest+=("$1")
        shift
        ;;
    esac
  done
  case "$id" in
    roles-v-architecture) role_proof_architecture "${rest[@]}" ;;
    '') role_proof_refuse "run needs --check <id>; the one check of this head is roles-v-architecture" ;;
    *) role_proof_refuse "unknown check id '$id': the one check of this head is roles-v-architecture" ;;
  esac
}

case "${1:-}" in
  run)
    shift
    role_proof_run "$@"
    ;;
  -h | --help) usage ;;
  '') role_proof_refuse "no command: the one command of this head is run --check roles-v-architecture (--help prints the usage)" ;;
  *) role_proof_refuse "unknown command '$1': the one command of this head is run --check roles-v-architecture" ;;
esac
