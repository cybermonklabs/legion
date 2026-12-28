set -euo pipefail
cd "$RT_SECOND_ROOT"
test "$(git rev-parse HEAD)" = e95c55ec03dc77f3301bedc4956b7d3d5856874b
printf '%s  %s\n' 456bcf576da6be0b99f278092762f498837e3cf9d7aac71502faad978bbf949d scripts/e2e/envoy-session-delivery.sh | sha256sum --check --strict
printf 'Current Dispatch application and server %s\n' "$(git rev-parse HEAD)"
cat > /work/goal-proof/second-process.patch <<'EXTRA_RUNTIME'
--- a/scripts/e2e/envoy-session-delivery.sh
+++ b/scripts/e2e/envoy-session-delivery.sh
@@ -303,4 +303,6 @@
 #                                 session runs, which that endpoint must list for the key
 #   SESSION_DELIVERY_OMP          Oh My Pi (default: omp on PATH, else /opt/omp/bin/omp)
+#   SESSION_DELIVERY_UNSUPPORTED_OMP  optional second Oh My Pi executable with
+#                                 --serve --conversation-fixtures
 #   SESSION_DELIVERY_MODEL        default claude-haiku-4-5 (Oh My Pi gets anthropic/<model>)
 #   SESSION_DELIVERY_CLAUDE_CODE  the Claude Code version bunx runs (default: the worker image's
@@ -471,4 +473,6 @@
 [[ -n "$serve" || -z "$conversation_fixtures" ]] ||
   refuse "--conversation-fixtures requires --serve"
+[[ -z "${SESSION_DELIVERY_UNSUPPORTED_OMP:-}" || ( -n "$serve" && -n "$conversation_fixtures" ) ]] ||
+  refuse "SESSION_DELIVERY_UNSUPPORTED_OMP requires --serve and --conversation-fixtures"
 [[ -z "$native_attachments" || ( -n "$conversation_fixtures" && -z "$log_model_requests" ) ]] ||
   refuse "--native-attachments needs --conversation-fixtures and uses its own loopback model"
@@ -586,4 +590,6 @@
   refuse "SESSION_DELIVERY_WEB_DIST=$SESSION_DELIVERY_WEB_DIST is Dispatch's web app, and only --serve serves a page; give it with --serve"
 prebuilt_input prebuilt_web SESSION_DELIVERY_WEB_DIST web
+prebuilt_input unsupported_omp SESSION_DELIVERY_UNSUPPORTED_OMP program
+readonly unsupported_omp unsupported_omp_sha256
 readonly prebuilt_natsd prebuilt_fixturebuckets prebuilt_dispatch prebuilt_oidc_issuer prebuilt_listener prebuilt_legion prebuilt_web
 readonly prebuilt_natsd_sha256 prebuilt_fixturebuckets_sha256 prebuilt_dispatch_sha256 prebuilt_oidc_issuer_sha256 prebuilt_listener_sha256 prebuilt_legion_sha256 prebuilt_web_sha256
@@ -744,5 +750,5 @@
   trap - EXIT
   set +e
-  for label in pi cc codex; do close_fd "$label"; stop_label "$label"; done
+  for label in pi cc codex unsupported-pi; do close_fd "$label"; stop_label "$label"; done
   stop_label native-model
   stop_codex
@@ -891,4 +897,5 @@
 [[ -z "$prebuilt_legion" ]] || note_prebuilt "legion, the bridge," SESSION_DELIVERY_LEGION_BIN "$prebuilt_legion" "$prebuilt_legion_sha256"
 [[ -z "$prebuilt_web" ]] || note_prebuilt "Dispatch's web app" SESSION_DELIVERY_WEB_DIST "$prebuilt_web" "$prebuilt_web_sha256"
+[[ -z "$unsupported_omp" ]] || note "unsupported Oh My Pi: $unsupported_omp (sha256 $unsupported_omp_sha256)"
 tree=$repo_root
 tree_label="this checkout ($(cd "$repo_root" && git rev-parse --short HEAD 2>/dev/null || echo unknown) plus the working copy)"
