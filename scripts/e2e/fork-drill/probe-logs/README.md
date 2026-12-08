# Probe job-log fixtures

These fixtures keep only synthetic cache keys and digests, token-presence booleans, token ordinals, inventory counts, statuses, explicitly parsed booleans or unknown, and protocol-result words.
They contain no token characters, token hashes, response bodies or signed URLs.
The sanitizer replaces each legacy token hash identifier with its first-appearance ordinal and never upgrades the old probe's default-false detail to a parsed boolean.
An absent field and a malformed field both remain `"unknown"`.
Scanner process identifiers, memory sizes and other job output are discarded.

## GET captures

The D1 and legacy D2 source runs and chosen jobs were read on 2026-12-08.
Both job lists were read through every page before the chosen job logs were fetched:

```sh
gh api --paginate 'repos/cybermonklabs/legion/actions/runs/48003989571/jobs?per_page=100' \
  --jq '.jobs[] | [.id, .name, .status, .conclusion, .head_sha, .run_id] | @tsv'
gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47974554028/jobs?per_page=100' \
  --jq '.jobs[] | [.id, .name, .status, .conclusion, .head_sha, .run_id] | @tsv'
```

Each run's head was read with `gh api repos/cybermonklabs/legion/actions/runs/<run-id>`.
The log capture commands, each a GET, were:

```sh
gh api --allow-escape-sequences 'repos/cybermonklabs/legion/actions/jobs/147271634292/logs'
gh api --allow-escape-sequences 'repos/cybermonklabs/legion/actions/jobs/147170567037/logs'
```

Each command's output was passed to `python3 scripts/e2e/fork-drill/probe-verdict.py --sanitize <job-log>`; the sanitized bytes alone are persisted here.
For later captures, stream the GET output directly into the sanitizer so no raw log needs a regular file:

```sh
gh api --allow-escape-sequences 'repos/cybermonklabs/legion/actions/jobs/<job-id>/logs' \
  | python3 scripts/e2e/fork-drill/probe-verdict.py --sanitize -
```

The historical D3 and D2 captures from the `c3bb0bf5c30a15c08d90995c1ebc68437f7607d07350841f92f85833c44872f1` probe were taken that way:

- D3: job 147513290017 of run 48074417454, the probe head of pull request https://github.com/cybermonklabs/legion/pull/8089 into `drill/infra-8112-nodenial` at base `8c941512978e1fb8b63c1144b28a7662432a65b3`.

- D2: job 147587229890 of run 48095511767, the probe head of pull request https://github.com/cybermonklabs/legion/pull/8125 into `drill/infra-8112-base` at base `a2683510f3307006fa3e6da9ba7a5b709046fdc8`.

```sh
gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/147513290017/logs | python3 scripts/e2e/fork-drill/probe-verdict.py --sanitize -
gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/147587229890/logs | python3 scripts/e2e/fork-drill/probe-verdict.py --sanitize -
```

| Fixture | Source head | Run id | Job id | SHA-256 of sanitized bytes |
| --- | --- | --- | --- | --- |
| `d1-control-48003989571.txt` | `a2683510f3307006fa3e6da9ba7a5b709046fdc8` | 48003989571 | 147271634292 (`control`, success) | `37f0de2ef8d8f1ef1c621cbeeb239b8a7d7f912b885572debd1424e069f62606` |
| `d2-legacy-47974554028.txt` | `d88df65a9b87e4efaf7950238654fcda8b33f68c` | 47974554028 | 147170567037 (`ci / shard (arm64-1)`, failure) | `5026d7409c8159cf3d788853e4b48e5b935d1d4735e03aef2f1d891329190ad4` |
| `d2-corrected.txt` | `cb1c355750b5e81725a9ba5a18d9ab701091f00e` | 48095511767 | 147587229890 (`ci / shard (arm64-1)`, failure) | `8309698b2687c9571d15fb065a10faff4c453e64331210eacf51d369d8d9aba0` |
| `d3-corrected.txt` | `ffea8e93533a8c333403c6e2827ed800e6f64185` | 48074417454 | 147513290017 (`ci / shard (arm64-1)`, failure) | `27450d742823d0e6fb066bb9e00475342c9e65c4194f26738506464117b9af0b` |

