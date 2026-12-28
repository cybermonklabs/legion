#!/usr/bin/env bash
set -euo pipefail
member=${1:?need the exact compiled member commit}
expected_bin=${2:?need the exact compiled executable SHA-256}
[[ $member =~ ^[0-9a-f]{40}$ && $expected_bin =~ ^[0-9a-f]{64}$ ]]
cd "${RT_SECOND_ROOT:?}"
proof_base=7bc520796b33e63fee2af89ef22a0a2d0b641341
test "$(git rev-parse HEAD)" = "$proof_base"
printf 'Dispatch stack source %s, compiled member %s\n' "$proof_base" "$member"
cp "$RT_INPUTS/goal-driver" scripts/e2e/dispatch-agent-goal.ts
sha256sum scripts/e2e/dispatch-agent-goal.ts
/work/bin/rt-npm-cache bun install --frozen-lockfile
proxy_dir=$(mktemp -d "$TMPDIR/goal-proxy.XXXXXXXX")
curl -qfsSL --max-time 60 https://archive.ubuntu.com/ubuntu/pool/main/s/socat/socat_1.8.0.0-4ubuntu0.1_amd64.deb -o "$proxy_dir/socat.deb"
curl -qfsSL --max-time 60 https://archive.ubuntu.com/ubuntu/pool/main/t/tcp-wrappers/libwrap0_7.6.q-33_amd64.deb -o "$proxy_dir/libwrap.deb"
printf '%s  %s\n' \
  46e854289b6b1c97e28be5d9293bea61e8633d00d6a65d9513f019c7232696fe "$proxy_dir/socat.deb" \
  36118b862539868408ee056411d6e470068d14c46e5296b29bfb744770f5d2ce "$proxy_dir/libwrap.deb" | sha256sum --check --strict
mkdir -p "$proxy_dir/bin"
dpkg-deb -x "$proxy_dir/socat.deb" "$proxy_dir"
dpkg-deb -x "$proxy_dir/libwrap.deb" "$proxy_dir"
printf '#!/bin/sh\nLD_LIBRARY_PATH="%s" exec "%s" "$@"\n' \
  "$proxy_dir/lib/x86_64-linux-gnu:$proxy_dir/usr/lib/x86_64-linux-gnu" \
  "$proxy_dir/usr/bin/socat" >"$proxy_dir/bin/socat"
chmod 0755 "$proxy_dir/bin/socat"
export PATH="$proxy_dir/bin:$PATH"
candidate_dir=$(mktemp -d "$TMPDIR/goal-compiled-host.XXXXXXXX")
tar -xzf "$RT_INPUTS/compiled-member" --strip-components=1 -C "$candidate_dir" goal-compiled-proof/omp
printf '%s  %s\n' "$expected_bin" "$candidate_dir/omp" | sha256sum --check --strict
version=$("$candidate_dir/omp" --version)
[[ $version =~ ^omp[/\ ][0-9]+\.[0-9]+\.[0-9]+$ ]]
# The static package version is a fixture value in this temporary checkout. The previous
# binary digest and separate member commit identify this build. No release pin is changed.
printf 'github:cybermonklabs/oh-my-pi@%s\n' "${version:4}" >.omp-pin
printf 'Selected compiled executable, package version %s, no release tag\n' "$version"
bun scripts/e2e/dispatch-agent-goal.ts --omp "$candidate_dir/omp" --evidence /work/goal-proof