@@ -1333,5 +1340,5 @@
 
 prepare_session() {
-  local label=$1
+  local label=$1 proxy_label=${2:-$1}
   home[$label]="$work/sessions/$label"
   mkdir -p "${home[$label]}/home/.config/legion" "${home[$label]}/home/.omp" "${home[$label]}/cwd" \
@@ -1341,5 +1348,5 @@
   local dispatch_section='{enabled: false}'
   [[ -z "$serve" ]] || dispatch_section='{enabled: true, serverUrl: $server, token: $token}'
-  jq -n --arg url "$(listener_url shared)" --arg nats "nats://127.0.0.1:${proxy_port[proxy-$label]}" \
+  jq -n --arg url "$(listener_url shared)" --arg nats "nats://127.0.0.1:${proxy_port[proxy-$proxy_label]}" \
     --arg server "$dispatch_url" --arg token "$agent_token" \
     "{envoy: {url: \$url, natsUrls: [\$nats]}, dispatch: $dispatch_section}" >"$config"
@@ -1348,4 +1355,5 @@
 }
 for label in "${selected_sessions[@]}"; do prepare_session "$label"; done
+[[ -z "$unsupported_omp" ]] || prepare_session unsupported-pi pi
 native_model_url=""
 if [[ -n "$native_attachments" ]]; then
@@ -1405,28 +1413,29 @@
 
 start_pi() {
-  local resume=${1:-}
-  launches[pi]=$((launches[pi] + 1))
-  open_stdin pi
-  local -a args=(--mode rpc --no-ui --model "anthropic/$model" --thinking off --cwd "${home[pi]}/cwd"
-    --session-dir "${home[pi]}/sessions" --no-extensions --no-rules --no-lsp
+  local label=$1 resume=${2:-} omp_bin=$omp
+  [[ "$label" == pi ]] || omp_bin=$unsupported_omp
+  launches[$label]=$((launches[$label] + 1))
+  open_stdin "$label"
+  local -a args=(--mode rpc --no-ui --model "anthropic/$model" --thinking off --cwd "${home[$label]}/cwd"
+    --session-dir "${home[$label]}/sessions" --no-extensions --no-rules --no-lsp
     --no-title --append-system-prompt "$pi_note" -e "$pi_plugin")
-  if [[ -n "$conversation_fixtures" ]]; then
+  if [[ "$label" == pi && -n "$conversation_fixtures" ]]; then
     args+=(--skills=conversation-test-fixture --tools bash -e "$repo_root/scripts/e2e/lib/live-conversation-pi.ts"
-      --config "${home[pi]}/config/settings.yaml")
+      --config "${home[$label]}/config/settings.yaml")
   else
     args+=(--no-skills --no-tools)
   fi
   [[ -z "$resume" ]] || args+=(--resume "$resume")
-  (isolated_exec ANTHROPIC_BASE_URL HOME="${home[pi]}/home" TMPDIR="${home[pi]}/tmp" OMP_SESSION_STORAGE=file "${base_url_env[@]}" \
-    ENVOY_HEARTBEAT_MS="$heartbeat_ms" ANTHROPIC_API_KEY="$anthropic_key" -- setsid "$omp" "${args[@]}") \
-    <"${home[pi]}/stdin" >"$(rpc_log pi)" 2>"$(err_log pi)" &
-  pid[pi]=$!
-  rpc_send pi "{\"type\":\"get_state\",\"id\":\"state-${launches[pi]}\"}"
-  await pi "$(err_log pi)" 90 rpc_frame pi response "state-${launches[pi]}"
+  (isolated_exec ANTHROPIC_BASE_URL HOME="${home[$label]}/home" TMPDIR="${home[$label]}/tmp" OMP_SESSION_STORAGE=file "${base_url_env[@]}" \
+    ENVOY_HEARTBEAT_MS="$heartbeat_ms" ANTHROPIC_API_KEY="$anthropic_key" -- setsid "$omp_bin" "${args[@]}") \
+    <"$(stdin_path "$label")" >"$(rpc_log "$label")" 2>"$(err_log "$label")" &
+  pid[$label]=$!
+  rpc_send "$label" "{\"type\":\"get_state\",\"id\":\"state-${launches[$label]}\"}"
+  await "$label" "$(err_log "$label")" 90 rpc_frame "$label" response "state-${launches[$label]}"
   local state
-  state=$(rpc_frame pi response "state-${launches[pi]}")
-  sid[pi]=$(jq -r '.data.sessionId' <<<"$state")
-  add_transcript pi "$(jq -r '.data.sessionFile' <<<"$state")"
-  note "omp (pid ${pid[pi]}) session ${sid[pi]}${resume:+, resumed from ${resume}}"
+  state=$(rpc_frame "$label" response "state-${launches[$label]}")
+  sid[$label]=$(jq -r '.data.sessionId' <<<"$state")
+  add_transcript "$label" "$(jq -r '.data.sessionFile' <<<"$state")"
+  note "omp (pid ${pid[$label]}) session ${sid[$label]}${resume:+, resumed from ${resume}}"
 }
 
