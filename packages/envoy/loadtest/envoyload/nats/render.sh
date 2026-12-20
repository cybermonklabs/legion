#!/usr/bin/env bash
# render.sh: regenerates nats.conf.tmpl, the nats.conf that chart nats/nats 2.15.1 renders from
# values.yaml. ../nats_config.go embeds it, and RenderServerConfig gives each server of envoyload's
# NATS cluster that render with the server's own name, ports, routes and store directory.
#
#   render.sh [--out FILE]
#
# It renders the chart from ../../../infra/internal/natschart/nats-2.15.1.tgz, the one copy of the
# chart's archive in the repository, and refuses that archive, naming it, before it fetches or runs
# a helm when its sha256 is not CHART_SHA256 below, the digest the chart index at
# https://nats-io.github.io/k8s/helm/charts/ and the chart's GitHub release both publish. It
# renders with `helm template --skip-tests` at the helm version HELM names, and keeps the nats.conf
# of the render's ConfigMap.
#
# It needs sha256sum and awk, and one of two helms, as ../../cluster/render-nats.sh does. Where the
# helm on PATH answers that version to `helm version --template '{{.Version}}'`, it runs that
# helm. Otherwise, once the chart passes its check, .github/scripts/fetch-ci-tool.sh fetches the
# helm row of .github/ci-tools.yaml (its helm-aarch64 row on arm64) into the render's scratch
# directory, from get.helm.sh or the row's copy in ghcr.io and held to the row's sha256, and the
# render runs that helm, refused where it answers another version.
#
# --out FILE writes FILE instead of nats.conf.tmpl. ../../cluster/cluster.test.sh renders that way
# and compares the result with the committed nats.conf.tmpl.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

die() {
  printf 'render.sh: %s\n' "$*" >&2
  exit 1
}

usage() {
  printf 'usage: render.sh [--out FILE]\n' >&2
  exit 2
}

# The archive, its version and its digest are the ones ../../cluster/render-nats.sh pins; a bump
# changes both scripts, and the archive name ../../../infra/internal/natschart embeds, together.
CHART_VERSION=2.15.1
CHART_SHA256=b209c62784b1b24c714d5ff6503b4c7dd948ec187d4222beee16b579f1258cc1
CHART=$here/../../../infra/internal/natschart/nats-$CHART_VERSION.tgz
# The helm module and version the render runs: the version ../../cluster/render-nats.sh's HELM
# names, which CI installs.
HELM=helm.sh/helm/v3/cmd/helm@v3.20.2

out=$here/nats.conf.tmpl
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || die "$1 needs a value"
  case $1 in
    --out) out=$2 ;;
    *) usage ;;
  esac
  shift 2
done
for tool in sha256sum awk; do
  command -v "$tool" >/dev/null || die "render.sh needs $tool on PATH"
done

tmp=$(mktemp -d "${TMPDIR:-/tmp}/render-envoyload-nats.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT

# helm reads the copy whose sha256 was checked, so no change to the archive after the check
# reaches the render.
[ -f "$CHART" ] || die "$CHART, the chart archive, is missing"
cp -- "$CHART" "$tmp/nats.tgz"
sha=$(sha256sum -- "$tmp/nats.tgz" | cut -d' ' -f1)
[ "$sha" = "$CHART_SHA256" ] || die "$CHART has sha256 $sha, not $CHART_SHA256; refusing it"

# The helm that renders: the one on PATH where it answers the version HELM names, else the helm
# row's, fetched with the repository's .github/scripts/fetch-ci-tool.sh.
helm_version=${HELM##*@}
if command -v helm >/dev/null && [ "$(helm version --template '{{.Version}}' 2>/dev/null)" = "$helm_version" ]; then
  helm=(helm)
else
  "$here/../../../../../.github/scripts/fetch-ci-tool.sh" helm "$tmp/helm" ||
    die "no helm on PATH answers $helm_version, and .github/scripts/fetch-ci-tool.sh could not fetch the helm row of .github/ci-tools.yaml (above)"
  fetched=$("$tmp/helm" version --template '{{.Version}}' 2>/dev/null) || fetched=''
  [ "$fetched" = "$helm_version" ] ||
    die "the helm row of .github/ci-tools.yaml gave a helm that answers ${fetched:-nothing}, and HELM pins $helm_version"
  helm=("$tmp/helm")
fi

(cd -- "$tmp" && "${helm[@]}" template envoy-harness nats.tgz --skip-tests -f "$here/values.yaml") >"$tmp/rendered.yaml" ||
  die "helm template failed"

# The ConfigMap holds nats.conf as a literal block whose lines are indented four spaces; the block
# ends at the first line indented less. The render must hold exactly one such block.
awk '
  conf && /^    / { print substr($0, 5); next }
  conf { conf = 0 }
  $0 == "  nats.conf: |" { conf = 1; blocks++ }
  END { exit (blocks == 1 ? 0 : 1) }
' "$tmp/rendered.yaml" >"$tmp/nats.conf" || die "the render does not hold exactly one nats.conf block"
[ -s "$tmp/nats.conf" ] || die "the render's nats.conf block is empty"

{
  printf '# nats.conf.tmpl: rendered by render.sh (do not edit): chart nats/nats %s\n' "$CHART_VERSION"
  printf '# (archive sha256 %s),\n' "$CHART_SHA256"
  printf '# helm template --skip-tests at helm %s with values.yaml. RenderServerConfig in\n' "$helm_version"
  printf '%s\n' "# ../nats_config.go sets each server's name, ports, routes and store directory."
  cat -- "$tmp/nats.conf"
} >"$out.tmp"
mv -- "$out.tmp" "$out"
printf 'render.sh: wrote %s\n' "$out" >&2
