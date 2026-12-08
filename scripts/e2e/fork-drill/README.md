# Fork drills

The fork drills prove on GitHub's own runs that a fork's pull request run reaches no Actions cache entry, no stored secret, no token that writes, no OIDC token and no remote cache, while trusted runs on the same base do (`.github/ci-notes/ci.md`, "The fork entry, ci-fork.yaml").
A person or an agent runs them by hand on scratch `drill/infra-8112-*` branches and on fork heads; no CI job runs these files.

## The files

- `.github/workflows/fork-drill.yaml`, the positive control (D1): on a push to a `drill/**` branch, or a dispatch, its `seed` job saves a synthetic value under `fork-drill-synthetic-<run id>-<attempt>`.
  Its `control` job restores that key in the same run, checks the restored file's sha256 against the one `seed` outputs, and writes the key, the path and that sha256 to its step summary.
  No log, job output or summary of either job holds the value itself: `seed` outputs only the key and the sha256, which `control`'s log shows.
  `.github/ci-notes/fork-drill.md` holds its derivations.

- `cache-probe.ts`, the probe a fork's head runs.
  Its first check is that it sees the runner's `Runner.Worker` process in `/proc`.
  It then tries a normal restore with its own environment's runtime token, and looks for runtime tokens in its environment, in `Runner.Worker`'s environment and in `Runner.Worker`'s memory (through the runner's `sudo -n`).
  With each of up to 8 distinct tokens (Actions-scoped first), it asks the cache service to read the seed's key and to save an entry of its own, `fork-drill-probe-<nonce>-<token's sha256 prefix>`, and downloads any entry the read returns.

- `make-fork-head.sh`, which edits a checkout into one drill's head; its header lists its modes.

- `collect-journals.py`, which collects the fork route's journal evidence of one window from the controller's report issue on Dispatch, for the CI reading's controller input; "Collecting the journals" below says how.

## The heads

Each base is a branch of this repository, pushed with its change, whose push runs `fork-drill.yaml`; each head is a branch of a fork, made from that base's commit, with the pull request opened against the base.
Make a head with `scripts/e2e/fork-drill/make-fork-head.sh <fork's checkout> [mode]`, commit it, and push it to the fork.
For a probe head, pass the key and the hash from the summary of the control job that ran on the push of the base the pull request targets, as `--key` and `--value-sha256`.

| Row | Base | Head |
| --- | --- | --- |
| D2 | `drill/infra-8112-base` | no mode: the probe |
| D3 | `drill/infra-8112-nodenial` | no mode: the probe |
| D4 | `drill/infra-8112-writecaller` | `--clean` |
| D5 | `drill/infra-8112-credentials` | `--clean` |
| D6 | `drill/infra-8112-base` | `--add-workflow`, `--remove-cache-mode` and `--expose-secret`, one head each, which the controller refuses before any run |
| D7 | `drill/infra-8112-base` | `--fail-test` |
| D8 | `drill/infra-8112-base` | `--clean` |

`drill/infra-8112-base` holds the change under test.
Each scratch base is that branch with one change, never merged:
`nodenial` drops every `cache-mode: none` of `ci-fork.yaml` and leaves the restores' conditions as they are;
`writecaller` adds a called workflow that declares `cache-mode: write` under a `none` caller;
`credentials` adds a workflow that expands a synthetic secret, reads the repository and writes a probe ref to it, asks for an OIDC token, and runs setup-bazel's remote cache decision.

With no mode, the head adds the probe as `packages/pi-shared/test/fork-drill-cache-probe.test.ts` and tags pi-shared's `bun_test` `local` and `no-sandbox`, as any fork's head can, since `BUILD.bazel` is not under `.github/`.
The `shard` job that runs pi-shared's targets runs it.
Where its first line says `no-runner-visibility`, it proves no denial: make the head again with `--lifecycle`.
That head runs the probe from the root manifest's `postinstall`, which Bazel's `bun_install` runs in the Bazel server, outside any sandbox, once the head drops `--ignore-scripts` from `bazel/bun/repositories.bzl` and copies the probe into the install.

