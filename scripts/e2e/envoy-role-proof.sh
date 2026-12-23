#!/usr/bin/env bash
# The shared proof runner of the role-change checks: one entry, whose commands each run one
# check's proof, with each command's code under scripts/e2e/lib/role-proof/.
#
#   bash scripts/e2e/envoy-role-proof.sh run --check roles-v-architecture \
#     --base <commit> --head <commit> --out <directory> [--base-cache <directory>]
#   bash scripts/e2e/envoy-role-proof.sh capture --kind notice-meaning \
#     --head <commit> --out <capture directory>
#   bash scripts/e2e/envoy-role-proof.sh run --check roles-v-notice-meaning --head <commit> \
#     --capture <capture directory> --semantic-report <file> --out <directory>
#
# run --check roles-v-architecture runs RoleChangeArchitectureCoverage over the committed range
# from --base to --head, and the existing architecture-check at the head
# (lib/role-proof/architecture.sh). It inventories every changed path with its owning component,
# the Go, TypeScript and wire edges of the changed files, the affected tests with the helpers they
# reach, and the JetStream consumers and stored-message readers of the changed code, and judges six
# rows: path, dependency, schema, boundary, clock and engine. It writes <out>/architecture.json,
# whose bytes the same inputs repeat, and <out>/logs/ with every command's output and exit status;
# <out>/run-times.txt holds how long each took. --base is the commit the head's change was made on
# (for a branch of main, its merge base with main) and --head the pull request's head, both full
# commits or any name git rev-parse reads; --out names a new or empty directory.
# scripts/e2e/docs/envoy-role-proof.md says what each row means and how each inventory is read.
#
# capture --kind notice-meaning (lib/role-proof/notice-meaning.sh) builds natsd, the unmodified
# listener, cmd/role-notice-probe and two control builds of the probe (lost-as-expiry.patch,
# read-state-ignored.patch, each over a scratch copy of internal/rolenotice) from --head's
# packages/envoy, starts an isolated NATS and the listener, registers the sender session for
# consumer delivery, has each probe store the production builder's dead letter of every case of
# --head's lib/role-proof/notice-meaning-cases.json on the sender's agent subject under a complete
# notice id, and keeps what the listener relays to the session. It writes manifest.json,
# reader-input.json, hashes.json, cases/, deliveries/, facts/, patches/ and logs/ to the capture
# directory, which must be new or empty. A semantic reader that the caller commissions then judges
# reader-input.json, given with hashes.json, whose head and hashes its report copies, and nothing
# else of the capture, and writes the semantic report; run --check roles-v-notice-meaning checks
# the capture against --head's notice-meaning-cases.json and that report against the capture: its
# bindings, its rows, its quotes and the verdicts the manifest's private map calls for, judging no
# English itself, and writes <out>/notice-meaning.json and <out>/logs/. The documentation's "The
# semantic report" says the report's format.
#
# It needs a clone whose history holds the commits it names (a shallow CI checkout holds none but
# its head; a clone made with --filter=blob:none fetches the blobs it lacks), and go, git, tar,
# tee, date, find, grep, awk, sort and tail on PATH, with a sort that takes -V, as GNU sort does:
# go builds the inventory from this checkout's lib/role-proof/*.go, runs go list in the head's
# modules (which reads the module proxy or cache for the head's dependencies) and runs the head's
# architecture-check, and builds the capture's binaries from the head's packages/envoy; find,
# grep, awk, sort -V and tail read the go line of each module of the head's tree, to pick the
# toolchain the architecture check runs. A head whose tree holds a test file that needs the
# odatrace tag needs jq and patch(1) too: the selection lists that build, and
# packages/envoy/scripts/forced-order-prepare.sh, which prepares the workspace it loads in at the
# head and at the base, runs them.
# The capture also needs curl, jq, sha256sum and od, two free loopback ports the kernel chooses,
# and starts its own natsd and listener, with no Postgres, no deployed service, no role service
# and no lease; the notice-meaning check needs jq and sha256sum and starts nothing. The
# architecture check starts no NATS, reads no database and reaches no deployed service. It reads
# the head's and the base's trees whole, about 1.1 GB under ${TMPDIR:-/tmp}, and about 1.6 GB at
# its peak, while the base's archive unpacks beside them.
#
# At this head the script has no other command and no other check: first-lease-gate and prepare
# are no commands of it, notice-meaning is the one kind of capture, and roles-v-retention and
# every id but roles-v-architecture and roles-v-notice-meaning are unknown
# check ids. Each of them, a missing or unreadable input and an unknown argument is refused with
# one line naming it, and exit 2.
#
# Exit 0: every row passed, or the capture is complete (a capture is never a pass of a check).
# Exit 1: a row or a capture check failed, and each finding is printed as "<row>: <finding>".
# Exit 2: refused, or a step the run needs failed, named with its log.
set -euo pipefail

role_proof_root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/role-proof/architecture.sh
. "$role_proof_root/scripts/e2e/lib/role-proof/architecture.sh"
# shellcheck source-path=SCRIPTDIR source=lib/role-proof/notice-meaning.sh
. "$role_proof_root/scripts/e2e/lib/role-proof/notice-meaning.sh"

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
    roles-v-notice-meaning) role_proof_notice_meaning "${rest[@]}" ;;
    '') role_proof_refuse "run needs --check <id>; the checks of this head are roles-v-architecture and roles-v-notice-meaning" ;;
    *) role_proof_refuse "unknown check id '$id': the checks of this head are roles-v-architecture and roles-v-notice-meaning" ;;
  esac
}

case "${1:-}" in
  run)
    shift
    role_proof_run "$@"
    ;;
  capture)
    shift
    role_proof_capture "$@"
    ;;
  -h | --help) usage ;;
  '') role_proof_refuse "no command: the commands of this head are run --check <id> and capture --kind notice-meaning (--help prints the usage)" ;;
  *) role_proof_refuse "unknown command '$1': the commands of this head are run --check <id> and capture --kind notice-meaning" ;;
esac
