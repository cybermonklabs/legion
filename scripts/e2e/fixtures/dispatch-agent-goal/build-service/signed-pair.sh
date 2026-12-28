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
cd "$RT_SECOND_ROOT"
cat > /work/goal-proof/continuation.patch <<'GOAL_EXTRA'
--- a/scripts/e2e/dispatch-agent-goal.ts
+++ b/scripts/e2e/dispatch-agent-goal.ts
@@ -432,6 +432,12 @@
       assert.equal(await readGoal(), null);
       record("initial /goal show reads empty goal", { advertised, empty, goal: null });
 
+      assert.ok(unsupportedPi);
+      const siblingState = await rpc(unsupportedPi, { type: "get_state" }, "response", signal);
+      assert.equal(siblingState.sessionId, unsupportedPi.id);
+      const siblingBefore = await readGoal(unsupportedPi);
+      assert.equal(siblingBefore, null);
+      const beforeCreation = fixture.requests.length;
       const created = await submit(`/goal ${initialObjective}`);
       const firstTurn = await oneTurn(initialObjective, created);
       const firstGoal = await activeGoal(initialObjective);
@@ -441,6 +447,21 @@
         firstGoal,
       });
 
+      const firstContinuation = await waitFor(
+        "one autonomous turn without another send",
+        async () => fixture.requests.slice(beforeCreation).find(({ input, phase }) =>
+          phase === "turn" && input.includes("Continue active goal.") && input.includes(initialObjective)),
+        timeout, signal
+      );
+      assert.notEqual(firstTurn.id, firstContinuation.id);
+      await idle(rig.pi, signal);
+      const siblingAfter = await readGoal(unsupportedPi);
+      assert.equal(siblingAfter, null);
+      assert.deepEqual(await activeGoal(initialObjective), firstGoal);
+      record("Dispatch starts a second turn without more input, sibling remains empty", {
+        target: rig.pi.id, sibling: unsupportedPi.id, siblingBefore, siblingAfter,
+        sent: created.id, firstTurn, firstGoal, continuation: firstContinuation.id,
+      });
       const shown = await reply(await submit("/goal show"), "ran");
       assert.ok(shown.includes(initialObjective), "Show reports the active objective");
       assert.deepEqual(await activeGoal(initialObjective), firstGoal);
@@ -574,6 +595,23 @@
       assert.ok(unsupportedPi);
       const supportedGoalBefore = await activeGoal(queuedObjective);
       assert.deepEqual(supportedGoalBefore, beforeDenial);
+      const afterCompact = fixture.requests.length;
+      const afterPrompt = await submit(startupPrompt);
+      const afterContinuation = await waitFor(
+        "continuation after the post-compaction prompt",
+        async () => fixture.requests.slice(afterCompact).find(({ input, phase }) =>
+          phase === "turn" && input.includes("Continue active goal.") && input.includes(queuedObjective)),
+        timeout, signal
+      );
+      await idle(rig.pi, signal);
+      assert.deepEqual(await activeGoal(queuedObjective), supportedGoalBefore);
+      assert.equal(await readGoal(unsupportedPi), null);
+      assert.equal(fixture.requests.filter(({input,phase}) =>
+        phase === "turn" && input.split("\n").some(line => line.startsWith("/goal "))).length, 0);
+      record("The same goal continues after compaction and a new prompt", {
+        target: rig.pi.id, sibling: unsupportedPi.id, sent: afterPrompt.id,
+        continuing: afterContinuation.id, active: supportedGoalBefore,
+      });
       await view.open(unsupportedPi.id);
       assert.equal(
         (await rpc(unsupportedPi, { type: "get_state" }, "response", signal)).sessionId,
@@ -752,7 +790,7 @@
   const interrupt = () => cancel.abort(new Error("The browser proof was interrupted"));
   process.on("SIGINT", interrupt);
   process.on("SIGTERM", interrupt);
-  const expectedCases = baseline ? 3 : 10;
+  const expectedCases = baseline ? 3 : 12;
   const cases: { name: string; details: unknown }[] = [];
   const record = (name: string, details: unknown) => {
     cases.push({ name, details });
--- a/scripts/e2e/envoy-session-delivery.sh
+++ b/scripts/e2e/envoy-session-delivery.sh
@@ -1369,7 +1369,7 @@
 fi
 if selected pi && [ -d "$natives" ]; then ln -sfT "$natives" "${home[pi]}/home/.omp/natives"; fi
 if [[ -n "$conversation_fixtures" ]]; then
-  printf 'async:\n  enabled: true\ncompaction:\n  keepRecentTokens: 200\n' >"${home[pi]}/config/settings.yaml"
+  printf 'async:\n  enabled: true\ncompaction:\n  keepRecentTokens: 200\ngoal:\n  continuationModes: [interactive, rpc]\n' >"${home[pi]}/config/settings.yaml"
   pi_fixture_skill="${home[pi]}/cwd/.omp/skills/conversation-test-fixture"
   mkdir -p "$pi_fixture_skill"
   printf '%s\n' '---' 'name: conversation-test-fixture' \
@@ -1416,7 +1416,9 @@
   [[ "$label" == pi ]] || omp_bin=$unsupported_omp
   launches[$label]=$((launches[$label] + 1))
   open_stdin "$label"
-  local -a args=(--mode rpc --no-ui --model "anthropic/$model" --thinking off --cwd "${home[$label]}/cwd"
+  local mode=rpc
+  if [[ "$label" == pi ]]; then mode=rpc-ui; fi
+  local -a args=(--mode "$mode" --no-ui --model "anthropic/$model" --thinking off --cwd "${home[$label]}/cwd"
     --session-dir "${home[$label]}/sessions" --no-extensions --no-rules --no-lsp
     --no-title --append-system-prompt "$pi_note" -e "$pi_plugin")
   if [[ "$label" == pi && -n "$conversation_fixtures" ]]; then
GOAL_EXTRA
git apply --no-index /work/goal-proof/continuation.patch
cp scripts/e2e/dispatch-agent-goal.ts "$p/inputs/goal-driver"
sha256sum scripts/e2e/dispatch-agent-goal.ts scripts/e2e/envoy-session-delivery.sh
printf '%s\n' 'Additional run: target rpc-ui with interactive and rpc enabled, sibling unchanged'
env RT_INPUTS="$p/inputs" bash "$RT_INPUTS/green-runner" "$member" "$hash"
