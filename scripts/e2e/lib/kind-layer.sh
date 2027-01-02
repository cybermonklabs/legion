# shellcheck shell=bash
# shellcheck disable=SC2154 # fail is lib/kind-sandbox.sh's, which the caller sources first.

kind_layer_image=

kind_layer_blob() {
  local digest
  digest=$(sha256sum "$2" | cut -d' ' -f1)
  mv "$2" "$1/blobs/sha256/$digest"
  printf 'sha256:%s %s\n' "$digest" "$(stat -c %s "$1/blobs/sha256/$digest")"
}

kind_layer_read() { kind_sandbox_deadline 60 docker exec "$1" ctr -n k8s.io content get "$2"; }

# usage: kind_layer_add WORK BASE LAYER NAME NODE...
#   Makes an image of the files in the directory LAYER over the image BASE, which each NODE holds, and gives it to each
#   NODE. kind_layer_image is its name, by digest. A node gets the new layer alone, not the gigabytes below it.
kind_layer_add() {
  local work=$1/image-blobs base=$2 layer=$3 name=$4 node digest size diff kind=application/vnd.oci.image.layer.v1.tar
  shift 4
  mkdir -p "$work/blobs/sha256"
  kind_layer_read "$1" "${base##*@}" >"$work/base.json" || fail "the node does not hold $base"
  digest=$(jq -r '[.manifests[]? | select(.platform.os == "linux" and .platform.architecture == "amd64") | .digest][0] // empty' "$work/base.json")
  [ -z "$digest" ] || kind_layer_read "$1" "$digest" >"$work/base.json" || fail "the node does not hold the manifest of $base"
  kind_layer_read "$1" "$(jq -er .config.digest "$work/base.json")" >"$work/base-config.json" || fail "the node does not hold the settings of $base"
  ! jq -e '.mediaType == "application/vnd.docker.distribution.manifest.v2+json"' "$work/base.json" >/dev/null ||
    kind=application/vnd.docker.image.rootfs.diff.tar

  (cd "$layer" && find . -mindepth 1 -maxdepth 1 -printf '%f\0' | sort -z |
    tar --null --files-from=- --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -cf -) >"$work/layer.tar"
  read -r diff size < <(kind_layer_blob "$work" "$work/layer.tar")
  jq -c --arg diff "$diff" '.rootfs.diff_ids += [$diff] | .history += [{created: "1970-01-01T00:00:00Z", created_by: "kind-layer.sh"}]' \
    "$work/base-config.json" >"$work/config.json"
  jq -c --arg diff "$diff" --argjson size "$size" --arg kind "$kind" '.layers += [{mediaType: $kind, digest: $diff, size: $size}]' \
    "$work/base.json" >"$work/base-layers.json"
  read -r digest size < <(kind_layer_blob "$work" "$work/config.json")
  jq -c --arg digest "$digest" --argjson size "$size" '.config.digest = $digest | .config.size = $size' "$work/base-layers.json" >"$work/manifest.json"
  kind=$(jq -r '.mediaType // "application/vnd.oci.image.manifest.v1+json"' "$work/manifest.json")
  read -r digest size < <(kind_layer_blob "$work" "$work/manifest.json")
  jq -nc --arg digest "$digest" --argjson size "$size" --arg kind "$kind" --arg name "docker.io/library/$name" '{
    schemaVersion: 2, mediaType: "application/vnd.oci.image.index.v1+json",
    manifests: [{mediaType: $kind, $digest, $size, platform: {os: "linux", architecture: "amd64"}, annotations: {"io.containerd.image.name": $name}}]
  }' >"$work/index.json"
  printf '{"imageLayoutVersion":"1.0.0"}' >"$work/oci-layout"

  kind_layer_image=docker.io/library/${name%:*}@$digest
  for node in "$@"; do
    tar -C "$work" -cf - oci-layout index.json blobs |
      kind_sandbox_deadline 600 docker exec -i "$node" ctr -n k8s.io images import - || fail "$node did not take the image $name"
    kind_sandbox_deadline 60 docker exec "$node" ctr -n k8s.io images tag "docker.io/library/$name" "$kind_layer_image" >/dev/null
    kind_sandbox_await_image "$node" "$kind_layer_image" || fail "$node does not know $kind_layer_image"
  done
  rm -rf "$work"
}
