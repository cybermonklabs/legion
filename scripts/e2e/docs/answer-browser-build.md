# answer-browser-build.sh

Tools: `bash`, `bun`, `bunx`, `git`, `go`, `sha256sum`.
Cases: `stopped-answer-browser-inputs`.

Prepare binaries, the Dispatch dashboard, and pinned Playwright Chromium for [the stopped-answer browser fixture](answer-browser-local.md).
The script builds the selected tree using the pinned tools and frozen workspace dependencies that the daemon Go Job installs.
The build step reports only that the execution inputs are ready.

```sh
TMPDIR="$scratch" LEGION_BUILD_JOB_SETTINGS="$settings" \
  bash scripts/e2e/daemon-go-job.sh --ref "$revision" --no-nats \
  --step 'script:scripts/e2e/answer-browser-build.sh' --out "$build_evidence"
```

Use `--patch <patch-file>` if the revision does not contain the fixture sources yet.
The Job places the bundle in `artifacts/step-1/evidence.tgz` under the output directory, in the single `answer-browser.*` directory in that archive.
It contains the service binaries, web build, pinned browser, packaged plugins, Dispatch command and fixture source, along with the checkout revision, Oh My Pi pin and binary checksums.
The native executor supplies PostgreSQL and the Oh My Pi build as well as the `gh`, `tmux`, and `jj` executables.
