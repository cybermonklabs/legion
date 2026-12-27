#!/usr/bin/env bash
set -euo pipefail

role_proof_root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/role-proof/notice-meaning.sh
. "$role_proof_root/scripts/e2e/lib/role-proof/notice-meaning.sh"

usage() {
  cat <<'EOF'
The proof of what a dropped role message's letter says: a capture of the letters the listener
relays, and the check of a semantic reader's report on them, with the code of both under
scripts/e2e/lib/role-proof/.

  bash scripts/e2e/envoy-role-proof.sh capture --kind notice-meaning \
    --head <commit> --out <capture directory>
  bash scripts/e2e/envoy-role-proof.sh run --check roles-v-notice-meaning --head <commit> \
    --capture <capture directory> --semantic-report <file> --out <directory>

capture --kind notice-meaning (lib/role-proof/notice-meaning.sh) builds natsd, the unmodified
listener, cmd/role-notice-probe and two control builds of the probe (lost-as-expiry.patch,
read-state-ignored.patch, each over a scratch copy of internal/rolenotice) from --head's
packages/envoy, starts an isolated NATS and the listener, registers the sender session for
consumer delivery, has each probe store the production builder's dead letter of every case of
--head's lib/role-proof/notice-meaning-cases.json on the sender's agent subject under a complete
notice id, and keeps what the listener relays to the session. It writes manifest.json,
reader-input.json, hashes.json, cases/, deliveries/, facts/, patches/ and logs/ to the capture
directory, which must be new or empty. A semantic reader that the caller commissions then judges
reader-input.json, given with hashes.json, whose head and hashes its report copies, and nothing
else of the capture, and writes the semantic report; run --check roles-v-notice-meaning checks
the capture against --head's notice-meaning-cases.json and that report against the capture: its
bindings, its rows, its quotes and the verdicts the manifest's private map calls for, judging no
English itself, and writes <out>/notice-meaning.json and <out>/logs/. The documentation's "The
semantic report" says the report's format.

Both need a clone whose history holds the head they name (a shallow CI checkout holds none but its
own head; a clone made with --filter=blob:none fetches the blobs it lacks), and git, jq, sha256sum
and date on PATH. The capture also needs go, tar, curl and od, which it uses to build the head's
packages/envoy binaries and to read the module proxy or cache for their dependencies, and two free
loopback ports the kernel chooses. It starts its own natsd and listener, with no Postgres, no
deployed service, no role service and no lease. The check starts nothing.

The script has no other command, no other kind of capture and no other check. Any other command,
kind or check id, a missing or unreadable input and an unknown argument is refused with one line
naming it, and exit 2.

Exit 0: every row passed, or the capture is complete (a capture is never a pass of a check).
Exit 1: a row or a capture check failed, and each finding is printed as "<row>: <finding>".
Exit 2: refused, or a step the run needs failed, named with its log.
EOF
}

role_proof_refuse() {
  printf 'envoy-role-proof: refused: %s\n' "$*" >&2
  exit 2
}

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
    roles-v-notice-meaning) role_proof_notice_meaning "${rest[@]}" ;;
    '') role_proof_refuse "run needs --check roles-v-notice-meaning, the one check of this head" ;;
    *) role_proof_refuse "unknown check id '$id': the one check of this head is roles-v-notice-meaning" ;;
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