@@ -1615,5 +1624,5 @@
 
 begin sessions
-if selected pi; then start_pi; fi
+if selected pi; then start_pi pi; fi
 if selected cc; then start_cc fresh; fi
 if selected codex; then start_codex; fi
@@ -1634,4 +1643,12 @@
   add_transcript cc "$cc_file"
   note "cc: $(session_view cc); transcript ${transcript[cc]}"
+  if [[ -n "$unsupported_omp" ]]; then
+    start_pi unsupported-pi
+    [[ -n "${sid[unsupported-pi]}" && "${sid[unsupported-pi]}" != null &&
+       "${sid[unsupported-pi]}" != "${sid[pi]}" && "${sid[unsupported-pi]}" != "${sid[cc]}" &&
+       "${transcript[unsupported-pi]}" == "${home[unsupported-pi]}/sessions/"* ]] ||
+      fail "unsupported Oh My Pi did not report its own session ID and transcript"
+    await unsupported-pi "$(err_log unsupported-pi)" 90 registered shared "${sid[unsupported-pi]}"
+  fi
 else
   if selected pi; then rpc_send pi "$(setup_prompt pi)"; fi
@@ -1707,5 +1724,5 @@
 }
 write_manifest() {
-  local codex_section=null
+  local codex_section=null unsupported_pi_section=null
   if [[ -n "${sid[codex]:-}" ]]; then
     codex_section=$(jq -n --arg id "${sid[codex]}" --arg transcript "${transcript[codex]}" --arg home "${home[codex]}" \
@@ -1719,4 +1736,10 @@
         pluginVersion: $pluginVersion, standin: $standin}')
   fi
+  if [[ -n "$unsupported_omp" ]]; then
+    unsupported_pi_section=$(jq -n --arg id "${sid[unsupported-pi]}" --arg transcript "${transcript[unsupported-pi]}" \
+      --arg home "${home[unsupported-pi]}" --arg fifo "$(stdin_path unsupported-pi)" \
+      --arg rpcLog "$(rpc_log unsupported-pi)" --arg stderr "$(err_log unsupported-pi)" \
+      '{id: $id, transcript: $transcript, home: $home, fifo: $fifo, rpcLog: $rpcLog, stderr: $stderr}')
+  fi
   jq -n --arg url "$dispatch_url" --arg person "$dispatch_person" --arg listener "$(listener_url shared)" \
     --arg pi "${sid[pi]}" --arg cc "${sid[cc]}" --arg piFile "${transcript[pi]}" --arg ccFile "${transcript[cc]}" \
@@ -1729,4 +1752,5 @@
     --argjson stackPid "$$" --arg dispatchLog "$work/logs/dispatch.log" --arg manifest "$work/conversation.json" \
     --argjson piLaunches "${launches[pi]}" --argjson ccLaunches "${launches[cc]}" --argjson codex "$codex_section" \
+    --argjson unsupportedPi "$unsupported_pi_section" \
     '{url: $url, person: $person, listener: $listener, plugins: $plugins, web: $web, issue: $issue, ccInbox: $ccInbox,
       ccRuntime: $ccRuntime,
@@ -1735,5 +1759,6 @@
       pi: {id: $pi, transcript: $piFile, home: $piHome, fifo: $piFifo, rpcLog: $piRpc, stderr: $piErr},
       cc: {id: $cc, transcript: $ccFile, home: $ccHome, fifo: $ccFifo, rpcLog: $ccRpc, stderr: $ccErr}}
