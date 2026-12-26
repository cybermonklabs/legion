# Route-cost fixtures

`TestRouteCostReportsRequiredRoutes` reads these files.
Every line of `dispatch.log` is a whole, unedited access line of one real step of the local stack (`stack.sh`) on its synthetic seed, run in a Kubernetes build Job on 2026-12-05.
No production request, document or name is in them.

## The capture

Dispatch was built from the clean public commit `d679cfeb6efb6d31582c7a8b5ec4502cc63be8fd`.
`loadgen` and the listener were built from the same commit with the `loadtest/` files of cybermonklabs/legion#7298 applied.
The Job had 8 CPUs, 25 GiB of memory and the gVisor runtime, with `LOADTEST_GOMAXPROCS=8` and no CPU list; the stack ran under a private `LOADTEST_ROOT` on the Job's own volume.

```sh
export LOADTEST_ROOT=/work/private-stack LOADTEST_SRC=/work/harness LOADTEST_DISPATCH_SRC=/work/base LOADTEST_GOMAXPROCS=8
packages/envoy/loadtest/stack.sh setup
packages/envoy/loadtest/stack.sh start
packages/envoy/loadtest/stack.sh seed
packages/envoy/loadtest/run-step.sh qm-before-1 --events 40 --sessions 1000 --requests 600 \
  --duration 180s --warmup 30s --grace 40s --rng-seed 1 \
  --route-mix packages/envoy/loadtest/routes-conditional.txt
packages/envoy/loadtest/stack.sh loadgen route-cost --step "$LOADTEST_ROOT/runs/qm-before-1" \
  --out "$LOADTEST_ROOT/runs/qm-before-1/route-cost.json"
```

The step was not set aside.
Its load overran the stack: most requests in the window ended in 499 after about 30 s, so these lines are no evidence of a healthy read's latency.
Before the load, priming read each of the step's 2,977 GET-IF readers and URLs twice: the first pass answered 200 every time, the second, with the retained ETag, 304 every time.
No GET-IF read of the window went out without a validator.

The step's files are kept in the deployment's build bucket under `out/<project>/<capture>/qm-before-1/`:

| File | Generation | sha256 |
| --- | --- | --- |
| `dispatch.log` (151,804 lines) | 1796503545139461 | `746c862b0e8bf52fcd87190e81499c9170aec128199628671b65268ab65d979f` |
| `meta.json` | 1796503543701459 | `56f090c1ab200ca94412b74cf794fd47a427c15c7a22b3150f00abdf48eed9db` |
| `conditional-prime.json` | 1796503547281781 | `a79d4abaab3724e7a42fa8b8f131eaec3d7a1373b8ce567904a014077f50cc5b` |
| `route-cost.json` | 1796503548512545 | `6cdc6b889dfafd0a1bca997cb8c1434f1980e520f0a98f1a60a5a8ac04aca4b4` |

## The selection

A script outside the repository selected the lines from the downloaded `dispatch.log`, keeping each in its original order:

- for each of the seven rows of `route-cost`, the first 21 lines whose request started and ended inside the window, the first 2 that started inside it and ended after it, and the first 2 that started before it outside priming (the warm-up);
- for each GET-IF row, also the first 21 validated and the first 3 unvalidated lines of priming, and every unvalidated line of the window (there were none);
- the first 2 references-from lines.

That is 225 of the step's 151,804 lines.
`meta.json` keeps the six fields of the captured `meta.json` the reducer reads (`step`, `window_start`, `window_end`, `dispatch_commit`, `build_commit`, `build_dirty`), with their captured values.

The derived files:

- `priming-meta.json` is `meta.json` with the window moved to priming's own: the first pass's start and the second pass's end, as the captured `conditional-prime.json` records them.
  In that window the GET-IF rows hold priming's real 304s.
- `missing-route.log` is `dispatch.log` without its search lines.
- `cut-mid-line.log` is one captured in-window Inbox line cut right after `elapsed_ms=`, with no newline.
- `expected.json` and `expected-priming.json` are the rows the reducer must give over `dispatch.log` in the two windows.
  The script computed them apart from the reducer: Python's `shlex` for the fields, a request's start as its `time` minus `elapsed_ms`, and the p95 as `sorted(values)[95 * (n - 1) // 100]`.

The test writes its other cases itself and says so: lines of its own at the window's edges with quoted user agents and every status, slow references-from lines, and corrupted copies of a captured line.

## Versions

- Go `go1.27.3 linux/amd64`, uv `0.13.5`, jq `1.7.1`, git `2.39.5`.
- NATS server `v2.15.1`; Postgres `16.2` with pgvector, from `pgserver` `0.1.4`.
- Kernel `4.19.0-gvisor`.
- `routes-conditional.txt` sha256 `36a6d2a718e9bec4ff1657bfbacb378b4be6edebae0812cb49bf4d05691afdc8`.
