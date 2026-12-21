#!/usr/bin/env bash
# Capture the pinned Bun's fetch errors without running a daemon, building code or calling a model.
# Needs Linux, passwordless sudo, util-linux (unshare and mount), iproute2, python3, timeout and Bun.
# TMPDIR (or RUNNER_TEMP on Actions) must name writable absolute scratch space. The capture has a
# 60-second guard; the hosted job allows 30 minutes for its tool and dependency setup.
# DAEMON_WAIT_CAPTURE_EVIDENCE_DIR keeps fetch-errors.json and transcript.txt; unset, a fresh
# directory under TMPDIR is kept. Exit 0 captured every cause, 1 capture/setup failed, 2 bad input.
set +x
set -euo pipefail
umask 077

usage() { printf 'usage: bash scripts/e2e/daemon-wait-capture.sh\n'; }
refuse() { printf 'daemon-wait-capture: %s\n' "$1" >&2; exit 2; }
if [[ $# == 1 && $1 == --help ]]; then usage; exit 0; fi
if (($#)); then usage >&2; exit 2; fi
[[ $(uname -s) == Linux ]] || refuse 'Linux network namespaces are required'
export TMPDIR=${TMPDIR:-${RUNNER_TEMP:-}}
[[ $TMPDIR == /* && -d $TMPDIR && -w $TMPDIR ]] || refuse 'set TMPDIR to writable absolute scratch space'
for tool in sudo unshare mount ip python3 timeout bun; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done
sudo -n true || refuse 'passwordless sudo is required; use the hosted capture row'

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
bun_bin=$(command -v bun)
evidence=${DAEMON_WAIT_CAPTURE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR%/}/daemon-wait-capture-evidence.XXXXXXXX")}
[[ $evidence == /* ]] || refuse 'DAEMON_WAIT_CAPTURE_EVIDENCE_DIR must be absolute'
mkdir -p -- "$evidence"
[[ ! -e $evidence/fetch-errors.json ]] || refuse 'the evidence directory already contains fetch-errors.json; use a fresh directory'
work=$(mktemp -d "${TMPDIR%/}/daemon-wait-capture.XXXXXXXX")
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
transcript_to "$evidence/transcript.txt"
cleanup() {
  local status=$?
  trap - EXIT
  rm -rf -- "$work" || status=1
  run_verdict "$status" 'daemon wait capture: PASS' 'daemon wait capture: FAIL'
}
trap cleanup EXIT
printf 'command: bash scripts/e2e/daemon-wait-capture.sh\n'
printf 'nameserver 127.0.0.1\noptions attempts:1 timeout:1\n' >"$work/resolv.conf"

# A private mount table keeps the resolver replacement off the host. The PID namespace ends
# every peer even if the capture is killed; the empty environment excludes proxies and secrets.
sudo -n env -i PATH="$PATH" HOME="$work" TMPDIR="$work" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 PYTHONDONTWRITEBYTECODE=1 \
  unshare --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  bash --noprofile --norc -s -- "$root" "$work" "$evidence" "$bun_bin" <<'NAMESPACE'
set -euo pipefail
root=$1
work=$2
evidence=$3
bun_bin=$4
ip link set lo up
ip route add unreachable 192.0.2.1/32
mount --bind "$work/resolv.conf" /etc/resolv.conf
cd -- "$work"
timeout --signal=TERM --kill-after=5s 60s \
  python3 "$root/scripts/e2e/lib/capture-daemon-fetch-errors.py" "$bun_bin" "$evidence/fetch-errors.json" "$root/.bun-version"
NAMESPACE
run_end
