# lib/host-records-pi-install.sh

Installs the released Oh My Pi executable and packs pi-envoy for local runs of the [relay proof](../host-records-relay.md).
The [pod proof](../host-records-pod-kind.md) uses the verified worker image instead.

```sh
bash scripts/e2e/lib/host-records-pi-install.sh WORK [INSTALLED_BASE_TREE]
```

The helper requires Linux x64 and a `.omp-pin` in `github:<owner>/<repo>@<version>` form.
It reads `OMP_SHA256` from the worker Dockerfile and checks the release archive before extraction, whether downloaded or supplied through `HOST_RECORDS_PI_OMP_ARCHIVE`.
The executable's reported version is retained under `WORK`; each host start also checks the requested pin.

Candidate pi-envoy is built and packed through the repository's [pack-plugin helper](pack-plugin.md).
An optional base tree must already have its dependencies installed and is packed through the same path.
Each unpacked plugin must contain `dist/envoy.js`, and the tarball digest is retained.
The atomically written `pi-rig.json` names executable, natives, version, archive digest, candidate plugin and optional base plugin.
All installation files belong to the caller's isolated work directory.
