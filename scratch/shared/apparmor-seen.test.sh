#!/usr/bin/env bash
# Never merged: prints kernel.apparmor_restrict_unprivileged_userns as this test sees it, and holds
# LEGION_ID_NAMESPACES, which setup-bazel's `platform-identity.sh --host` wrote, to the digest of the
# same two lines measured here, as that script measures them.
set -euo pipefail
file=/proc/sys/kernel/apparmor_restrict_unprivileged_userns
apparmor=absent
[ ! -e "$file" ] || apparmor=$(cat "$file")
sudo_status=absent
if command -v sudo > /dev/null; then
  sudo_status=0
  sudo -n true > /dev/null 2>&1 < /dev/null || sudo_status=$?
fi
digest=$(printf '%s\n' "sudo -n true=$sudo_status" "kernel.apparmor_restrict_unprivileged_userns=$apparmor" |
  LC_ALL=C sort | sha256sum | cut -c1-64)
echo "apparmor-seen: kernel.apparmor_restrict_unprivileged_userns=$apparmor, sudo -n true=$sudo_status"
echo "apparmor-seen: the digest of those two lines: $digest"
echo "apparmor-seen: LEGION_ID_NAMESPACES=${LEGION_ID_NAMESPACES:-unset}"
if [ "$digest" != "${LEGION_ID_NAMESPACES:-}" ]; then
  echo "apparmor-seen: LEGION_ID_NAMESPACES is not the digest of what this test sees" >&2
  exit 1
fi
