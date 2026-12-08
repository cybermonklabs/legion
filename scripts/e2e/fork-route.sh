#!/usr/bin/env bash
# The fork route's proof on the daemon's live rig (packages/daemon/internal/daemon/RIG.md), the
# surface of dispatch://INFRA-8112's checks c-controller, c-exact-head-review and
# c-deployment-brief: the daemon's own controller, with this checkout's two plugins and its
# skills, its turns on the model gateway, follows the fork-contribution procedure
# (skills/legion-controller/references/fork-contributions.md) against the real drill pull request
# named by FORK_ROUTE_PR, a scratch Dispatch, and a candidate listener that publishes a fork
# pull request's deliveries on the fork lane (notifications.github.<owner>.<name>.fork.pr.<n>).
# The driver is packages/daemon/internal/daemon/fork_route_live_test.go, which this script builds
# with `-tags e2e` and runs on lib/live-rig.sh's run, one case a run:
#
#   --case controller  TestForkRouteControllerLive, c-controller's rows
#   --case review      TestForkRouteReviewLive, c-exact-head-review's rows
#   --case brief       TestForkRouteBriefLive, c-deployment-brief's rendered brief and its S20
#                      variants
#
# The manifest fork-route-rows.txt lists every row part, its mode and prerequisites.
# rows.txt is the result: one PASS, FAIL, WAIT, READ-ONLY or NOT SELECTED for each part.
# A live sibling's PASS never passes a read-only part; the wrapper's PASS line is no row result.
# github-answers.jsonl keeps the harness's answers, controller-journal/ the controller's journals,
# and write-calls.jsonl the gated client's metadata, with no credential or body.
# FORK_ROUTE_ROWS selects row ids by regular expression and selects all their parts.
# A zero-match selector or an omitted prerequisite row exits 2 before the rig or any drill write.
# A driver panic, timeout or other unmarked exit 2 is a proof failure (exit 1), after teardown.
# A selection without live work skips mutable setup and credentialWrite.
#
# The run reads GitHub through two read grants and writes through the broker, so it is started
# inside the read grants, as c-controller says, each narrowed to one repository (a run of
# agent-secrets narrows to one account):
#
#   export FORK_ROUTE_FORK_REPO='theorem-labs/legion' \
#     FORK_ROUTE_BASE='drill/infra-8112-base' FORK_ROUTE_PR='<drill PR number>'
#   agent-secrets GITHUB_READ=FORK_ROUTE_READ_FORK --target "$FORK_ROUTE_FORK_REPO" --ttl 12h \
#       --reason 'INFRA-8112: the fork-route proof reads the drill fork' -- \
#     agent-secrets GITHUB_READ --target cybermonklabs/legion --ttl 12h \
#       --reason 'INFRA-8112: the fork-route proof reads the drill repository' -- \
#     env LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" LEGION_OMP_PATH="$LEGION_OMP_PATH" \
#       LEGION_E2E_MODEL_KEY_FILE=/var/run/model-gateway-key/key \
#       LEGION_E2E_LISTENER_BIN=<candidate listener> \
#       bash scripts/e2e/fork-route.sh --case controller
#
# The two placeholders (GITHUB_READ and FORK_ROUTE_READ_FORK) go into the controller's gh
# directories, its LEGION_GH_OWNERS_DIR, so its `gh`, the `legion gh` wrapper, reads through the
# airlock of the read grant and its relay journals each read under LEGION_GH_JOURNAL_UNIT; its
# writes are its own `agent-secrets GITHUB_WRITE --target cybermonklabs/legion` runs, and no
# write-capable token is in its gh directories. This script moves the read grant's airlock
# (HTTPS_PROXY, NO_PROXY and SSL_CERT_FILE) to FORK_ROUTE_GH_PROXY, FORK_ROUTE_GH_NO_PROXY and
# FORK_ROUTE_GH_CA, which the driver hands the controller's pane alone, and takes the git pairs
# the two runs added out of the environment, so no other program of the run reaches a host
# through the airlock. The harness's own writes, which a row names (a drill head pushed, a title
# edited, a pull request opened or closed, a run approved, cancelled or deleted), are each a run
# of `agent-secrets GITHUB_WRITE --target <repository>`, and a row's other reads of an account's
# installations a run of `agent-secrets GITHUB_ADMIN_READ --target cybermonklabs`. Each branch the
# harness pushes for a drill pull request of its own is deleted by its exact name when its row
# ends, whatever its end, and any still held at the teardown, through the same GITHUB_WRITE path;
# it deletes neither the required drill base nor the head branch read from the drill pull request.
# Asking for --ttl 12h does not start a fresh 12-hour span: the broker can reuse an existing
# matching grant with its original expiry. Before a long case, inspect the relevant grants'
# real expires_at in `agent-secrets self --json`. `agent-secrets status <request_id> --json`
# also gives decided_at and lifetime_seconds, even after expiry.
# Select a grant whose remaining lifetime covers the run, or split the case with FORK_ROUTE_ROWS.
# A different signed TTL selects a distinct grant without revoking the old one, but a later
# request can reuse that grant too: inspect its expiry each time.
# A 407 from the read grant's airlock stops the run with one failure and its time.
#
# Around the steps, lib/live-rig.sh's checks: prerequisites (the model is the gateway's),
# candidate-listener (the listener a build Job built from a candidate commit, and the grants),
# driver, proof and, after the driver exits, teardown. A run that passes ends with the line
#   fork route <case> e2e: PASS in <n>s (evidence: <dir>)
# and every other run with `fork route <case> e2e: FAIL at <check> after <n>s (evidence: <dir>)`.
#
# Run it from a clone of the head under $TMPDIR on a Linux host with go, git, jj 0.38 or later,
# awk, tar, python3, bun (after `bun install --frozen-lockfile` at the checkout's root), jq, curl
# and agent-secrets, with these inputs:
#   LEGION_TEST_PG_DSN          required: the PostgreSQL the daemon migrates and runs on, on a
#                               loopback host, never the sessions database.
#   LEGION_OMP_PATH             required: the Oh My Pi every pane runs, an executable.
#   LEGION_E2E_MODEL_KEY_FILE   required (or LEGION_E2E_MODEL_KEY_COMMAND): the model gateway's
#                               key, at LEGION_E2E_MODEL_BASE_URL (ANTHROPIC_BASE_URL when unset):
#                               the controller follows a procedure, which no stand-in can.
#   LEGION_E2E_LISTENER_BIN     required: the candidate listener, a build Job's build of a commit
#                               that carries the fork lane.
#   GITHUB_READ, FORK_ROUTE_READ_FORK, HTTPS_PROXY, SSL_CERT_FILE
#                               the two read grants' runs above give them.
#   FORK_ROUTE_FORK_REPO        required: theorem-labs/legion, the owned drill fork.
#   FORK_ROUTE_BASE             required: an owned drill/infra-8112-* base branch.
#   FORK_ROUTE_PR               required: the drill pull request's positive number; its head
#                               branch is read from GitHub, not configured separately.
#   FORK_ROUTE_ROWS             optional regular expression over row ids; validated before setup.
#   FORK_ROUTE_BRIEF_FILE       case brief alone, required: the second pull request's
#                               legion/instructions/infra.md at its head, a file.
#   FORK_ROUTE_BRIEF_HEAD       case brief alone, required: that pull request's full head SHA.
#   FORK_ROUTE_TICK             the controller's tick interval (default 8m); rows S59, S65, S66
#                               and S69 restart the daemon with a tick of their own and set it
#                               back, and S59 and S67 to S69 build this checkout's legion with
#                               -tags e2e_forkruns_stub, whose fork-runs alone reads a stub.
#   FORK_ROUTE_OWNER_WAIT       how long a row waits for the owner's review on GitHub, which the
#                               implementer asks for through the architect (default none: such a
#                               row waits).
#   FORK_ROUTE_S17B_PR          optional existing owned drill PR by sjawhar-agent[bot].
#                               Otherwise S17b opens one through GITHUB_APP_SJAWHAR_AGENT.
#   FORK_ROUTE_BASE_PUSHES      optional FILE PATH holding a JSON map of drill bases to recorded
#                               sha and pushed_at; supplies denial_at, never a git committer date.
#   FORK_ROUTE_NOENTRY_BASE     S28's drill base without the fork entry.
#   FORK_ROUTE_READER           S35's unchanged canonical reader file.
#   FORK_ROUTE_READER_INPUT     S35's census JSON for that reader.
#   FORK_ROUTE_FAILURE_FILE     S36b's JSON path-to-content map for a failing selected-test head.
#   FORK_ROUTE_S7_PR            optional frozen PR to search for a real held run at its current
#                               open fork head from before native denial reached its actual base.
#   FORK_ROUTE_S8_PR            required for S8's clock proof: the frozen open fork PR whose real
#                               held run is captured unchanged for +29-day and +31-day reference
#                               clocks in two real controller turns. All request/journal times
#                               stay real; the LIVE S8 row still reports WAIT, never PASS.
#   FORK_ROUTE_S8_EXPIRED_FIXTURE
#                               optional manifest of real captured API, HTML annotation and PR
#                               census files, with source digests, for the separate GitHub-expired
#                               failure case. docs/fork-route.md defines its fields. HTML is data only.
#                               Neither case enters the GitHub write scope. Missing fixtures WAIT.
#   FORK_ROUTE_EVIDENCE_DIR     the evidence directory, kept and printed (default a fresh one
#                               under TMPDIR).
#   LIVE_RIG_TEST_TIMEOUT       the driver's -test.timeout (default 11h30m, not a grant lifetime).
#   LIVE_RIG_DRIVER, LIVE_RIG_DRIVER_COMMIT
#                               a driver a build Job built from this checkout's commit, and that
#                               commit, where the pod's memory holds no compile of the daemon
#                               package (lib/live-rig.sh, the driver check).
#   LEGION_E2E_NATS_BIN         the nats-server to run (lib/live-rig.sh installs its pin when
#                               unset).
# Any other argument is refused with exit 2.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# The scratch Dispatch the driver starts is built from the checkout this names: the driver runs
# from the caller's directory, where testbuild finds no checkout of its own.
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"


