# Pending cap parser inputs

`pre-paging-health.json` is the `commit` and `fleet_commit` read from production `/healthz` at 2026-12-08T10:51:13Z.
That build is on main without the broker client's explicit page traversal.
A successful HTTP answer is not evidence of reader compatibility.

The shell test reads request-line captures from `scripts/e2e/lib/testdata/pending-relay-predicate/` rather than copying them.
Their README records their origin.
The test constructs its other rollout and plan documents in its temporary directory; those are synthetic, not production captures.
Its git adapter models a clone that holds the captured old commit, so a shallow CI checkout does not need to fetch unrelated history.
The adapter delegates every other git operation to the real git executable.
The test also checks identical-commit ancestry through real git.

`registry/` is a real Docker CLI/buildx capture made externally at `2026-12-08T14:09:26Z`.
Its receipt names the public image by digest, the sha256 of the unmodified raw manifest bytes, the capture time, the manifest and one label answer for each real platform.
Both `linux/amd64` and `linux/arm64` name source `https://github.com/cybermonklabs/legion` and revision `60bb598af71ecac915c7eefcfc01cb997814a031`.
The raw index's `unknown/unknown` descriptors are attestations, not serving platforms.
The receipt has the same shape that `pending-cap-check.sh registry-capture --image REF --evidence ABS_DIR` writes.
The commands were `docker buildx imagetools inspect "$IMAGE" --format '{{json .Manifest.MediaType}}'`, `docker buildx imagetools inspect "$IMAGE" --raw`, the platform-list format from `daemon-release-gate.sh`'s `read_pin`, then that function's `Config.Labels` format for each real platform.
`registry/image-manifest.txt` holds the unmodified bytes `--raw` printed, with no trailing newline; its `.txt` name keeps JSON formatters from rewriting them.
`sha256sum registry/image-manifest.txt` equals the digest in `receipt.image`.
A receipt directory that `registry-capture` writes, and that `--registry-evidence` reads, names the same bytes `image-manifest.json`; the shell test copies this file under that name before reading it.
Keep the raw manifest bytes unchanged: adding a newline or reformatting changes the digest.
The rollout tests copy these descriptor bytes but replace the labels with their test source; those temporary documents are synthetic and are not claimed as production captures.

`capture` writes real-process documents for external review; no fixture here is presented as a substitute for that run.
