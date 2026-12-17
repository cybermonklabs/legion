# Acceptance harness for cybermonklabs/legion#10001 (INFRA-3663 W1-A)

Scratch kept on the branch `INFRA-3663/acc-10001` so the acceptance runs can be repeated on a later
head. Nothing here is meant to merge.

## Files

- `s1.sh`: scenario 1, the acceptance targets with `bazel test --config=ci` under
  `processwrapper-sandbox`, then head's `cmd/listener/ci_lane_test.go` test 1 run on the base tree
  (`--second-ref`), which must fail there.
- `s1b.sh`: `//packages/envoy/cmd/listener:listener_group1_test`, which holds
  `TestThePublishRouteRefusesDispatchAndGitHubLanes` (GROUPS[0]).
- `run.sh`: scenarios 2 (load) and 3 (switch off) in one pod. It starts three `nats-server` 2.15.4
  processes clustered with the auth callout (`../../internal/testnats/cmd/acc10001hub`, which runs
  `natscallout` and admits the listener with `natsgrant.WebhookListener`), the listener build of the
  head (and, for scenario 3, of `--second-ref`), and the replay
  (`../cmd/acc10001-replay`, legion/LINUX-2194.f's webhook-replay with weights, a sent log and head
  variation).
- `s2smoke.sh`, `s2full.sh`: the `--sh` commands, short and full.
- `pairs-17Z.tsv`, `supported.txt`, `mix.jq`: how `../cmd/acc10001-replay/mix-acc10001.json` was
  built from the production listener's identity lines of 2026-12-16T17Z.
- `analyze.jq`: the per-phase CPU, memory and stream figures from `s2-samples.jsonl`.

## Launch

```sh
S=$(mktemp -d)
mkdir -p $S/stage/packages/envoy/internal/testnats/cmd $S/stage/packages/envoy/loadtest/cmd
cp -r packages/envoy/internal/testnats/cmd/acc10001hub $S/stage/packages/envoy/internal/testnats/cmd/
cp -r packages/envoy/loadtest/cmd/acc10001-replay $S/stage/packages/envoy/loadtest/cmd/
cp packages/envoy/loadtest/acc10001/run.sh $S/stage/acc10001-run.sh
tar -czf $S/stage.tar.gz -C $S/stage .
gcloud storage cp $S/stage.tar.gz gs://theorem-build-io/in/infra/acc10001/stage-<stamp>.tar.gz
# --input stage.tar.gz=infra/acc10001/stage-<stamp>.tar.gz#<generation>@<sha256>
legion-remote-test.sh --ref <head> --second-ref <main base> --input ... --project infra \
  --class build-nosandbox --request-limits --cpus 22 --mem 64Gi --work-disk 100Gi --deadline 18000 \
  --artifacts /work/out --sh "$(cat packages/envoy/loadtest/acc10001/s2full.sh)"
```

Run the stage from the PR head the delta touches; `--second-ref` is the head's merge base with main.