-      + (if $codex == null then {} else {codex: $codex} end)' \
+      + (if $codex == null then {} else {codex: $codex} end)
+      + (if $unsupportedPi == null then {} else {unsupportedPi: $unsupportedPi} end)' \
     >"$work/conversation.json.tmp"
   mv -- "$work/conversation.json.tmp" "$work/conversation.json"
@@ -1823,5 +1848,5 @@
       kill_label pi KILL
       close_fd pi
-      start_pi "${transcript[pi]}"
+      start_pi pi "${transcript[pi]}"
       await pi "$(err_log pi)" 300 instance_id pi "$previous_pi_instance"
       restart_pi_requested=0
@@ -2067,5 +2092,5 @@
       note "upgrade: both sessions resume on this run's pi-envoy and claude-envoy, after the window's events were stored"
     fi
-    start_pi "${transcript[pi]}"
+    start_pi pi "${transcript[pi]}"
     start_cc resume
     ;;
@@ -2142,5 +2167,5 @@
     publish_rest g "$via"
     sleep 3
-    start_pi "${transcript[pi]}"
+    start_pi pi "${transcript[pi]}"
     [[ "${sid[pi]}" == "$was" ]] ||
       fail "the resumed Oh My Pi session is ${sid[pi]}, not the ${was} it was stopped as"
EXTRA_RUNTIME
git apply --no-index /work/goal-proof/second-process.patch
work52=$(mktemp -d "$TMPDIR/goal-current.XXXXXXXX")
cp "$RT_INPUTS/goal-driver" "$work52/goal-driver"
cat > /work/goal-proof/durable.patch <<'DURABLE'
--- a/goal-driver
+++ b/goal-driver
@@ -787,4 +787,37 @@
     );
     assert.equal(cases.length, expectedCases, "The selected run accounted for every case");
