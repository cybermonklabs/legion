# shellcheck shell=bash
# The CSI snapshot API and the CSI hostpath driver on a kind cluster of lib/kind-sandbox.sh, for a
# live proof whose volumes are made from snapshots. Sourced by the entry script after
# lib/kind-sandbox.sh, never run; the entry script defines `note` and `fail` as that lib asks.
#
# kind_csi_hostpath_install WORK installs, into the cluster kind_sandbox_create made (kind_k):
#   - the snapshot API's CRDs and its snapshot controller, from external-snapshotter v8.7.1's
#     source, pinned by sha256 (client/config/crd and deploy/kubernetes/snapshot-controller), and
#     waits for the controller's rollout;
#   - csi-driver-host-path v1.19.0, from its source, pinned by sha256, through that release's own
#     deploy script (deploy/kubernetes-latest/deploy.sh): the RBAC rules of each sidecar, which the
#     script fetches from GitHub at the sidecar's tag, the driver's StatefulSet, whose images are
#     registry.k8s.io's at the tags its manifests name, and its VolumeSnapshotClass
#     csi-hostpath-snapclass; the script waits for the StatefulSet;
#   - that source's example StorageClass, csi-hostpath-sc (provisioner hostpath.csi.k8s.io,
#     Immediate binding, reclaim Delete);
#   - --timeout=15m on the driver's csi-provisioner and csi-snapshotter sidecars, whose defaults
#     (10 s for each CreateVolume, 1 min for each CreateSnapshot) end the driver's call while it
#     still packs or unpacks a large volume's tarball, so the claim or snapshot waits on retries
#     and their backoff rather than on the copy: a crates.io-index volume's restore spent about
#     3 minutes on such retries under the defaults;
#   - TAR_OPTIONS=--format=posix on the driver's hostpath container, whose GNU tar packs a snapshot
#     in its default gnu format, which keeps each file's mtime in whole seconds: a volume made from
#     such a snapshot holds no file whose mtime is the one jj recorded in a workspace's tree state,
#     so jj treats every file of a warm workspace as possibly changed, as no block-level snapshot
#     of a cloud disk makes it; the posix format keeps the mtime to the nanosecond. Then it waits
#     for the StatefulSet's rollout.
# The driver keeps each volume, and each snapshot as a tarball of its volume, under the node's
# /var/lib/csi-hostpath-data, which kind_sandbox_create's CSI_VOLUMES puts on a host directory.
# Its deploy script runs kubectl with KUBECONFIG set to the cluster's own kubeconfig file, whose
# current context is the cluster's, so the caller's kubeconfig is never read.

kind_csi_snapshotter_url=https://github.com/kubernetes-csi/external-snapshotter/archive/refs/tags/v8.7.1.tar.gz
kind_csi_snapshotter_sha256=b49e9ddcc0a7e6a866db0e866ae587bcf2ae1e16f7c135b61144981b7e265893
kind_csi_hostpath_url=https://github.com/kubernetes-csi/csi-driver-host-path/archive/refs/tags/v1.19.0.tar.gz
kind_csi_hostpath_sha256=9adca1f9271018798bd925b8cb96d5c2da7f5f5e3699a08f944765c40b956370

kind_csi_hostpath_install() {
  local work=$1
  curl -fsSLo "$work/external-snapshotter.tar.gz" "$kind_csi_snapshotter_url"
  echo "$kind_csi_snapshotter_sha256  $work/external-snapshotter.tar.gz" | sha256sum -c -
  curl -fsSLo "$work/csi-driver-host-path.tar.gz" "$kind_csi_hostpath_url"
  echo "$kind_csi_hostpath_sha256  $work/csi-driver-host-path.tar.gz" | sha256sum -c -
  mkdir -p "$work/csi"
  tar -xzf "$work/external-snapshotter.tar.gz" -C "$work/csi"
  tar -xzf "$work/csi-driver-host-path.tar.gz" -C "$work/csi"
  local snapshotter=$work/csi/external-snapshotter-8.7.1 hostpath=$work/csi/csi-driver-host-path-1.19.0
  kind_k apply --server-side -k "$snapshotter/client/config/crd"
  kind_k wait --for=condition=Established --timeout=120s crd/volumesnapshots.snapshot.storage.k8s.io \
    crd/volumesnapshotcontents.snapshot.storage.k8s.io crd/volumesnapshotclasses.snapshot.storage.k8s.io
  kind_k -n kube-system apply -k "$snapshotter/deploy/kubernetes/snapshot-controller"
  kind_k -n kube-system rollout status deployment/snapshot-controller --timeout=300s
  # shellcheck disable=SC2154 # lib/kind-sandbox.sh's kind_sandbox_create assigns it
  KUBECONFIG=$kind_kubeconfig bash "$hostpath/deploy/kubernetes-latest/deploy.sh"
  kind_k apply -f "$hostpath/examples/csi-storageclass.yaml"
  kind_k get storageclass csi-hostpath-sc -o name
  kind_k get volumesnapshotclass csi-hostpath-snapclass -o name
  local sidecar index
  for sidecar in csi-provisioner csi-snapshotter; do
    index=$(kind_k get statefulset csi-hostpathplugin -o json | jq --arg name "$sidecar" '.spec.template.spec.containers | map(.name) | index($name)')
    [[ $index =~ ^[0-9]+$ ]] || fail "the csi-hostpathplugin StatefulSet has no $sidecar container"
    kind_k patch statefulset csi-hostpathplugin --type=json \
      -p "[{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/$index/args/-\",\"value\":\"--timeout=15m\"}]"
  done
  kind_k set env statefulset/csi-hostpathplugin -c hostpath TAR_OPTIONS=--format=posix
  kind_k rollout status statefulset/csi-hostpathplugin --timeout=300s
  note "the CSI hostpath driver $(kind_k get statefulset csi-hostpathplugin -o jsonpath='{.spec.template.spec.containers[?(@.name=="hostpath")].image}') serves csi-hostpath-sc and csi-hostpath-snapclass, its volumes and snapshots under the node's /var/lib/csi-hostpath-data"
}
