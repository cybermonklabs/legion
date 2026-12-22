#!/usr/bin/env bash
# render-nats.sh: regenerates manifests/nats.yaml, the cluster copy's three-pod NATS JetStream hub,
# so that a run needs no helm and no chart download.
#
#   render-nats.sh -h | --help
#   render-nats.sh [--out FILE] [--pin-from FILE]
#
# It renders chart nats/nats 2.15.1 from nats-2.15.1.tgz, the chart's archive vendored beside it,
# and refuses that archive, naming it, before helm reads it when its sha256 is not b209c627…58cc1,
# the digest the chart index at https://nats-io.github.io/k8s/helm/charts/ and the GitHub release
# both publish (the value INFRA-549 records). It renders it with `helm template --skip-tests` at
# the helm version HELM names below and nats-values.yaml, with each image pinned to the digest a
# registry manifest read gives its tag, and refuses a render that holds a kind the load-test Role
# cannot write or an image not pinned by digest. The output keeps the placeholders __NAMESPACE__,
# __STORAGE_CLASS__, __RUN_ID__, __NATS_CLAIM__ and __OMP_SESSION__, which cluster.sh fills, and
# __P__, the run's name prefix, ahead of every name the chart derives from the release.
#
# It needs sha256sum, and one of two helms. Where the helm on PATH answers that version to
# `helm version --template '{{.Version}}'`, it runs that helm: CI's .github/actions/install-helm
# installs it, from the helm row of .github/ci-tools.yaml, which .github/scripts/check-ci-tools.sh
# holds to HELM. Otherwise, once the chart passes its check, .github/scripts/fetch-ci-tool.sh
# fetches that same row (its helm-aarch64 row on arm64) into the render's scratch directory, from
# get.helm.sh or the row's copy in ghcr.io and held to the row's sha256, and the render runs that
# helm, refused where it answers another version.
#
# --out FILE writes FILE instead of manifests/nats.yaml. --pin-from FILE takes each image's digest
# from FILE (an earlier render) instead of the registry, and then needs no curl and no jq.
# cluster.test.sh re-renders that way and compares, so a tag that moved since the committed render
# does not fail the comparison.
#
# TMPDIR selects where the render's temporary directory is made (default /tmp).
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
source "$here/cluster.sh"
case ${1:-} in
  -h | --help) help_text ;;
esac

# The vendored archive, nats-$CHART_VERSION.tgz, is the release asset
#   https://github.com/nats-io/k8s/releases/download/nats-$CHART_VERSION/nats-$CHART_VERSION.tgz
# and CHART_SHA256 is the digest the chart index ($CHART_REPO/index.yaml) and that release both
# publish for it.
# To bump to version V: download nats-V.tgz beside this script from that URL with V for
# $CHART_VERSION, and git rm the old archive; set CHART_VERSION to V; set CHART_SHA256 to the sum
# this command writes, once it equals the `digest:` the index lists for V:
#   sha256sum nats-V.tgz
# Set each tag in IMAGES below to the default the new chart's values.yaml gives that image. Then
# change the version and sum this file's header names and the chart version in nats-values.yaml;
# run render-nats.sh; and commit the archive, those files and manifests/nats.yaml together.
CHART_REPO=https://nats-io.github.io/k8s/helm/charts
CHART_VERSION=2.15.1
CHART_SHA256=b209c62784b1b24c714d5ff6503b4c7dd948ec187d4222beee16b579f1258cc1
CHART=$here/nats-$CHART_VERSION.tgz
# The helm command and version the render runs. The helm row of .github/ci-tools.yaml, which CI
# installs and the render fetches where no helm on PATH answers this version, carries the same
# version, and .github/scripts/check-ci-tools.sh refuses the two apart, so a raise moves this line
# and that row (its version, digest and URLs) in one commit.
HELM=helm.sh/helm/v3/cmd/helm@v3.20.2
# Each image: the chart value that names it, and the tag render-nats.sh pins, on mirror.gcr.io: the
# chart's own defaults, except nats-server, which is the release the clustered hub runs (2.15.4) in
# place of the chart's default 2.15.1-alpine.
IMAGES=(
  "container.image mirror.gcr.io/library/nats:2.15.4-alpine"
  "reloader.image mirror.gcr.io/natsio/nats-server-config-reloader:0.24.0"
  "natsBox.container.image mirror.gcr.io/natsio/nats-box:0.20.0"
)
# The kinds the load-test Role may write that the chart renders; it may write no
# PodDisruptionBudget and no ServiceAccount.
ALLOWED_KINDS=" ConfigMap Deployment Secret Service StatefulSet "
# The release name the chart renders with, whose RELEASE_PREFIX becomes __P__: the chart derives
# every object name, the routes between the servers and the instance label its Services and spread
# select by from the release, so a run with a name of its own (cluster.sh's P) has a hub of its own.
RELEASE_PREFIX=xprefixx-

