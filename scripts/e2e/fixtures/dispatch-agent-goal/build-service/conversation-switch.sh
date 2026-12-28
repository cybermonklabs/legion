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
mkdir -p "$p/m3"
tar -xzf "$RT_INPUTS/m3-compiled" --strip-components=1 -C "$p/m3" goal-compiled-proof/omp
printf '%s  %s\n' 247f12824726524699915d1e319876fe7bfbc83d2601870e0e3eca68a2f94e4e "$p/m3/omp" | sha256sum --check --strict
"$p/m3/omp" --version
printf 'Secondary native agent: 86c6b2e5d0e921b9c15100a2a8543ae2dcd148dd\n'
sha256sum "$p/m3/omp" | tee /work/goal-proof/secondary.sha256
cd "$RT_SECOND_ROOT"
cp "$RT_INPUTS/goal-driver" scripts/e2e/dispatch-agent-goal.ts
cat >/work/goal-proof/switch.patch <<'SWITCH_PROBE'
--- a/scripts/e2e/dispatch-agent-goal.ts
+++ b/scripts/e2e/dispatch-agent-goal.ts
@@ -19,8 +19,8 @@
   waitFor,
 } from "./lib/live-conversation-runtime";
 
-const oldPin = "18.18.6-sami.20261221-233719";
-const oldExecutableSHA256 = "be942160f50865cbacd1672a38f31f900f9e63e3e22e710f6c4d94cbe809fa70";
+const oldPin = "19.4.8";
+const oldExecutableSHA256 = "247f12824726524699915d1e319876fe7bfbc83d2601870e0e3eca68a2f94e4e";
 const terminalRefusal = /\b(?:only\b[^.\n]*\bterminal|terminal[- ]only)\b/i;
 const startupPrompt = "Reply CONVERSATION-CLAUDE-READY and call no tools.";
 const initialObjective = "Count the three blue paper kites in this fixture.";
