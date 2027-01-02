# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets here, tmp, ns, fake, replay_fast_sleep and pod_dsn_env, and its tenfold_seed_setup sets envimg, oldimg, incluster_args, mix_args and seed_fake_args

part_image_tenfold_seed() {

local envimg oldimg mix_args incluster_args seed_fake_args image=$tmp/loadtest-image
tenfold_seed_setup
loadtest_image_tree "$image" || fail "could not lay out the files of docker/loadtest.Dockerfile in $image"
(
  source "$image/usr/local/bin/cluster.sh"
  [ -n "$COPY_READY_GRAPHS_SQL" ] && [ -n "$COPY_READY_OWED_SQL" ] && [ -n "$COPY_READY_RESIDENCY_SQL" ] && [ -n "$COPY_READY_SEARCH_SQL" ] &&
    [ -s "$image/usr/local/bin/readiness-retirement.sql" ]
) || fail "the image's file list omits a readiness query the shell and Go gates share"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-image-tenfold-seed FAKE_FAST_SLEEP="15 $replay_fast_sleep" FAKE_COPY_SOURCE=seed
export "${pod_dsn_env[@]}"
run_cluster_at "$image/usr/local/bin/cluster.sh" tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed, run from the loadtest image's files alone, exited $RC: $(tail -n 3 "$tmp/out")"
grep -qF -- '-c -- the commit-time trigger of loadgen trigger-sql' "$fake/kubectl.log" ||
  fail "tenfold --seed, run from the loadtest image's files alone, did not install loadgen trigger-sql's commit trigger"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed, run from the loadtest image's files alone, did not run down (the lock is still there)"
pass "tenfold --seed, run from the files docker/loadtest.Dockerfile copies into the image alone, resets the copy with loadgen trigger-sql's commit trigger and runs to its end"
}

part_image_open_docs() {

# shellcheck disable=SC2034 # tenfold_seed_setup requires caller-local envimg and oldimg
local envimg oldimg mix_args incluster_args seed_fake_args image=$tmp/loadtest-image self run_dir
local manifest=$here/../replay-2026-10-26.json
tenfold_seed_setup
loadtest_image_tree "$image" || fail "could not lay out the files of docker/loadtest.Dockerfile in $image"
self=$image/usr/local/bin/cluster.sh
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-image-open-docs FAKE_FAST_SLEEP="1 10 $replay_fast_sleep"
run_cluster_at "$self" up "${incluster_args[@]}"
((RC == 0)) || fail "up, run from the loadtest image's files alone, exited $RC: $(tail -n 3 "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
run_cluster_at "$self" seed --namespace "$ns"
((RC == 0)) || fail "seed, run from the loadtest image's files alone, exited $RC: $(tail -n 3 "$tmp/out")"

run_cluster_at "$self" open-docs --namespace "$ns" od --multiple 2 --warmup 1m --duration 2m
((RC == 0)) || fail "open-docs, run from the loadtest image's files alone, exited $RC: $(tail -n 3 "$tmp/out")"
grep -qF "loadgen open-docs held 2 × the 35 documents of the reading \`open-docs-2026-11-30.json (embedded)\`" "$run_dir/steps/od/REPORT.md" ||
  fail "open-docs' REPORT.md does not set the drive against the 35 documents of the reading loadgen carries: $(sed -n 3p "$run_dir/steps/od/REPORT.md" 2>/dev/null)"
! grep -qF 'drive-x7k2p:/work/open-docs-' "$fake/kubectl.log" ||
  fail "open-docs copied a reading file into the drive's pod: $(grep -F 'drive-x7k2p:/work/open-docs-' "$fake/kubectl.log")"

FAKE_DRIVE_UNTIL_TERM=1 run_cluster_at "$self" step --namespace "$ns" odb 1 --duration 1m --open-docs 1
((RC == 0)) || fail "step --open-docs 1, run from the loadtest image's files alone, exited $RC: $(tail -n 3 "$tmp/out")"
{ grep -q '^step-odb ' "$fake/runner-starts" && [ ! -e "$run_dir/steps/odb/step-failed.json" ]; } ||
  fail "step --open-docs 1, run from the loadtest image's files alone, sent no load or failed: $(cat "$run_dir/steps/odb/step-failed.json" 2>/dev/null)"

run_cluster_at "$self" replay-prepare --namespace "$ns"
{ ((RC != 0)) && grep -qF 'part linux-replay-2026-10-26.tar.zst.part00: the download of dispatch://INFRA-639/artifact/linux-replay-2026-10-26-tar-zst-part00 version 2 failed' "$tmp/out"; } ||
  fail "replay-prepare with no --manifest, run from the loadtest image's files alone, did not go on from replay-2026-10-26.json to the download of its first part: exit $RC: $(tail -n 3 "$tmp/out")"
cmp -s -- "$manifest" "$run_dir/replay-manifest.json" ||
  fail "replay-prepare with no --manifest did not keep the committed replay-2026-10-26.json as the run's replay-manifest.json"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$self"
  NS=$ns
  set_run "${run_dir##*/}"
  replay_codepaths "$run_dir/steps/od" 0
)
{ grep -qF -- "- The replay does not reproduce production's reads." "$run_dir/replay-residual.md" &&
  grep -qF -- '- Anchors by placement rule (seed check): 3449 on the logged quote, 775 on a sentence in the logged block, 6130 on the nearest surviving block' "$run_dir/replay-residual.md"; } ||
  fail "replay codepaths did not combine loadgen's residual notes with the embedded manifest's seed check"

set +e
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$self"
  # shellcheck disable=SC2034 # runner_put requires cluster.sh's NS global
  NS=$ns
  set_run "${run_dir##*/}"
  runner_put "$tmp/absent-input.json" /work/absent-input.json
) >"$tmp/out" 2>&1
RC=$?
set -e
{ ((RC != 0)) && grep -qF "absent-input.json doesn't exist in local filesystem" "$tmp/out" &&
  grep -qF "kubectl cp of $tmp/absent-input.json into the runner failed" "$tmp/out"; } ||
  fail "copying an absent input into the runner did not fail as kubectl cp does: exit $RC: $(cat "$tmp/out")"

run_cluster_at "$self" down --namespace "$ns"
((RC == 0)) || fail "down, run from the loadtest image's files alone, exited $RC: $(tail -n 3 "$tmp/out")"
pass "open-docs, step --open-docs and replay-prepare with its default manifest, run in-cluster from the files docker/loadtest.Dockerfile copies into the image alone, hold the reading and read the replay manifest loadgen carries"
}
