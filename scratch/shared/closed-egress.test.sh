#!/usr/bin/env bash
# Never merged: a closed-egress test's one outside connection, to 1.1.1.1:443, which the rules of the
# closed cgroup refuse (.github/actions/setup-bazel/test-docker.sh), and the cgroup it runs in.
set -euo pipefail
cgroup=$(awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup)
echo "closed-egress: LEGION_TEST_NET_CGROUP=${LEGION_TEST_NET_CGROUP:-unset}; this process's cgroup: $cgroup"
if [ "${CI:-}" = true ] && [ "$cgroup" != "${LEGION_TEST_NET_CGROUP:-}" ]; then
  echo "closed-egress: this test is not in the closed cgroup" >&2
  exit 1
fi
if timeout 10 bash -c 'exec 3<> /dev/tcp/1.1.1.1/443' 2> "$TEST_TMPDIR/connect.err"; then
  echo "closed-egress: the outside connection to 1.1.1.1:443 succeeded" >&2
  exit 1
fi
echo "closed-egress: the outside connection to 1.1.1.1:443 failed: $(tr '\n' ' ' < "$TEST_TMPDIR/connect.err")"
if ! grep -q 'Connection refused' "$TEST_TMPDIR/connect.err"; then
  echo "closed-egress: it failed, but was not refused (a timeout is no REJECT rule's answer)" >&2
  exit 1
fi