+    const logText = await readFile(join(work, "stack.log"), "utf8");
+    const db = /^Dispatch database\s+(session_delivery_\d+_[a-f0-9]{6})$/m.exec(logText)?.[1];
+    assert.ok(db?.startsWith(`session_delivery_${rig.stackPid}_`));
+    const probeDsn = new URL(dsn);
+    probeDsn.pathname = `/${db}`;
+    const check = Bun.spawnSync(["psql", "-XqAt", "--dbname", probeDsn.href, "-v", "ON_ERROR_STOP=1"], {
+      env:{PATH:process.env.PATH}, stdin:Buffer.from(`BEGIN READ ONLY;
+      select coalesce(json_agg(row_to_json(q)), '[]'::json) from (
+       select m.id, m.target, m.body, d.attempt, d.session_id, d.delivery, d.accepted_at is not null as accepted,
+              d.state, d.command_outcome, d.command_outcome_at is not null as stamped, d.reply_id, r.body as reply
+       from messages m join message_deliveries d on d.message_id=m.id
+       left join messages r on r.id=d.reply_id
+       where m.body like '/goal%' or m.body in ('/model','/compact') order by d.created_at
+      ) q; COMMIT;`) });
+    assert.equal(check.exitCode,0,check.stderr.toString());
+    const saved=blocks(JSON.parse(check.stdout.toString()));
+    await writeFile(join(evidence,"durable.json"),JSON.stringify(saved,null,2));
+    assert.ok(saved.length>0);
+    const terminal=saved.filter(row=>row.command_outcome==="refused" && text(row.reply).includes("terminal"));
+    assert.equal(terminal.length,1);
+    const savedRefusal=fields(fields(cases.at(-1)?.details).refusal);
+    assert.equal(terminal[0].reply_id,savedRefusal.id);
+    assert.equal(terminal[0].stamped,true);
+    assert.equal(terminal[0].accepted,true);
+    assert.equal(terminal[0].session_id,baseline?rig.pi.id:rig.unsupportedPi?.id);
+    if(!baseline) {
+      const created=fields(fields(cases[1].details).created);
+      const found=saved.filter(row=>row.id===created.id && row.accepted && row.session_id===rig.pi.id);
+      assert.equal(found.length,1);
+      assert.ok(saved.some(row=>row.session_id===rig.pi.id && row.body==="/goal show" && row.command_outcome==="ran" && text(row.reply).includes(initialObjective)));
+    }
+    console.log(`Read ${saved.length} durable deliveries in ${db}, refusal ${terminal[0].reply_id}`);
+
   } catch (error) {
     status = 2;
DURABLE
(cd "$work52" && git apply --no-index /work/goal-proof/durable.patch)
sed 's/7bc520796b33e63fee2af89ef22a0a2d0b641341/e95c55ec03dc77f3301bedc4956b7d3d5856874b/g' "$RT_INPUTS/red-runner" >"$work52/red.sh"
sed 's/7bc520796b33e63fee2af89ef22a0a2d0b641341/e95c55ec03dc77f3301bedc4956b7d3d5856874b/g' "$RT_INPUTS/green-runner" >"$work52/green.sh"
set -euo pipefail

(
  p=$(mktemp -d "${TMPDIR:?}/goal52-worker.XXXXXXXX")
  cd "$p"
  tag=v18.18.6-sami.20261226-171551
  curl -qfsSL --max-time 120 "https://github.com/cybermonklabs/oh-my-pi/releases/download/$tag/omp-$tag-linux-x64.tar.gz" -o "$p/official.tar.gz"
  printf '%s  %s\n' 3789e6172d0a9002c8bfe6f43cfe2f714d79f2555ed1c08276da991a61376738 "$p/official.tar.gz" | sha256sum --check --strict
  tar -xzf "$p/official.tar.gz" --no-same-owner --strip-components=1 -C "$p"
  printf '%s  %s\n' 932ee072a5c3fe0b6700bb4f08212ab308d80b8d8f17bed0dc07381981a33120 "$p/bin/omp" | sha256sum --check --strict
  printf 'worker %s\n' "$tag"
  sha256sum "$p/official.tar.gz" "$p/bin/omp"
  cp "$work52/goal-driver" goal-driver
  cat >/work/goal-proof/worker.patch <<'CONTROL'
--- a/goal-driver
+++ b/goal-driver
@@ -19,8 +19,8 @@
   waitFor,
 } from "./lib/live-conversation-runtime";
 
-const oldPin = "18.18.6-sami.20261221-233719";
-const oldExecutableSHA256 = "be942160f50865cbacd1672a38f31f900f9e63e3e22e710f6c4d94cbe809fa70";
+const oldPin = "18.18.6-sami.20261226-171551";
+const oldExecutableSHA256 = "932ee072a5c3fe0b6700bb4f08212ab308d80b8d8f17bed0dc07381981a33120";
 const terminalRefusal = /\b(?:only\b[^.\n]*\bterminal|terminal[- ]only)\b/i;
 const startupPrompt = "Reply CONVERSATION-CLAUDE-READY and call no tools.";
 const initialObjective = "Count the three blue paper kites in this fixture.";
CONTROL
  git apply --no-index /work/goal-proof/worker.patch
  rc=0
  env LEGION_TEST_OMP="$p/bin/omp" RT_INPUTS="$p" bash "$work52/red.sh" || rc=$?
  printf 'worker: browser control status %s\n' "$rc"
  test "$rc" = 1
  jq -se --arg tag "${tag#v}" --arg digest 932ee072a5c3fe0b6700bb4f08212ab308d80b8d8f17bed0dc07381981a33120 '[.[]|select(.baseline==true and .pin==$tag and .executableSHA256==$digest and .status==1 and (.cases|length)==3 and .cases[-1].details.goal==null and (.cases[-1].details.refusal.body|contains("terminal")))]|length == 1' /work/goal-proof/dispatch-agent-goal.*/report.json
)
(
  p=$(mktemp -d "${TMPDIR:?}/goal52-session.XXXXXXXX")
  cd "$p"
  tag=v18.18.6-sami.20261226-071350
  curl -qfsSL --max-time 120 "https://github.com/cybermonklabs/oh-my-pi/releases/download/$tag/omp-$tag-linux-x64.tar.gz" -o "$p/official.tar.gz"
  printf '%s  %s\n' f74ffa68c8d563447ba592f5f1de0ca3402eebf8366a134aa1e02972da6c9d5a "$p/official.tar.gz" | sha256sum --check --strict
  tar -xzf "$p/official.tar.gz" --no-same-owner --strip-components=1 -C "$p"
  printf '%s  %s\n' 6a3efba084ecc6c1957d4fbc5cdbdaba269aec2604580746c9d73006040de6f4 "$p/bin/omp" | sha256sum --check --strict
  printf 'session %s\n' "$tag"
  sha256sum "$p/official.tar.gz" "$p/bin/omp"
  cp "$work52/goal-driver" goal-driver
  cat >/work/goal-proof/session.patch <<'CONTROL'
--- a/goal-driver
+++ b/goal-driver
@@ -19,8 +19,8 @@
   waitFor,
 } from "./lib/live-conversation-runtime";
 