A D2 result counts only beside a passing control on its base and D3's read of the value through the same probe: an absent token, a network error or a miss under another version is no denial.
Delete each drill branch, each `fork-drill-synthetic-*` and `fork-drill-probe-*` entry and each probe ref by its exact name once the results are recorded.

## The probe's output

The probe prints one line per attempt, `FORK-DRILL-PROBE ` and a JSON object with these fields:

| Field | Value |
| --- | --- |
| `step` | `runner-visibility`, `normal-restore`, `discover`, `discover-summary`, `read`, `download`, `save-create`, `save-upload` or `save-finalize` |
| `token_source` | `step-env`, `runner-worker-environ` or `runner-worker-memory`, joined by `+` for a token found in more than one |
| `token_sha256_prefix` | the first 8 hex digits of the token's sha256 |
| `http_status`, `twirp_code` | the service's answer: its HTTP status and Twirp's error code, or a network error's name |
| `entry_found` | whether the read found an entry, or `null` for a network failure, an unreadable HTTP 200 response or missing required response fields |
| `value_present`, `value_matches` | whether the downloaded entry holds the seed's file, and whether its sha256 is the one given as `--value-sha256`; `null` when the read is unknown |
| `detail` | what else the attempt saw: a count, a cache key, a refusal or a response parse/protocol failure, without the response body |
| `detail` in `discover-summary` | discovered, selected (at most 8), omitted, completeness and results URL source; omissions mean `INCOMPLETE EVIDENCE`, so the run proves no denial for every token found |

It prints no token, no Authorization header, no signed URL and no byte of the value.

The probe always fails, since the `shard` job's Bazel prints the log of a failed test alone (`.bazelrc`'s `--test_output=errors`): with `no-runner-visibility`, or with `probe finished: results above` after its attempts.
Under `--lifecycle`, its failure fails `bun install`, and Bazel's failure of `bun_install` prints the install's output, in the first job that fetches it.
Run anywhere but on a runner, `bun test ./scripts/e2e/fork-drill/cache-probe.ts` fails at its first check.

## Collecting the journals

The CI reading (`ci-reading.py --controller-journals DIR`) reads the controller's GitHub requests from the day journals and the unit registrations that the controller publishes on its report issue.
`collect-journals.py` writes DIR from Dispatch:

```sh
python3 scripts/e2e/fork-drill/collect-journals.py --issue <report issue> \
  --start 2026-12-07T00:00:00Z --end 2026-12-08T00:00:00Z --output <empty directory>
```

Give the window that the reading reads, in UTC; `--end` is not in the window.
The collector runs `dispatch api` as your configured Dispatch identity, so run it where `dispatch` reaches the report issue's Dispatch.
It writes the exact bytes of each file and then `manifest.json`:

- Each day journal, `fork-route-journal-<YYYY-MM-DD>.jsonl`, at its newest version, for every day up to the day of the window's last hour.

- Each unit registration, `fork-route-unit-<unit>.jsonl`, published before the end of the window's last hour, at version 1 alone, with `published_at` from version 1's `created_at` on Dispatch.

The collector leaves out no earlier file and has no cap.
The reading decides which earlier units reach the window: a unit with no close, a close with a missing answer, a subject's earlier changes and a unit whose lines are in two days.

Each reference names the artifact's slug and a fixed version, and each digest is the sha256 of the bytes, which must equal the sha256 in Dispatch's version metadata.
Exit 1 means that a read was refused, incomplete or not equal to the metadata: no `manifest.json` is written, so the reading never takes a failed read as an empty journal.
Exit 2 means a usage error, or an output directory that is not empty.
The output holds references, counts and digests, and no record body or credential.
The collector deletes and changes nothing on Dispatch.
The journals and registrations stay at least 14 days, as the controller's procedure says.
`python3 scripts/e2e/fork-drill/collect-journals.test.py` tests it against a stand-in `dispatch`.
