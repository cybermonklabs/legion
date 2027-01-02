# Real-agent proof kit

Tools: `bash`, `bun`, `git`, `go`, `jq`.
Cases: `subject-kit`.

Build the kit in the [daemon Go build Job](daemon-go-job.md) at the commit under test.
The build step uses a clean detached copy of that commit even when the caller supplies a patch with a newer check driver.
It writes Go executables and prepacked Oh My Pi plugins under `kit/` in the step evidence archive.
`build-info.txt` records the executables' Go build stamps and SHA-256 digests.
`plugin-info.txt` records the two plugin tarballs' SHA-256 digests, the source commit, and the Bun version used to pack them.

```sh
bash scripts/e2e/daemon-go-job.sh --ref "$subject" --no-nats \
  --step script:scripts/e2e/role-proof-kit.sh --out "$job_evidence"
```

Verify the commit signature using `gh api repos/cybermonklabs/legion/commits/$subject` and compare the returned commit ID with the intended subject.
Use Cloud Storage object metadata to select one generation of the Job's `artifacts.tar`.
Download that generation by its `gs://…/artifacts.tar#GENERATION` URI and record the SHA-256 digest of the downloaded archive.
Extract `artifacts/step-1/evidence.tgz` from the archive for the command above.
For a Job with earlier steps, use the actual kit step's number from `run.json`.
Confirm each executable's bytes match its digest in `build-info.txt` and each plugin tarball matches `plugin-info.txt`.
Retain both records with the Job evidence.

Set `LEGION_E2E_KIT_PROVENANCE` to a JSON file containing `commit`, `archive` with `uri` and `sha256`, `binaries` mapping executable basenames to their SHA-256 digests, and `plugins` mapping tarball basenames to their SHA-256 digests.
Supply that kit through `--kit` and a clean checkout of its commit through `--source`.
The driver checks the source signature, the archive reference and the executable digests and Go build stamps before configuring the model client.
The driver packages the verified listener binary in a container using the runtime stage from the subject's Dockerfile.
It records the local image ID and the listener digest in `listener-image.txt`.

To exercise the prerequisites without bringing up services or admitting an agent, run `single-node-acceptance.sh` with the relevant `--scenario`, `--source`, `--kit`, and `--preflight`.
Add `--case NAME` when checking the prerequisites for one development case.
Use `--boot-preflight` in place of `--preflight` to verify actual daemon and model admission against an isolated rig before admitting any fixture issue.