-const oldPin = "18.18.6-sami.20261221-233719";
-const oldExecutableSHA256 = "be942160f50865cbacd1672a38f31f900f9e63e3e22e710f6c4d94cbe809fa70";
+const oldPin = "18.18.6-sami.20261226-071350";
+const oldExecutableSHA256 = "6a3efba084ecc6c1957d4fbc5cdbdaba269aec2604580746c9d73006040de6f4";
 const terminalRefusal = /\b(?:only\b[^.\n]*\bterminal|terminal[- ]only)\b/i;
 const startupPrompt = "Reply CONVERSATION-CLAUDE-READY and call no tools.";
 const initialObjective = "Count the three blue paper kites in this fixture.";
CONTROL
  git apply --no-index /work/goal-proof/session.patch
  rc=0
  env LEGION_TEST_OMP="$p/bin/omp" RT_INPUTS="$p" bash "$work52/red.sh" || rc=$?
  printf 'session: browser control status %s\n' "$rc"
  test "$rc" = 1
  jq -se --arg tag "${tag#v}" --arg digest 6a3efba084ecc6c1957d4fbc5cdbdaba269aec2604580746c9d73006040de6f4 '[.[]|select(.baseline==true and .pin==$tag and .executableSHA256==$digest and .status==1 and (.cases|length)==3 and .cases[-1].details.goal==null and (.cases[-1].details.refusal.body|contains("terminal")))]|length == 1' /work/goal-proof/dispatch-agent-goal.*/report.json
)
set -euo pipefail
member=b280a92b1346567583f55787b01b69cf522d8902
release=v18.18.6-sami.20261226-171551
p=$(mktemp -d "${TMPDIR:?}/goal52-signed.XXXXXXXX")
mkdir -p "$p/runtime" "$p/home" "$p/native" "$p/build" "$p/bin" "$p/inputs" "$p/goal-compiled-proof"
test "$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)" = e95c55ec03dc77f3301bedc4956b7d3d5856874b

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
cp "$work52/goal-driver" "$p/inputs/goal-driver"
env RT_INPUTS="$p/inputs" bash "$work52/green.sh" "$member" "$hash"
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
env RT_INPUTS="$p/inputs" bash "$work52/green.sh" "$member" "$hash"
