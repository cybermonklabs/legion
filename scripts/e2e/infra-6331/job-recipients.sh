#!/usr/bin/env bash
# Runs in a build Job at the checkout under test (the working directory is the repository root).
# job-recipients.sh   c-write-recipients (INFRA-6331) in one Job: the check arm and its seven controls.
#
# 1. Fetches the dispatch command of the release before the change: pi-envoy-v21.118.1, the last
#    pi-envoy release before INFRA-6331's PR #7574 (ba3eaa44, 2026-12-11) added write_recipients;
#    pi-envoy-v21.119.0 is the first that holds it. Pinned by sha256.
# 2. bun install; the two command mutants (recipients/mutate-cli.py).
# 3. envoy-dispatch and its five server mutants, and natsd (recipients/build-server.sh).
# 4. recipients/arms.sh: each arm on its own database of the Job's PostgreSQL sidecar, its own natsd,
#    the checkout's fake Envoy (packages/dispatch/e2e/fake-envoy.ts) and its envoy-dispatch.
# Writes /work/out/recipients/: head.txt, binaries.sha256, the mutants' diffs, arms-summary.txt and
# one arm-<name>/ per arm (run.log, observations.json, exchanges.json, records.jsonl, help-*.txt, logs/).
# Exit 0 only when the check arm passed and every control raised the finding it plants.
set -euo pipefail
here=/work/tmp/drivers
ev=/work/out/recipients
mkdir -p "$ev"
root=$PWD
printf 'c-write-recipients checkout %s tree %s at %s\n' "$(git rev-parse HEAD)" "$(git write-tree)" "$(date -u +%FT%TZ)" | tee "$ev/checkout.txt"
scratch=$(mktemp -d)
mkdir -p "$scratch/old"

old_tag=pi-envoy-v21.118.1
old_url=https://github.com/cybermonklabs/legion/releases/download/$old_tag/sjawhar-pi-envoy-21.118.1.tgz
old_sha=a2fcf72c6533534df4956cf84b4e14f24a24de10a0516f1d544b5796a8b83064
curl -fsSL --retry 3 -o "$scratch/old/old-cli.tgz" "$old_url"
printf '%s  %s\n' "$old_sha" "$scratch/old/old-cli.tgz" | sha256sum -c -
tar -xzf "$scratch/old/old-cli.tgz" -C "$scratch/old"
printf '%s %s sha256 %s\n' "$old_tag" "$old_url" "$old_sha" >"$ev/old-cli.txt"

/work/bin/rt-npm-cache bun install --frozen-lockfile
WR_NATS_MODULE=$(cd packages/envoy-client && bun -e 'console.log(Bun.resolveSync("@nats-io/transport-node", process.cwd()))')
export WR_NATS_MODULE
echo "nats module $WR_NATS_MODULE" | tee -a "$ev/checkout.txt"

cp -a packages/envoy-client packages/wr-mut-cli-nobody
cp -a packages/envoy-client packages/wr-mut-cli-help
cp -a packages/contracts packages/wr-mut-contracts
python3 -I "$here/recipients/mutate-cli.py" | tee "$ev/cli-mutants.txt"
for d in wr-mut-cli-nobody wr-mut-contracts wr-mut-cli-help; do
  src=envoy-client
  [ "$d" != wr-mut-contracts ] || src=contracts
  diff -ru --exclude=node_modules "packages/$src" "packages/$d" >>"$ev/cli-mutants.diff" || true
done

RECEIVER_BIN_ROOT="$scratch/out" bash "$here/recipients/build-server.sh" 2>&1 | tee "$ev/build.log"
cp "$scratch/out/head.txt" "$scratch/out/binaries.sha256" "$scratch/out/source.sha256" "$ev/"
mkdir -p "$ev/server-mutants"
cp "$scratch/out/mut/"*.diff "$ev/server-mutants/"

rc=0
W="$scratch" COMBINED_ROOT="$root" EV="$ev" bash "$here/recipients/arms.sh" || rc=$?
echo "== arms-summary.txt"
cat "$ev/arms-summary.txt"
rm -rf packages/wr-mut-cli-nobody packages/wr-mut-cli-help packages/wr-mut-contracts
git diff --exit-code >"$ev/git-diff-after.txt" || { echo "the checkout changed during the run" >&2; rc=1; }
echo "arms exit $rc at $(date -u +%FT%TZ)" | tee -a "$ev/checkout.txt"
exit "$rc"