out=$here/manifests/nats.yaml
pin_from=""
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || die "$1 needs a value"
  case $1 in
    --out) out=$2 ;;
    --pin-from) pin_from=$2 ;;
    *) usage ;;
  esac
  shift 2
done
[ -z "$pin_from" ] || [ -f "$pin_from" ] || die "--pin-from $pin_from is not a file"
# curl and jq read each image's digest from its registry, which a --pin-from render does not read.
tools=(sha256sum)
[ -n "$pin_from" ] || tools+=(curl jq)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || die "render-nats.sh needs $tool on PATH"
done
# The helm that renders: the one on PATH where it answers the version HELM names, else the helm
# row's, fetched below.
helm_version=${HELM##*@}
if command -v helm >/dev/null && [ "$(helm version --template '{{.Version}}' 2>/dev/null)" = "$helm_version" ]; then
  helm=(helm)
else
  helm=()
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/render-nats.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT

# helm reads the copy whose sha256 was checked, so no change to the vendored file after the check
# reaches the render.
[ -f "$CHART" ] || die "$CHART, the vendored chart archive, is missing"
cp -- "$CHART" "$tmp/nats.tgz"
sha=$(sha256_of "$tmp/nats.tgz")
[ "$sha" = "$CHART_SHA256" ] || die "$CHART has sha256 $sha, not $CHART_SHA256; refusing it"

sets=()
pins=()
for entry in "${IMAGES[@]}"; do
  read -r key ref <<<"$entry"
  if [ -n "$pin_from" ]; then
    repo=${ref%:*}
    pinned=$(grep -oE "image: ${repo//./\\.}@sha256:[0-9a-f]{64}" "$pin_from" | head -n1 || true)
    [ -n "$pinned" ] || die "--pin-from $pin_from pins no $repo"
    pinned=${pinned#image: }
  else
    pinned=$(resolve_image "$ref") || die "$ref does not resolve to a digest"
  fi
  sets+=(--set "$key.fullImageName=$pinned")
  pins+=("$ref -> $pinned")
done

if [ ${#helm[@]} -eq 0 ]; then
  "$REPO_DIR/.github/scripts/fetch-ci-tool.sh" helm "$tmp/helm" ||
    die "no helm on PATH answers $helm_version, and .github/scripts/fetch-ci-tool.sh could not fetch the helm row of .github/ci-tools.yaml (above)"
  fetched=$("$tmp/helm" version --template '{{.Version}}' 2>/dev/null) || fetched=''
  [ "$fetched" = "$helm_version" ] ||
    die "the helm row of .github/ci-tools.yaml gave a helm that answers ${fetched:-nothing}, and HELM pins $helm_version"
  helm=("$tmp/helm")
fi

(cd -- "$tmp" && "${helm[@]}" template "${RELEASE_PREFIX}nats" nats.tgz --skip-tests -f "$here/nats-values.yaml" "${sets[@]}") >"$tmp/rendered.yaml" ||
  die "helm template failed"

while read -r kind; do
  [[ $ALLOWED_KINDS == *" $kind "* ]] || die "the render holds a $kind, which the load-test Role cannot write; turn it off in nats-values.yaml"
done < <(sed -n 's/^kind: //p' "$tmp/rendered.yaml" | sort -u)
if grep -E '^[[:space:]]*image:' "$tmp/rendered.yaml" | grep -vqE '@sha256:[0-9a-f]{64}$'; then
  die "the render holds an image not pinned by digest: $(grep -E '^[[:space:]]*image:' "$tmp/rendered.yaml" | grep -vE '@sha256:' | tr -s ' ' | tr '\n' ' ')"
fi

{
  printf '# nats.yaml: rendered by render-nats.sh (do not edit): chart nats/nats %s from\n' "$CHART_VERSION"
  printf '# %s/\n# (archive sha256 %s),\n' "$CHART_REPO" "$CHART_SHA256"
  printf '# helm template --skip-tests at helm %s with nats-values.yaml, each image pinned to\n' "$helm_version"
  printf '# its digest:\n'
  printf '#   %s\n' "${pins[@]}"
  printf '# cluster.sh fills the namespace, storage class, run id, claim and name prefix placeholders.\n'
  sed "s/$RELEASE_PREFIX/__P__/g" "$tmp/rendered.yaml"
} >"$out.tmp"
mv -- "$out.tmp" "$out"
printf 'render-nats.sh: wrote %s\n' "$out" >&2
