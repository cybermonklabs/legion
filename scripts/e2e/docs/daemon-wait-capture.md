# daemon-wait-capture.sh

Captures the repository-pinned Bun's real `fetch` errors before retry fixtures assign them a meaning.
It changes no daemon or plugin behavior, builds nothing and needs no model credentials, database or external HTTP service.

Run only this hosted row from a branch that contains the script:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=daemon-wait-capture
gh run view <run-id> --repo cybermonklabs/legion
gh run download <run-id> --repo cybermonklabs/legion \
  --name e2e-daemon-wait-capture-<run-id>-<attempt> --dir <evidence-directory>
```

The existing [hosted runner](github-hosted-runner.md) selects this row through `.github/e2e-scripts.json` and uploads its evidence even if the capture fails.
The normal `e2e` label and nightly run also include it.
A successful run ends with `daemon wait capture: PASS`; a selector-only result is not capture evidence.

## Local prerequisites and isolation

The script needs Linux, passwordless `sudo`, `unshare`, `mount`, `ip`, Python 3, GNU `timeout` and the Bun version in `.bun-version`.
Set `TMPDIR` to writable absolute scratch space; on Actions the script uses `RUNNER_TEMP` when `TMPDIR` is unset.
The issue pod cannot create the required namespaces; use the hosted row instead of skipping any cause.

```sh
DAEMON_WAIT_CAPTURE_EVIDENCE_DIR="$TMPDIR/fetch-errors-evidence" \
  bash scripts/e2e/daemon-wait-capture.sh
```

The evidence directory must not already contain `fetch-errors.json`.
When the evidence variable is unset, the script keeps a fresh evidence directory under `TMPDIR`.
Its other scratch directory is removed on exit.

The wrapper creates private network, mount and PID namespaces.
Only loopback is brought up, with no default route, and one explicit unreachable host route is added.
A namespace-local bind mount replaces `/etc/resolv.conf` with a loopback-only resolver.
The resolver, routes and mount never change the host's namespaces.
An empty environment removes proxy settings and credentials, Bun's dotenv loading is disabled, and the PID namespace ends every peer if the capture is killed.
A 60-second process guard bounds the capture; the hosted row allows 30 minutes for the workflow's existing setup too.

## Captured causes

The private [fetch-error driver](lib/capture-daemon-fetch-errors.md) records refused, reset, closed, DNS, routing and timeout causes through the pinned Bun.
Its document gives each stimulus, the distinction between a captured error and an injected alias, and the evidence fields.

## Evidence

Read `fetch-errors.json` for the runtime, observed error shapes, collapsed causes and separately labelled injected aliases.
The timeout rows capture cancellation shapes, not the production five-minute duration or Bun's native idle timeout.
`transcript.txt` keeps the command, runtime, captured cause names and final verdict; the workflow also retains `output.log`.

## Narrow checks

The selector can be checked without starting a hosted run:

```sh
checks=$(mktemp -d "$TMPDIR/daemon-wait-capture-checks.XXXXXXXX")
EVENT=workflow_dispatch REQUESTED=daemon-wait-capture GITHUB_OUTPUT="$checks/selection" \
  bash .github/scripts/select-e2e-proofs.sh
cat "$checks/selection"
bash .github/scripts/select-e2e-proofs.test.sh
bash -n scripts/e2e/daemon-wait-capture.sh
PYTHONPYCACHEPREFIX="$checks/pycache" \
  python3 -m py_compile scripts/e2e/lib/capture-daemon-fetch-errors.py
bash scripts/e2e/daemon-wait-capture.sh --not-an-option
```

The dispatch selector must print `1 proof(s): daemon-wait-capture.sh`, emit only that proof and set `head_worker_image=false`.
The final command is the wrong-input check: it must print usage and exit 2 before privileged setup.
These checks do not replace executing the hosted capture and reading its uploaded JSON.