fork_route_case=''
while [ $# -gt 0 ]; do
  case "$1" in
    --case)
      case "${2:-}" in
        controller | review | brief) fork_route_case=$2 ;;
        *) refuse "--case takes controller, review or brief, not '${2:-}'" ;;
      esac
      shift 2
      ;;
    *) refuse "unknown argument '$1': this script takes --case controller, --case review or --case brief" ;;
  esac
done
[ -n "$fork_route_case" ] || refuse "name the case: --case controller, --case review or --case brief"

[ "${FORK_ROUTE_FORK_REPO:-}" = theorem-labs/legion ] ||
  refuse "FORK_ROUTE_FORK_REPO must be theorem-labs/legion, the owned drill fork"
[[ ${FORK_ROUTE_BASE:-} == drill/infra-8112-* ]] ||
  refuse "FORK_ROUTE_BASE must name an owned drill/infra-8112-* base branch"
[[ ${FORK_ROUTE_PR:-} =~ ^[1-9][0-9]*$ ]] ||
  refuse "FORK_ROUTE_PR is required: name the drill pull request by its positive number"

[ -n "${LEGION_E2E_LISTENER_BIN:-}" ] ||
  refuse "LEGION_E2E_LISTENER_BIN is unset: the proof runs the candidate listener, a build Job's build of a commit that carries the fork lane"