@@ -172,7 +172,7 @@
 type Send = { id: string; url: string; request: Fields; source: string };
 
 async function send(page: Page, origin: string, session: string, command: string): Promise<Send> {
-  const composer = page.getByTestId("agent-composer");
+  const composer = page.locator(`[data-testid="agent-live-view"][data-front="true"][data-session-id="${session}"]`).getByTestId("agent-composer");
   await composer.locator("textarea").fill(command);
   const path = sessionPath(session, "messages");
   const [response] = await Promise.all([
@@ -374,6 +374,103 @@
       await view.open(rig.pi.id);
       const page = view.page;
       const thread = page.getByTestId("agent-thread");
+      if (process.env.GOAL_SWITCH === "1") {
+        assert.ok(unsupportedPi);
+        const A = rig.pi, B = unsupportedPi;
+        const blue = `Review fixture issue TEST-52. ${initialObjective}`;
+        const yellow = `Review fixture issue TEST-53. ${newObjective}`;
+        const green = `Review fixture issue TEST-54. ${queuedObjective}`;
+        const native = async (host: Runtime) => {
+          const id = (await rpc(host, {type:"get_state"}, "response", signal)).sessionId;
+          assert.equal(id, host.id);
+          const goal = await readGoal(host);
+          if (goal === null) return {id, goal:null};
+          const {id:goalId, objective, status} = fields(goal);
+          assert.ok(typeof goalId === "string" && goalId.length);
+          assert.equal(status,"active");
+          return {id, goal:{goalId,objective,status}};
+        };
+        const pane = (host:Runtime) => page.locator(`[data-testid="agent-live-view"][data-front="true"][data-active-pane="true"][data-session-id="${host.id}"]`);
+        const select = async (host:Runtime) => {
+          const row = page.locator(`[data-testid="open-agent-row"][data-open-agent="${host.id}"]`);
+          await row.locator(`a[href="/agents/${host.id}/live"]`).click({timeout});
+          await page.waitForURL(`${rig.url}/agents/${host.id}/live`,{timeout});
+          await pane(host).getByTestId("agent-composer").waitFor({timeout});
+          assert.equal(await page.evaluate(() => performance.timeOrigin), documentStart, "Same browser document across agent switches");
+        };
+        const check = async (host:Runtime, value:string, sent:Send) => {
+          const journal = new Journal(host.transcript);
+          const row=await waitFor("tagged user turn on the intended agent", async () =>
+            (await journal.read()).find(({message}) => fields(message).tag===sent.id && fields(message).role==="user" && textContent(fields(message).content)===value),timeout,signal);
+          await idle(host,signal);
+          const result=await native(host);
+          assert.equal(result.goal?.objective,value);
+          assert.equal(objectiveTurns(value).length,1);
+          return {sent, line:row.line, result};
+        };
+        const show=async (host:Runtime,value:string) => {
+          const sent=await send(page,rig.url,host.id,"/goal show");
+          const reply=await commandReply(page,rig,host.id,sent,"ran");
+          assert.ok(reply.body.includes(value) && reply.body.includes("Status: active"));
+          await pane(host).getByTestId("agent-thread").getByText(`Objective: ${value}`,{exact:false}).first().waitFor({timeout});
+          return {sent:sent.id,reply};
+        };
+        assert.equal((await native(A)).goal,null);
+        assert.equal((await native(B)).goal,null);
+        await view.open(B.id);
+        const documentStart=await page.evaluate(() => performance.timeOrigin);
+        await select(A);
+        const first = await check(A,blue,await send(page,rig.url,A.id,`/goal ${blue}`));
+        const emptyB = await native(B);
+        assert.equal(emptyB.goal,null);
+        record("First recipient gets a native issue goal, untouched peer stays empty",{first,emptyB});
+        await select(B);
+        const second=await check(B,yellow,await send(page,rig.url,B.id,`/goal ${yellow}`));
+        assert.notEqual(first.result.goal?.goalId,second.result.goal?.goalId);
+        assert.deepEqual(await native(A),first.result);
+        const visibleB=await show(B,yellow);
+        record("Second supported recipient gets its own goal and visible status",{second,visibleB,a:await native(A)});
+        await select(A);
+        const visibleA=await show(A,blue);
+        assert.deepEqual(await native(B),second.result);
+        record("Returning to the first agent reads its own initial goal",{visibleA,a:await native(A),b:await native(B)});
+        fixture.hold();
+        let pending:Send;
+        try {
+          await send(page,rig.url,A.id,holdPrompt);
+          await waitFor("first agent busy",async()=>seen(holdPrompt)[0],timeout,signal);
+          pending=await send(page,rig.url,A.id,`/goal set ${green}`);
+          await waitFor("steer queued on original recipient",async()=>{
+            const now=await state();
+            assert.equal(now.sessionId,A.id);
+            assert.equal(now.isStreaming,true);
+            const q=fields(now.queuedMessages).steering;
+            return Array.isArray(q)&&q.includes(green)?true:undefined;
+          },timeout,signal);
+          await select(B);
+          assert.deepEqual(await native(B),second.result);
+          assert.equal(seen(green).length,0);
+        } finally { fixture.release(); }
+        const finalA=await check(A,green,pending);
+        assert.deepEqual(await native(B),second.result);
+        const stillB=await show(B,yellow);
+        record("An in-flight goal stays on A after switching to B",{finalA,stillB,b:await native(B)});
+        const before=fixture.arrivals;
+        const forbidden=await page.request.post(pending.url,{headers:{"X-Dispatch-User":restricted,"Dispatch-Message-Source":pending.source,"Idempotency-Key":crypto.randomUUID()},data:pending.request,timeout});
+        const denial=fields(await forbidden.json());
+        assert.equal(forbidden.status(),403); assert.equal(denial.code,"RESTRICTED_MEMBER");
+        assert.equal(fixture.arrivals,before);
+        assert.deepEqual(await native(A),finalA.result); assert.deepEqual(await native(B),second.result);
+        record("Restricted replay to the prior agent changes neither one",{status:forbidden.status(),denial});
+        await select(A);
+        const finalVisible=await show(A,green);
+        const ids = async (runtime:Runtime) => (await new Journal(runtime.transcript).read()).filter(({message})=>fields(message).role==="user").map(({message})=>fields(message).tag).filter(v=>[first.sent.id,second.sent.id,pending.id].includes(v));
+        const aTags=await ids(A), bTags=await ids(B);
+        assert.deepEqual(aTags,[first.sent.id,pending.id]); assert.deepEqual(bTags,[second.sent.id]);
+        assert.deepEqual(fixture.requests.filter(({phase,input})=>phase==="unexpected" || input.split("\n").some(line=>line.startsWith("/goal "))),[]);
+        record("Both native journals contain exactly their own command IDs",{aTags,bTags,finalVisible,a:await native(A),b:await native(B)});
+        return 0;
+      }
       const submit = (command: string) => send(page, rig.url, rig.pi.id, command);
       const reply = (sent: Send, outcome: "ran" | "refused") =>
         commandReply(page, rig, rig.pi.id, sent, outcome).then(({ body }) => body);
@@ -752,7 +849,7 @@
   const interrupt = () => cancel.abort(new Error("The browser proof was interrupted"));
   process.on("SIGINT", interrupt);
   process.on("SIGTERM", interrupt);
-  const expectedCases = baseline ? 3 : 10;
+  const expectedCases = process.env.GOAL_SWITCH === "1" ? 6 : baseline ? 3 : 10;
   const cases: { name: string; details: unknown }[] = [];
   const record = (name: string, details: unknown) => {
     cases.push({ name, details });
--- a/scripts/e2e/envoy-session-delivery.sh
+++ b/scripts/e2e/envoy-session-delivery.sh
@@ -1416,14 +1416,14 @@
   [[ "$label" == pi ]] || omp_bin=$unsupported_omp
   launches[$label]=$((launches[$label] + 1))
   open_stdin "$label"
-  local -a args=(--mode rpc --no-ui --model "anthropic/$model" --thinking off --cwd "${home[$label]}/cwd"
+  local -a args=(--mode rpc-ui --no-ui --model "anthropic/$model" --thinking off --cwd "${home[$label]}/cwd"
     --session-dir "${home[$label]}/sessions" --no-extensions --no-rules --no-lsp
     --no-title --append-system-prompt "$pi_note" -e "$pi_plugin")
   if [[ "$label" == pi && -n "$conversation_fixtures" ]]; then
     args+=(--skills=conversation-test-fixture --tools bash -e "$repo_root/scripts/e2e/lib/live-conversation-pi.ts"
       --config "${home[$label]}/config/settings.yaml")
   else
-    args+=(--no-skills --no-tools)
+    args+=(--no-skills --tools bash)
   fi
   [[ -z "$resume" ]] || args+=(--resume "$resume")
   (isolated_exec ANTHROPIC_BASE_URL HOME="${home[$label]}/home" TMPDIR="${home[$label]}/tmp" OMP_SESSION_STORAGE=file "${base_url_env[@]}" \
SWITCH_PROBE
git apply --no-index /work/goal-proof/switch.patch
cp scripts/e2e/dispatch-agent-goal.ts "$p/inputs/goal-driver"
sha256sum scripts/e2e/dispatch-agent-goal.ts scripts/e2e/envoy-session-delivery.sh
browser_status=0
env GOAL_SWITCH=1 LEGION_TEST_OMP="$p/m3/omp" RT_INPUTS="$p/inputs" bash "$RT_INPUTS/green-runner" "$member" "$hash" || browser_status=$?
cd "$p/build/oh-my-pi-$member"
native_status=0
env PATH="$p/bin:$PATH" "$p/bin/bun" test packages/coding-agent/test/rpc-goal.test.ts --test-name-pattern 'goal scope|typed /goal creates native state|typed /goal refuses stale input|typed /goal is refused when the host aborts' --timeout 60000 2>&1 | tee /work/goal-proof/native.log || native_status=$?
printf 'browser status %s native status %s\n' "$browser_status" "$native_status"
test "$browser_status" = 0 && test "$native_status" = 0
