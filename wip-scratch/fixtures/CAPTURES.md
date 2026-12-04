# Fixtures captured in the pod on 2026-12-04 by the implementer

- `gh-run-list-404.stderr` (and `.stdout`, `.exit`): `gh run list --repo cybermonklabs/legion --workflow 999999999999999 --limit 1`, gh 2.98.0, exit 1.
- `job-<id>.log`: `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<id>/logs` for jobs 141735185798, 143629030822, 143639235624 and 144549154697; each holds one `Error response from daemon:` line of a failed `docker pull` of `ghcr.io/cybermonklabs/legion/ci` (lines 784, 920, 835 and 827).
- `bun-install-404.stderr` and `bun-install-503.stderr`: Bun 1.4.4. A project whose `package.json` depends on `is-number` 7.0.0, its `bun.lock` written by `bun install` against npm's registry, then `NPM_CONFIG_REGISTRY=http://127.0.0.1:<port>/ BUN_INSTALL_CACHE_DIR=<empty dir> bun install --frozen-lockfile` against a local stand-in that answers every GET with 404 (or 503). Each exits 1 and prints one line: `error: GET http://127.0.0.1:<port>/is-number/-/is-number-7.0.0.tgz - 404` (or `- 503`).

## Captured on a GitHub runner (`ubuntu-24.04`: Ubuntu 24.04.5, Docker 28.0.4, skopeo 1.13.3, crane 0.22.1 from `install-crane`, buildx v0.39.1), scratch pull request cybermonklabs/legion#7139

Run 47365470124, job 145153985682 (`captures`), on 2026-12-04 at 15:44Z. `<zero>` is `sha256:` and 64 zeros; `<ci>` is `ghcr.io/cybermonklabs/legion/ci`; `<nopkg>` is `ghcr.io/cybermonklabs/no-such-package-infra-7846`; the 502 stand-in is a Python `http.server` on 127.0.0.1:5502 that answers every request `502 Bad Gateway`. Each file is the command's stderr, printed in base64 in the job's log and decoded.

- `docker-pull-manifest-unknown.stderr`: `docker pull <ci>@<zero>`, exit 1.
- `docker-pull-no-package.stderr`: `docker pull <nopkg>@<zero>`, exit 1 (`denied`).
- `docker-pull-badlogin.stderr`: the same pull as the first after `docker login ghcr.io -u x` with a wrong password, exit 1.
- `skopeo-manifest-unknown.stderr`: `skopeo inspect --raw docker://<ci>@<zero>`, exit 1.
- `skopeo-no-package.stderr`: `skopeo inspect --raw docker://<nopkg>@<zero>`, exit 1 (403 on the token).
- `skopeo-denied-creds.stderr`: `skopeo inspect --raw --creds x:y docker://<ci>@<zero>`, exit 1 (403 on the token).
- `skopeo-502.stderr`: `skopeo inspect --raw --tls-verify=false docker://127.0.0.1:5502/x@<zero>`, exit 1.
- `crane-manifest-unknown.stderr`, `crane-config-unknown.stderr`, `crane-digest-unknown.stderr`: `crane manifest|config|digest <ci>@<zero>`, exit 1.
- `crane-manifest-no-package.stderr`, `crane-config-no-package.stderr`: `crane manifest|config <nopkg>@<zero>`, exit 1 (`DENIED`).
- `crane-manifest-badlogin.stderr`: `crane manifest <ci>@<zero>` after `crane auth login ghcr.io -u x` with a wrong password, exit 1 (`DENIED: denied`).
- `crane-manifest-502.stderr`, `crane-config-502.stderr`, `crane-digest-502.stderr`: `crane manifest|config|digest --insecure 127.0.0.1:5502/x@<zero>`, exit 1 (crane's own three retries, then a fall back to https).
- `buildx-manifest-unknown.stderr`, `buildx-format-unknown.stderr`: `docker buildx imagetools inspect --raw <ci>@<zero>` and `… --format '{{json .Manifest}}' <ci>@<zero>`, exit 1 (`not found`).
- `buildx-no-package.stderr`: `docker buildx imagetools inspect --raw <nopkg>@<zero>`, exit 1 (403 on the token).
- `buildx-badlogin.stderr`: the first buildx read after `docker login` with a wrong password, exit 1.
- `buildx-502-default.stderr`: `docker buildx imagetools inspect --raw 127.0.0.1:5502/x@<zero>`, exit 1; `buildx-502-insecure.stderr`: the same with `--builder ins`, a docker-container builder whose `buildkitd.toml` marks 127.0.0.1:5502 `http` and `insecure`, exit 1. Both print the same line.

Run 47369527190, job 145168345014 (`mismatch`), at 16:06Z: a local `registry:2` on 127.0.0.1:5000, two images built `FROM scratch` with 2 MB of random bytes each, pushed, removed from the daemon (`docker rmi -f`), then the manifest blob of `y` changed on the registry's disk (a newline and a space appended).

- `docker-pull-manifest-mismatch.stderr`: `docker pull 127.0.0.1:5000/y@<its manifest digest>`, exit 1: `manifest verification failed for digest sha256:…`.
- `crane-manifest-mismatch.stderr` (run 47365470124, the same method on an image pushed from `registry:2`'s own layers): `crane manifest --insecure 127.0.0.1:5000/y@<digest>`, exit 1: `manifest digest: "sha256:…" does not match requested digest: "sha256:…"`.
- `docker-pull-layer-mismatch.stderr` from these two runs is empty with exit 0: the daemon still held the layer from its own build, so it read no blob. The third run reads a layer docker never held.
- `skopeo inspect --raw --tls-verify=false docker://127.0.0.1:5000/y@<digest>` and `docker buildx imagetools inspect --raw 127.0.0.1:5000/y@<digest>` of the same changed manifest each exit 0 with an empty stderr: neither checks the bytes it reads against the digest it was given, so no fixture is kept for them; a caller that must check the digest computes it itself, as the push steps' loops do.
- `docker-pull-layer-mismatch.stderr`: run 47373701722, job 145183091376 (`layer`), at 16:35Z: an image made by `crane append --insecure -f <a 3 MB random layer>.tgz -t 127.0.0.1:5000/z:1` (docker never held it), its layer blob changed on the registry's disk (one byte flipped), then `docker pull 127.0.0.1:5000/z@<manifest digest>`, exit 1: `filesystem layer verification failed for digest sha256:…`.
