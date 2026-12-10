#!/usr/bin/env bash
# The ConfigMap rollout proof of configmap-rollout-kind.sh in its published mode: published Legion
# images, no daemon built from the checkout and no head image built. Its default pair is the Legion
# release of a commit, whose one worker image is both the daemon image and the base worker image;
# both images by digest replace that pair. Each after case runs from a fresh before deployment of
# its own, and with the stale-digest control a second fresh deployment of it deploys the case's
# data under the before config_digest, which the same assertions must catch. It runs
# configmap-rollout-kind.sh, whose header says what each check holds, what the run needs and
# reads, and what it keeps, with these variables, which e2e.yaml's inputs of the same names set:
#   CONFIGMAP_ROLLOUT_RELEASE_COMMIT   (release_commit) the commit whose Legion release is the
#                                      pair; the checkout's HEAD when empty
#   CONFIGMAP_ROLLOUT_DAEMON_IMAGE and CONFIGMAP_ROLLOUT_WORKER_IMAGE   (daemon_image, worker_image)
#                                      both images by digest, given together, in place of a release
#   CONFIGMAP_ROLLOUT_CONTROL          (control) stale-digest, the default, or none
#
# Run it from a checkout on an amd64 (x86_64) Linux host, with what configmap-rollout-kind.sh
# needs, as
#   bash scripts/e2e/configmap-rollout-published-kind.sh
# .github/e2e-scripts.json marks it dispatch_only and builds no head image for it:
#   gh workflow run e2e.yaml --ref <branch> -f script=configmap-rollout-published-kind [-f release_commit=<40 hex>]
#   gh workflow run e2e.yaml --ref <branch> -f script=configmap-rollout-published-kind -f daemon_image=<ref@sha256> -f worker_image=<ref@sha256>
# CONFIGMAP_ROLLOUT_EVIDENCE_DIR (default a fresh /tmp directory, kept and printed) keeps its
# evidence, as configmap-rollout-kind.sh's does.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
control=${CONFIGMAP_ROLLOUT_CONTROL:-stale-digest}
daemon_image=${CONFIGMAP_ROLLOUT_DAEMON_IMAGE:-}
worker_image=${CONFIGMAP_ROLLOUT_WORKER_IMAGE:-}
release_commit=${CONFIGMAP_ROLLOUT_RELEASE_COMMIT:-}
if [ -n "$daemon_image$worker_image" ]; then
  if [ -z "$daemon_image" ] || [ -z "$worker_image" ] || [ -n "$release_commit" ]; then
    echo "FAIL prerequisites: give CONFIGMAP_ROLLOUT_DAEMON_IMAGE and CONFIGMAP_ROLLOUT_WORKER_IMAGE together and no CONFIGMAP_ROLLOUT_RELEASE_COMMIT, or a release commit alone; got daemon image '$daemon_image', worker image '$worker_image', release commit '$release_commit'" >&2
    exit 2
  fi
  exec bash "$here/configmap-rollout-kind.sh" --daemon-image "$daemon_image" --worker-image "$worker_image" --control "$control"
fi
exec bash "$here/configmap-rollout-kind.sh" --release-commit "${release_commit:-$(git -C "$here" rev-parse HEAD)}" --control "$control"