[ -n "${LEGION_E2E_MODEL_KEY_FILE:-}${LEGION_E2E_MODEL_KEY_COMMAND:-}" ] ||
  refuse "name the model gateway's key (LEGION_E2E_MODEL_KEY_FILE, in an issue pod /var/run/model-gateway-key/key): the controller follows a procedure, which no stand-in can"
for program in agent-secrets jq curl; do
  command -v "$program" >/dev/null || refuse "$program is not on PATH: the controller's pane and the harness write through it"
done
for name in GITHUB_READ FORK_ROUTE_READ_FORK; do
  case "${!name:-}" in
    agent-secrets-placeholder-*) ;;
    *) refuse "$name holds no airlock placeholder: start this script inside the two GITHUB_READ runs its header names" ;;
  esac
done
fork_route_proxy=${HTTPS_PROXY:-${https_proxy:-}}
if [ -z "$fork_route_proxy" ] || [ ! -f "${SSL_CERT_FILE:-}" ]; then
  refuse "the read grant's run names no airlock proxy and bundle (HTTPS_PROXY, SSL_CERT_FILE): start this script inside the two GITHUB_READ runs its header names"
fi
if [ "$fork_route_case" = brief ]; then
  if [ ! -s "${FORK_ROUTE_BRIEF_FILE:-}" ]; then
    refuse "case brief reads FORK_ROUTE_BRIEF_FILE, the second pull request's legion/instructions/infra.md at its head, and '${FORK_ROUTE_BRIEF_FILE:-}' is no such file"
  fi
  [[ ${FORK_ROUTE_BRIEF_HEAD:-} =~ ^[0-9a-f]{40}$ ]] ||
    refuse "case brief records FORK_ROUTE_BRIEF_HEAD, the second pull request's full head SHA, and '${FORK_ROUTE_BRIEF_HEAD:-}' is none"
fi

# The read grant's airlock goes to the controller's pane alone, under names of the driver's own,
# and out of every other program's environment: the builds, the fetches and the panes of the run
# reach their hosts directly, as without the grant.
export FORK_ROUTE_GH_PROXY="$fork_route_proxy" FORK_ROUTE_GH_CA="$SSL_CERT_FILE"
export FORK_ROUTE_GH_NO_PROXY="${NO_PROXY:-${no_proxy:-}}"
unset HTTPS_PROXY https_proxy NO_PROXY no_proxy SSL_CERT_FILE GIT_SSL_CAINFO GH_TOKEN GITHUB_TOKEN
# Each run of agent-secrets appends its git pairs after the ones it inherits, its proxies first
# (`http.<url>.proxy`), then its credential helpers; the pairs from the first such proxy on are the
# two runs', and go.
fork_route_pairs=${GIT_CONFIG_COUNT:-0}
fork_route_keep=$fork_route_pairs
for ((i = 0; i < fork_route_pairs; i++)); do
  fork_route_key=GIT_CONFIG_KEY_$i
  if [[ ${!fork_route_key:-} == http.*.proxy ]]; then
    fork_route_keep=$i
    break
  fi
done
for ((i = fork_route_keep; i < fork_route_pairs; i++)); do
  unset "GIT_CONFIG_KEY_$i" "GIT_CONFIG_VALUE_$i"
done
if [ "$fork_route_keep" -eq 0 ]; then
  unset GIT_CONFIG_COUNT
else
  export GIT_CONFIG_COUNT="$fork_route_keep"
fi

export LIVE_RIG_TEST_TIMEOUT="${LIVE_RIG_TEST_TIMEOUT:-11h30m}"

live_rig_proof "fork route $fork_route_case" "fork-route-$fork_route_case" "^TestForkRoute${fork_route_case^}Live\$" "${FORK_ROUTE_EVIDENCE_DIR:-}" pass gateway
