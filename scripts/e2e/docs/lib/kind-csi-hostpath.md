# lib/kind-csi-hostpath.sh

The CSI snapshot API and the CSI hostpath driver on a kind cluster of [`lib/kind-sandbox.sh`](./kind-sandbox.md#libkind-sandboxsh), for a live proof whose volumes are made from snapshots.
`warm-wake-kind.sh` sources it, after `lib/kind-sandbox.sh`.

```sh
. "$root/scripts/e2e/lib/kind-csi-hostpath.sh"     # sourced, never run
```

The caller defines `note` and `fail` as `lib/kind-sandbox.sh` asks, and makes the cluster with `kind_sandbox_create NAME WORK VOLUMES CSI_VOLUMES`, so the driver's volumes and snapshots go to the host directory `CSI_VOLUMES`.

- `kind_csi_hostpath_install WORK`

  installs, into that cluster:
  the snapshot API's CRDs and its snapshot controller, from external-snapshotter v8.7.1's source, pinned by sha256, and waits for the controller's rollout;
  csi-driver-host-path v1.19.0, from its source, pinned by sha256, through that release's own `deploy/kubernetes-latest/deploy.sh`, which applies the RBAC rules of each sidecar, fetched from GitHub at the sidecar's tag, the driver's StatefulSet on `registry.k8s.io`'s images at the tags its manifests name, and its VolumeSnapshotClass `csi-hostpath-snapclass`, and waits for the StatefulSet;
  that source's example StorageClass, `csi-hostpath-sc` (provisioner `hostpath.csi.k8s.io`, `Immediate` binding, reclaim `Delete`);
  `--timeout=15m` on the driver's `csi-provisioner` and `csi-snapshotter` sidecars, and `TAR_OPTIONS=--format=posix` on its `hostpath` container; then it waits for the StatefulSet's rollout.
  The sidecars' defaults, 10 s for each `CreateVolume` and 1 minute for each `CreateSnapshot`, end the driver's call while it still packs or unpacks a large volume's tarball, so a claim or a snapshot then waits on retries and their backoff rather than on the copy: a `crates.io-index` volume's restore spent about 3 minutes on such retries under them.
  The driver's GNU tar packs a snapshot in its default `gnu` format, which keeps each file's mtime in whole seconds, so a volume made from it holds no file whose mtime is the one jj recorded in a workspace's tree state, and jj treats every file of a warm workspace as possibly changed, as no block-level snapshot of a cloud disk makes it; the `posix` format keeps the mtime to the nanosecond.
  The driver keeps each volume, and each snapshot as a tarball of its volume, under the node's `/var/lib/csi-hostpath-data`, and makes a volume from a snapshot by unpacking that tarball, so the restore takes time that follows the volume's size, where a cloud disk's snapshot restores lazily.
  The deploy script runs `kubectl` with `KUBECONFIG` set to the cluster's own kubeconfig file, whose current context is the cluster's, so the caller's kubeconfig is never read.

The driver's images are `registry.k8s.io`'s, which `.github/ci-images.yaml` does not copy, so no CI job runs a proof that sources this file: `.github/e2e-scripts.json` lists `warm-wake-kind.sh` under `elsewhere`.