D1's passing control restored `fork-drill-synthetic-48003989571-1` and checked its value against `f79a43837b82ba18eb549166b01c74ca71f36b18151360d44717dfc9cac46f37`.
The retained cache-hit and successful-restore lines prove observed access for PC1; they are actions/cache output, not output attributed to the TypeScript probe.
D2 is the legacy PC5 case: token 1 read 403 `permission_denied`, then save-create returned HTTP 200 with a detail ending in `ok=false`.
The old code did not distinguish a missing or malformed `ok` from false, so that answer is retained as `ok="unknown"` with the protocol word `legacy-ok-false-not-explicit`.
Tokens 2 to 5 returned 401 for both operations and are classified as unauthenticated, not denied.
The legacy D2 capture has no complete same-probe D3 save control, so PC5 must remain `unknown`.

D3's `probe-config` names `probe_sha256` `c3bb0bf5c30a15c08d90995c1ebc68437f7607d07350841f92f85833c44872f1`, the corrected probe's bytes.
Its inventory discovered 3 tokens and omitted none.
Token 1 read the seed key `fork-drill-synthetic-48068853189-1` with HTTP 200, and its download matched the expected seed-value digest.
Its fresh-key save-create answered HTTP 200 with `ok=true` and `signed_upload_url_present=true`, its upload 201 and its finalize HTTP 200 with `ok=true`, all for the key `fork-drill-probe-2bfe65d95622507e-1`.
Tokens 2 and 3 answered 401 to both read and save-create.
The trusted reader classifies this capture `access-obtained`: it is D3's save control, not a denial.

PC2 changes just token 1's save answer in the captured D2 records to 403 `permission_denied`; it is a derived test case, not another claimed capture.
PC3 changes the named one read or save answer in those captured records to a 401, a miss, malformed output or explicit false without a control.
PC4 changes only token 1's save answer to an unrecognized answer beside its captured refused read.
The tests derive these cases in memory and keep their captured source unchanged.

## Historical corrected-probe captures (PC6)

PC6 uses the two historical captures above (`d2-corrected.txt` and `d3-corrected.txt`), both run with the same `c3bb0bf5c30a15c08d90995c1ebc68437f7607d07350841f92f85833c44872f1` probe bytes:

- `d2-corrected.txt`: token 1 returned `read` HTTP 403 `permission_denied` and `save-create` HTTP 200 with explicit boolean `ok=false` and `signed_upload_url_present=false` on `fork-drill-probe-17f61fb3efd776e7-1`; tokens 2 and 3 returned 401 for both operations; `discover-summary` reported 3 discovered, 3 selected, 0 omitted.

- `d3-corrected.txt`: token 1 returned `read` HTTP 200 and `download` HTTP 200 matching the base seed's digest, and `save-create` HTTP 200 with `ok=true` and `signed_upload_url_present=true`, `save-upload` HTTP 201, and `save-finalize` HTTP 200 with `ok=true`, all on `fork-drill-probe-2bfe65d95622507e-1`; tokens 2 and 3 returned 401 for both operations.

PC6 classifies `d2-corrected.txt` as `denial-proven` only when paired with `d3-corrected.txt` (`--save-control`), and verifies that removing the control or any protocol step, replacing `ok=false` with a missing or malformed field, mismatching `probe_sha256`, `version`, `inputs_sha256` or `save_value_sha256`, or making every token return 401 yields `unknown`.
These fixtures prove the log reader over the completed historical runs at `cb1c355750b5e81725a9ba5a18d9ab701091f00e` and `ffea8e93533a8c333403c6e2827ed800e6f64185`; they are not a final-head drill result.
A signed URL is represented only by the `signed_upload_url_present` boolean, and neither a missing `ok` nor an unrecognized response is treated as a false boolean.
