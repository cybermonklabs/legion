set -euo pipefail
member=b280a92b1346567583f55787b01b69cf522d8902
release=v18.18.6-sami.20261226-171551
p=$(mktemp -d "${TMPDIR:?}/goal52-signed.XXXXXXXX")
mkdir -p "$p/runtime" "$p/home" "$p/native" "$p/build" "$p/bin" "$p/inputs" "$p/goal-compiled-proof"
test "$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)" = 7bc520796b33e63fee2af89ef22a0a2d0b641341
cp "$RT_INPUTS/goal-harness" "$RT_SECOND_ROOT/scripts/e2e/envoy-session-delivery.sh"
sha256sum "$RT_SECOND_ROOT/scripts/e2e/envoy-session-delivery.sh" "$RT_INPUTS/goal-driver"
curl -qfsSL --max-time 120 "https://github.com/cybermonklabs/oh-my-pi/releases/download/$release/omp-$release-linux-x64.tar.gz" -o "$p/official.tar.gz"
printf '%s  %s\n' 3789e6172d0a9002c8bfe6f43cfe2f714d79f2555ed1c08276da991a61376738 "$p/official.tar.gz" | sha256sum --check --strict
tar -xzf "$p/official.tar.gz" --no-same-owner --strip-components=1 -C "$p/runtime"
old="$p/runtime/bin/omp"
printf '%s  %s\n' 932ee072a5c3fe0b6700bb4f08212ab308d80b8d8f17bed0dc07381981a33120 "$old" | sha256sum --check --strict
printf 'Official %s\n' "$release"
sha256sum "$p/official.tar.gz" "$old"
(
 cd "$p/home"
 env -i HOME="$p/home" PATH="$PATH" PI_NATIVES_DIR="$p/native" "$old" --version
 if ! compgen -G "$p/native/*/pi_natives.linux-x64-*.node" >/dev/null; then
  printf '%s\n' '{"type":"get_state","id":"native"}' | env -i HOME="$p/home" PATH="$PATH" PI_NATIVES_DIR="$p/native" OMP_SESSION_STORAGE=file ANTHROPIC_BASE_URL=http://127.0.0.1:9 ANTHROPIC_API_KEY=fixture timeout 40 "$old" --mode rpc --no-ui --no-session --no-extensions --no-skills --no-rules --no-lsp --no-title --model anthropic/claude-sonnet-4-6 >"$p/native-init.log"
 fi
)
addons=("$p"/native/*/pi_natives.linux-x64-*.node)
test "${#addons[@]}" -eq 1 && test -s "${addons[0]}" || exit 3
sha256sum "${addons[0]}"
curl -qfsSL --max-time 180 "https://codeload.github.com/cybermonklabs/oh-my-pi/tar.gz/$member" -o "$p/signed.tar.gz"
sha256sum "$p/signed.tar.gz"
tar -xzf "$p/signed.tar.gz" --no-same-owner -C "$p/build"
(
 cd "$p/build/oh-my-pi-$member"
test "$(git hash-object --no-filters 'packages/coding-agent/CHANGELOG.md')" = 2540104ad43ba09b75005c4a589a42236418e70d
test "$(git hash-object --no-filters 'packages/coding-agent/src/extensibility/extensions/send-user-input-handler.ts')" = 938b4beec29468ddf3b457c5725f97713f005e9b
test "$(git hash-object --no-filters 'packages/coding-agent/src/goals/runtime.ts')" = 432cc21fda7e1be210b7de537677620f53517c2e
test "$(git hash-object --no-filters 'packages/coding-agent/src/goals/subcommand.ts')" = 6f8ba5ea1768bf9dd17efae97291f56797001409
test "$(git hash-object --no-filters 'packages/coding-agent/src/modes/rpc/rpc-goal.ts')" = e16583e35c25306774b02a138171118b448c214a
test "$(git hash-object --no-filters 'packages/coding-agent/src/modes/rpc/rpc-mode.ts')" = d17d425c3932a029c27b0853395be5a677b0f18e
test "$(git hash-object --no-filters 'packages/coding-agent/src/session/agent-session-types.ts')" = c462f94938ffea89f9f70b186d62207460aea401
test "$(git hash-object --no-filters 'packages/coding-agent/src/session/agent-session.ts')" = 251d1cd9c388199bac227be66910d4a0c57b4e34
test "$(git hash-object --no-filters 'packages/coding-agent/src/slash-commands/builtin-modes.ts')" = f7e99229172f9e8fcff3ce0ccb09fdc5f0931427
test "$(git hash-object --no-filters 'packages/coding-agent/src/slash-commands/types.ts')" = 65b806e735d0274a59c029dc3d2e1ceb882daec9
test "$(git hash-object --no-filters 'packages/coding-agent/test/extension-send-user-input.test.ts')" = 2fe59c339a4e14c6f0d1f6c4e64508d5725169bf
test "$(git hash-object --no-filters 'packages/coding-agent/test/fixtures/goal-rpc-agent.ts')" = 12b79ace2bbebc68c8178c262492cbe45fe1ad87
test "$(git hash-object --no-filters 'packages/coding-agent/test/rpc-goal.test.ts')" = 82649386dad2690aaa2f40a1318bcb1019605a41
test "$(git hash-object --no-filters 'packages/coding-agent/test/task/executor-subagent-reminders.test.ts')" = 08895ccdb12b202abb43a20002fb1758b356d3c5
 printf 'Verified all 14 changed blobs of %s (tree 558f4f764f917089635318aae55aa7ad1cf2b435)\n' "$member"
 curl -qfsSL --max-time 120 https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-1.4.5.tgz -o "$p/bun.tgz"
 test "$(openssl dgst -sha512 -binary "$p/bun.tgz" | openssl base64 -A)" = 'IWX9BELoGHAUtMonkeSaNaZwXzRk+oDw6Mk+HBFXd3KHYIBNBsIGRupMZPcgNoDbJpLu6gAJjIoIVPZtt1aJ1g=='
 tar -xzf "$p/bun.tgz" --strip-components=2 -C "$p/bin" package/bin/bun
 "$p/bin/bun" --version
 env PATH="$p/bin:$PATH" /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
 cp "${addons[0]}" packages/natives/native/
 env PATH="$p/bin:$PATH" "$p/bin/bun" scripts/ci-release-build-binaries.ts --targets linux-x64
 cp packages/coding-agent/binaries/omp-linux-x64 "$p/goal-compiled-proof/omp"
)
sha256sum "$p/goal-compiled-proof/omp" | tee /work/goal-proof/signed-executable.sha256
hash=$(cut -d' ' -f1 /work/goal-proof/signed-executable.sha256)
tar -czf "$p/inputs/compiled-member" -C "$p" goal-compiled-proof/omp
cp "$RT_INPUTS/goal-driver" "$p/inputs/goal-driver"
env RT_INPUTS="$p/inputs" bash "$RT_INPUTS/green-runner" "$member" "$hash"
