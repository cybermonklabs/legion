# Fork drills

The fork drills prove on GitHub's own runs that a fork's pull request run reaches no Actions cache entry, no stored secret, no token that writes, no OIDC token and no remote cache, while trusted runs on the same base do (`.github/ci-notes/ci.md`, "The fork entry, ci-fork.yaml").
A person or an agent runs the drills by hand: they push the scratch `drill/infra-8112-*` branches and the fork heads, open the pull requests, and read the runs that GitHub starts for them.
CI runs no drill.
CI runs the tests of this directory's readers instead, as the Bazel `harness_test` targets of `BUILD.bazel` (`collect_journals_test`, `probe_verdict_test` and `trace_metadata_test`), in the `test/test` pattern set of `.github/ci/configurations.json`.

## The files

- `.github/workflows/fork-drill.yaml`, the positive control (D1): on a push to a `drill/**` branch, or a dispatch, its `seed` job saves a synthetic value under `fork-drill-synthetic-<run id>-<attempt>`.
  Its `control` job restores that key in the same run, checks the restored file's sha256 against the one `seed` outputs, and writes the key, the path and that sha256 to its step summary.
  No log, job output or summary of either job holds the value itself: `seed` outputs only the key and the sha256, which `control`'s log shows.
  `.github/ci-notes/fork-drill.md` holds its derivations.

- `cache-probe.ts`, the existing fork-drill probe kept unchanged on this branch while its safe test plan is decided.

- `probe-verdict.py`, the trusted reader of a probe job's log.
  It prints `access-obtained`, `denial-proven` or `unknown`, independently of the probe's intentional failure.
  `probe_verdict_test.py` runs PC1 to PC6 against the sanitized captures described in `probe-logs/README.md`.

- `make-fork-head.sh`, which edits a checkout into one drill's head; its header lists its modes.

- `collect-journals.py`, which collects the fork route's journal evidence of one window from the controller's report issue on Dispatch, for the CI reading's controller input; "Collecting the journals" below says how.

## The heads

Each base is a branch of this repository, pushed with its change, whose push runs `fork-drill.yaml`; each head is a branch of a fork, made from that base's commit, with the pull request opened against the base.
Make a non-probe head with `scripts/e2e/fork-drill/make-fork-head.sh <fork checkout> <mode>`, commit it, and push it to the fork.

| Row | Base | Head |
| --- | --- | --- |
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

D5 records the two OIDC request variables' presence on both runs without asserting either.
A fork run that has either variable is a finding, separate from whether a request issues a token.
It asserts `oidc_issued=false` on the fork and `oidc_issued=true` on the trusted push.
Its remote-cache step is a decision with synthetic inputs, not an access attempt or a positive cache control.

Delete each drill branch, each `fork-drill-synthetic-*` and `fork-drill-probe-*` entry and each probe ref by its exact name once the results are recorded.

## The trusted log reader

`probe-verdict.py` classifies sanitized or raw job logs carrying `FORK-DRILL-PROBE ` JSON lines from a trusted checkout, never trusting a fork's own summary or intentional failure:

```sh
python3 scripts/e2e/fork-drill/probe-verdict.py <D2 job log> --save-control <D3 job log>
```

`probe-verdict.py --sanitize <job log>` retains only synthetic cache keys and digests, token-presence booleans, non-secret token ordinals, inventory counts, HTTP/Twirp statuses, explicitly parsed booleans or `"unknown"`, and protocol-result words.
It prints no token, no Authorization header, no signed URL and no byte of the cached value.

Any observed read or save access wins over incomplete or refused attempts.
For `denial-proven`, the inventory must account for every discovered token, at least one token must be service-accepted, and every accepted token must have read 403 `permission_denied` and a refused save.
A save 403 `permission_denied` is a refusal.
A save HTTP 200 is a refusal only with explicitly parsed boolean `ok=false` and D3's complete same-probe save control.
The reader checks identical probe bytes, cache version, path/restore-key input digest and synthetic upload digest between D2 and D3, and correlates D3's read, matching download and three save steps by ordinal and fresh key.
Seed keys and expected seed-value digests are base-specific and must be checked against each base's D1 control, not made equal across bases.
A token whose read and save both answer 401 is recorded on standard error as unauthenticated and supplies no denial credit.
One 401, an omitted or missing token, a timeout, an unreadable body, a missing save control or an unclassified accepted-token result means `unknown`.
`probe_verdict_test.py` tests PC1 to PC6 against the sanitized historical captures recorded in `probe-logs/README.md`.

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

- Each day journal, `fork-route-journal-<YYYY-MM-DD>.jsonl`, that the report issue lists when the collector reads its list, whatever its day, at its newest version.
  A file published after the window is among them: a unit registered in the window writes its lines to the file of the day it publishes them, which can be any later day.

- Each unit registration, `fork-route-unit-<unit>.jsonl`, published before the end of the window's last hour, at version 1 alone, with `published_at` from version 1's `created_at` on Dispatch.

The collector leaves out no day file, earlier or later than the window, and has no cap.
The reading decides which earlier units reach the window: a unit with no close, a close with a missing answer, a subject's earlier changes and a unit whose lines are in two days.

Each reference names the artifact's slug and a fixed version, and each digest is the sha256 of the bytes, which must equal the sha256 in Dispatch's version metadata.
Exit 1 means that a read was refused, incomplete or not equal to the metadata: no `manifest.json` is written, so the reading never takes a failed read as an empty journal.
Exit 2 means a usage error, or an output directory that is not empty.
The output holds references, counts and digests, and no record body or credential.
The collector deletes and changes nothing on Dispatch.
The journals and registrations stay at least 14 days, as the controller's procedure says.
`python3 -m unittest -v collect_journals_test`, run from `scripts/e2e/fork-drill`, tests it (CJ1 to CJ11) against a stand-in `dispatch`.
