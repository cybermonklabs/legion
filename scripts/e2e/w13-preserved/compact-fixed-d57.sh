set -euo pipefail
umask 077
git fetch --no-tags /work/in/source.bundle refs/heads/work/w13-combined
git switch --detach FETCH_HEAD
test "$(git rev-parse HEAD)" = dcb83c7c6eccc074d33457c7ca0927bda6178a36
test "$(git rev-parse HEAD^{tree})" = 6cbc7b297d5301a7481606e7a6db0c66e3a344c3
git log -1 --format="W13 tested %H tree %T"
report=/work/live-requests
mkdir -p "$report"
test "$(git write-tree)" = 6cbc7b297d5301a7481606e7a6db0c66e3a344c3
cat >"$report/reviewed.patch" <<'W13_EOF'
--- a/packages/envoy-client/src/dispatch-commands/codex-relay.ts
+++ b/packages/envoy-client/src/dispatch-commands/codex-relay.ts
@@ -1,3 +1,4 @@
+import { closeSync, constants, fstatSync, openSync, readSync } from "node:fs";
 import { appendFileSync, mkdirSync, readdirSync, renameSync, rmSync, writeFileSync } from "node:fs";
 import { basename, dirname, isAbsolute, join, resolve } from "node:path";
 import {
@@ -67,10 +68,104 @@
   reported: boolean;
 }
 
+interface RolloutTail {
+  readonly device: number;
+  readonly inode: number;
+  readonly size: number;
+  readonly data: Buffer;
+}
+
+function rolloutTail(path: string | undefined): RolloutTail | undefined {
+  if (!path) return;
+  try {
+    const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
+    try {
+      const stat = fstatSync(fd);
+      if (!stat.isFile()) return;
+      const data = Buffer.alloc(Math.min(stat.size, 1024 * 1024));
+      const offset = stat.size - data.length;
+      if (readSync(fd, data, 0, data.length, offset) !== data.length || data.at(-1) !== 10) return;
+      return { device: stat.dev, inode: stat.ino, size: stat.size, data };
+    } finally {
+      closeSync(fd);
+    }
+  } catch {
+    return undefined;
+  }
+}
+
+// An exec_command can return a background terminal while its item stays in progress.
+// The interrupted turn also writes outputs for aborted calls. Only outputs already on
+// disk before the interrupt prove that a command was handed back to the model.
+function returnedCommands(
+  before: RolloutTail | undefined,
+  after: RolloutTail | undefined,
+  threadId: string,
+  turn: CodexObject,
+  interruptAt: number,
+  commands: ReadonlyMap<string, string>
+): Set<string> | undefined {
+  if (!before || !after || before.device !== after.device || before.inode !== after.inode ||
+      after.size <= before.size || typeof turn.durationMs !== "number") return;
+  const added = after.size - before.size;
+  const boundary = after.data.length - added;
+  if (boundary <= 0 || !after.data.subarray(0, boundary).equals(before.data.subarray(-boundary))) return;
+  const returned = new Set<string>();
+  const calls = [...commands];
+  const results = new Map<string, boolean>();
+  let ended = false;
+  let session = false;
+  const decoder = new TextDecoder("utf-8", { fatal: true });
+  let end = after.data.length - 1;
+  while (end > 0) {
+    const start = after.data.lastIndexOf(10, end - 1) + 1;
+    if (!start && after.size > after.data.length) return;
+    const prior = end < boundary;
+    const line = decoder.decode(after.data.subarray(start, end));
+    end = start - 1;
+    const row = codexObject(JSON.parse(line));
+    const payload = codexObject(row?.payload);
+    if (!row || !payload) return;
+    if (row.type === "event_msg") {
+      if (payload.type === "task_started") {
+        if (prior && payload.turn_id === turn.id && ended && session && !calls.length) return returned;
+        return;
+      }
+      if (payload.type === "task_complete") return;
+      if (payload.type === "turn_aborted") {
+        if (prior || ended || payload.turn_id !== turn.id || payload.reason !== "interrupted" ||
+            payload.duration_ms !== turn.durationMs) return;
+        ended = true;
+      }
+      if (payload.thread_id !== undefined && payload.turn_id === turn.id) {
+        if (payload.thread_id !== threadId) return;
+        if (prior) session = true;
+      }
+    }
+    if (row.type !== "response_item" || typeof payload.call_id !== "string") continue;
+    const meta = codexObject(payload.internal_chat_message_metadata_passthrough);
+    if (!ended || !meta || meta.turn_id !== turn.id) return;
+    const id = payload.call_id;
+    if (payload.type === "function_call_output") {
+      if (results.has(id) || typeof meta.create_time !== "number") return;
+      const at = meta.create_time * 1000;
+      if (!Number.isFinite(at) || at === interruptAt || prior !== (at < interruptAt)) return;
+      results.set(id, prior);
+    } else if (payload.type === "function_call" && payload.name === "exec_command") {
+      const command = calls.pop();
+      if (!prior || !command || command[1] !== id || !results.has(id)) return;
+      if (results.get(id)) returned.add(command[0]);
+      results.delete(id);
+    }
+  }
+}
+
 interface LoadedThread {
   readonly cwd: string;
   readonly admitted: boolean;
-  readonly foreground: Map<string, string>;
+  readonly rollout: string | undefined;
+  readonly commands: Map<string, string>;
+  checking: { interrupt?: { turn: string; answer: Promise<number> } };
   stoppedTurn?: string;
   status: string;
   attached: boolean;
@@ -109,6 +204,8 @@
 
   const interrupts = new Map<string, {
     turn: string;
+    interruptAt: number;
+    before: RolloutTail | undefined;
     answer: Promise<number>;
     finish: (status: number) => void;
   }>();
@@ -159,10 +256,14 @@
   const settleCommands = async (
     threadId: string,
     commands: ReadonlyMap<string, string>,
+    rollout: string | undefined,
+    before: RolloutTail | undefined,
+    turn: CodexObject,
+    interruptAt: number,
     current: () => boolean
   ): Promise<number> => {
     if (commands.size === 0) return 204;
-    const running = async () => {
+    const running = async (skip?: ReadonlySet<string>) => {
       const remaining = new Set<string>();
       const cursors = new Set<string>();
       let cursor: string | undefined;
@@ -173,7 +274,7 @@
         for (const row of page.data) {
           const terminal = codexObject(row);
           if (typeof terminal?.processId !== "string") throw new Error("Missing terminal ID");
-          if (!commands.has(terminal.processId)) continue;
+          if (!commands.has(terminal.processId) || skip?.has(terminal.processId)) continue;
           if (commands.get(terminal.processId) !== terminal.itemId)
             throw new Error("Codex terminal changed owners");
           remaining.add(terminal.processId);
@@ -187,12 +288,17 @@
       return remaining;
     };
     const active = await running();
+    if (!current()) return 503;
+    if (!active.size) return 204;
+    const returned = returnedCommands(before, rolloutTail(rollout), threadId, turn, interruptAt, commands);
+    if (!returned) return 503;
     for (const processId of active) {
+      if (returned.has(processId)) continue;
       if (!current()) return 503;
       const result = await call("thread/backgroundTerminals/terminate", { threadId, processId });
       if (typeof result.terminated !== "boolean") return 503;
     }
-    return active.size === 0 || (await running()).size === 0 ? 204 : 503;
+    return (await running(returned)).size === 0 && current() ? 204 : 503;
   };
 
   const deny = (thread: string): void => {
@@ -312,7 +418,9 @@
     threads.set(id, {
       cwd,
       admitted: allowed,
-      foreground: new Map(),
+      rollout: typeof thread.path === "string" && isAbsolute(thread.path) ? thread.path : undefined,
+      commands: new Map(),
+      checking: {},
       status: typeof status === "string" ? status : "unknown",
       attached: true,
     });
@@ -348,7 +456,7 @@
           item.status === "inProgress" && typeof item.id === "string" &&
           typeof item.processId === "string" && typeof params?.turnId === "string" &&
           params.turnId === approvals.activeTurn(id)) {
-        thread.foreground.set(item.processId, item.id);
+        thread.commands.set(item.processId, item.id);
       }
       if (item?.type === "subAgentActivity" && item.kind === "started") {
         reportThread({ id: item.agentThreadId }, thread.admitted && !refused.has(id), thread.cwd);
@@ -364,7 +472,7 @@
       const previous = interrupts.get(id);
       const turnId = codexObject(params?.turn)?.id;
       if (previous && previous.turn !== turnId) previous.finish(503);
-      if (approvals.activeTurn(id) !== turnId) thread.foreground.clear();
+      if (approvals.activeTurn(id) !== turnId) thread.commands.clear();
       thread.status = "active";
     } else if (packet.method === "turn/completed") {
       const turn = codexObject(params?.turn);
@@ -374,16 +482,13 @@
         else {
           const current = () => interrupts.get(id) === stop && threads.get(id) === thread &&
             acceptsApprovals(id);
-          void settleCommands(id, new Map(thread.foreground), current)
+          void settleCommands(id, new Map(thread.commands), thread.rollout, stop.before, turn, stop.interruptAt, current)
             .then(stop.finish, () => stop.finish(503));
         }
       }
-      if (turn?.id === approvals.activeTurn(id)) thread.foreground.clear();
+      if (turn?.id === approvals.activeTurn(id)) thread.commands.clear();
     } else if (packet.method === "item/completed") {
       const item = codexObject(params?.item);
-      if (item?.type === "commandExecution" && params?.turnId === approvals.activeTurn(id) &&
-          typeof item.processId === "string" && thread.foreground.get(item.processId) === item.id)
-        thread.foreground.delete(item.processId);
       if (item?.type === "userMessage") {
         const entries = messages.get(id) ?? [];
         const index = entries.findIndex(({ messageId }) => messageId === item.clientId);
@@ -580,6 +685,9 @@
         const unix = join(options.directory, `r-${nonce}`);
         const inbox = inboxes.get(id);
         if (!inbox) return new Response(null, { status: 409 });
+        // A second request can finish verifying the owner after the first Stop settles.
+        // Keep its answer only for callers already checking that owner.
+        const checking = thread.checking;
         const owner = await codexControlOwner(appServer, pid, unix, inbox, standbys.get(pid));
         // Older plugins translate 409 into "nothing to stop", even during a
         // live turn. A standby that never registered has no control rights.
@@ -597,28 +705,35 @@
         }
         if (!control || control.sessionId !== id ||
             await codexControlOwner(appServer, pid, unix, inbox, standbys.get(pid)) !== owner ||
-            !acceptsApprovals(id) || inboxes.get(id) !== inbox)
+            !acceptsApprovals(id) || threads.get(id) !== thread || inboxes.get(id) !== inbox)
           return new Response(null, { status: 409 });
         if (control.type === "interrupt") {
           const stop = parseAgentStreamInterrupt(control);
           if (!stop) return new Response(null, { status: 409 });
-          const pending = interrupts.get(id);
+          const pending = checking.interrupt ?? interrupts.get(id);
+          const active = approvals.activeTurn(id);
           if (pending) {
+            if (active !== undefined && active !== pending.turn) return new Response(null, { status: 409 });
             return new Response(null, {
               status: pending.turn === stop.turnId ? await pending.answer : 409,
             });
           }
-          if (approvals.activeTurn(id) !== stop.turnId) return new Response(null, { status: 409 });
+          if (active !== stop.turnId) return new Response(null, { status: 409 });
+          if (checking !== thread.checking) return new Response(null, { status: 409 });
           const answered = Promise.withResolvers<number>();
           const finish = (status: number) => {
             if (interrupts.get(id)?.finish !== finish) return;
             if (status === 204) thread.stoppedTurn = stop.turnId;
+            thread.checking = {};
             interrupts.delete(id);
             clearTimeout(timer);
             answered.resolve(status);
           };
           const timer = setTimeout(() => finish(503), AGENT_STREAM_INTERRUPT_ANSWER_MS);
-          interrupts.set(id, { turn: stop.turnId, answer: answered.promise, finish });
+          const before = thread.commands.size ? rolloutTail(thread.rollout) : undefined;
+          const interruptAt = performance.timeOrigin + performance.now();
+          checking.interrupt = { turn: stop.turnId, answer: answered.promise };
+          interrupts.set(id, { ...checking.interrupt, interruptAt, before, finish });
           // The RPC result only acknowledges the request. Wait for Codex's
           // interrupted completion on this connection before saying it stopped.
           void call("turn/interrupt", { threadId: id, turnId: stop.turnId }).catch(() => finish(503));
--- a/packages/envoy-client/src/__tests__/codex-approvals.test.ts
+++ b/packages/envoy-client/src/__tests__/codex-approvals.test.ts
@@ -266,7 +266,25 @@
   expect(h.responses).toEqual([]);
 });
 
-test("the managed socket keeps R10 and forwards a single response over the original connection", async () => {
+for (const variant of [
+  "distinct",
+  "reuse",
+  "missing",
+  "truncated",
+  "stale",
+  "wrong-session",
+  "no-yield-result",
+  "different-end",
+  "retired-turn",
+  "malformed",
+  "unreadable-at-stop",
+  "rewritten",
+  "short-prelude",
+  "unflushed-result",
+  "incomplete-turn",
+  "mismatched-process",
+  "synthetic-clock",
+]) test(`the managed socket keeps Stop bound to its own foreground command (${variant})`, async () => {
   const directory = mkdtempSync(join(tmpdir(), "codex-decisions-"));
   const backend = join(directory, "backend.sock");
   const catalog = join(directory, "models.json");
@@ -285,7 +303,28 @@
   const starts: unknown[] = [];
   const queued = { id: crypto.randomUUID(), clientUserMessageId: Bun.randomUUIDv7() };
   const foreground = { itemId: "running", processId: "80456" };
-  const background = { itemId: "yielded", processId: "84222" };
+  const background = { itemId: variant === "reuse" ? foreground.itemId : "yielded", processId: "84222" };
+  const rollout = join(directory, "rollout.jsonl");
+  const turnId = variant === "stale" ? "previous-turn" : turn;
+  const session = variant === "wrong-session" ? other : thread;
+  const event = (type: string, payload: object) => JSON.stringify({ type, payload }) + "\n";
+  const task = (type: string, fields = {}) => event("event_msg", { type, turn_id: turnId, ...fields });
+  const commandEvent = (id: string, type: string) => event("response_item", {
+    type,
+    name: "exec_command",
+    call_id: id,
+    internal_chat_message_metadata_passthrough: {
+      turn_id: turnId,
+      create_time: (performance.timeOrigin + performance.now()) / 1000 +
+        (variant === "synthetic-clock" && id === "yielded" ? 60 : 0),
+    },
+  });
+  const running = (variant === "incomplete-turn" ? "" : task("task_started")) +
+    (variant === "malformed" ? "{not json}\n" : "") +
+    task("item_completed", { thread_id: session }) +
+    commandEvent(background.itemId, "function_call") +
+    (variant === "no-yield-result" ? "" : commandEvent(background.itemId, "function_call_output")) +
+    commandEvent(foreground.itemId, "function_call");
   const terminated: unknown[] = [];
   const terminalGone = Promise.withResolvers<void>();
   const verifying = Promise.withResolvers<void>();
@@ -339,7 +378,7 @@
           threadConfigs.push(params.config);
           result = { thread: { id: thread, cwd: directory, status: { type: "idle" } } };
         } else if (method === "thread/resume") {
-          resume.resolve(() => send({ id, result: { thread: { id: thread, cwd: directory } } }));
+          resume.resolve(() => send({ id, result: { thread: { id: thread, cwd: directory, path: rollout } } }));
           return;
         } else if (method === "thread/queue/add") {
           expect(params.clientUserMessageId).toBe(queued.clientUserMessageId);
@@ -354,7 +393,8 @@
           if (params.cursor === undefined) {
             result = { data: [background], nextCursor: "second" };
           } else if (terminated.length === 0) {
-            result = { data: [foreground], nextCursor: null };
+            const item = variant === "mismatched-process" ? { ...foreground, itemId: "other" } : foreground;
+            result = { data: [item], nextCursor: null };
           } else {
             verifying.resolve();
             void terminalGone.promise.then(() => send({ id, result: { data: [], nextCursor: null } }));
@@ -369,19 +409,29 @@
           send({ id, result: {} });
           interrupted.resolve();
           void complete.promise.then(() => {
+            // The foreground tool returns during cancellation. Its command can still be alive.
+            const finished = running + commandEvent(foreground.itemId, "function_call_output") +
+              task("turn_aborted", { reason: "interrupted", duration_ms: variant === "different-end" ? 7 : 6 });
+            if (variant !== "missing") {
+              writeFileSync(rollout, variant === "truncated" ? finished.slice(0, -4) :
+                variant === "retired-turn" ? finished + task("task_started", { turn_id: "later" }) : finished);
+            }
             send({ method: "thread/status/changed", params: { threadId: thread, status: { type: "idle" } } });
-            send({ method: "turn/completed", params: { threadId: thread, turn: { id: turn, status: "interrupted" } } });
+            send({ method: "turn/completed", params: { threadId: thread, turn: { id: turn, status: "interrupted", durationMs: 6 } } });
           });
           return;
         } else if (method === "turn/start") {
           send({ method: "turn/started", params: { threadId: thread, turn: { id: turn } } });
+          if (variant !== "missing" && variant !== "unreadable-at-stop") {
+            const beforeStop = variant === "rewritten" ? running.replace("yielded", "changed") :
+              variant === "short-prelude" ? running.slice(0, -3) :
+              variant === "unflushed-result" ? running.split("\n").slice(0, 3).join("\n") + "\n" : running;
+            writeFileSync(rollout, beforeStop);
+          }
           for (const { itemId, processId } of [background, foreground]) {
             const item = { type: "commandExecution", source: "unifiedExecStartup", id: itemId, processId };
             const base = { threadId: thread, turnId: turn };
             send({ method: "item/started", params: { ...base, item: { ...item, status: "inProgress" } } });
-            if (itemId === background.itemId) {
-              send({ method: "item/completed", params: { ...base, item: { ...item, status: "completed" } } });
-            }
           }
           send({ id: 0, method: command, params: { threadId: thread, turnId: turn, ...cmd } });
         }
@@ -633,6 +683,16 @@
     }
     expect(await Promise.race([answer, call(14, "thread/read", {})])).toBeUndefined();
     complete.resolve();
+    if (variant !== "distinct" && variant !== "reuse") {
+      terminalGone.resolve();
+      const status = await answer;
+      expect(terminated).toEqual([]);
+      expect(status).toBe(503);
+      expect(readFileSync(join(registry, "second-answer"), "utf8")).toBe("503");
+      expect(interruptCount).toBe(1);
+      expect(starts).toHaveLength(0);
+      return;
+    }
     expect(await Promise.race([answer, verifying.promise])).toBeUndefined();
     expect(terminated).toEqual([{ threadId: thread, processId: foreground.processId }]);
     terminalGone.resolve();
W13_EOF
printf '%s  %s\n' 4be1462911a178c20520499be4f7d104554dcb3aa2d2e7f0cb253502cc979a9c "$report/reviewed.patch" | sha256sum --check
git apply --check --index "$report/reviewed.patch"
git apply --index "$report/reviewed.patch"
git write-tree | tee "$report/reviewed.tree"
test "$(git write-tree)" = fd7ead19199ce60a8cd3e59e956cbb73d5b81227
test "$(git write-tree)" = fd7ead19199ce60a8cd3e59e956cbb73d5b81227
cat >"$report/stop-test.patch" <<'W13_EOF'
--- a/packages/envoy-client/src/__tests__/codex-approvals.test.ts
+++ b/packages/envoy-client/src/__tests__/codex-approvals.test.ts
@@ -284,6 +284,17 @@
   "incomplete-turn",
   "mismatched-process",
   "synthetic-clock",
+  "early-abort",
+  "reused-handle",
+  "prior-large-item",
+  "parallel",
+  "terminal-changed",
+  "late-append",
+  "fresh-after-unknown",
+  "write-stdin",
+  "foreign-stdin",
+  "late-yield",
+  "unknown-result",
 ]) test(`the managed socket keeps Stop bound to its own foreground command (${variant})`, async () => {
   const directory = mkdtempSync(join(tmpdir(), "codex-decisions-"));
   const backend = join(directory, "backend.sock");
@@ -309,7 +320,8 @@
   const session = variant === "wrong-session" ? other : thread;
   const event = (type: string, payload: object) => JSON.stringify({ type, payload }) + "\n";
   const task = (type: string, fields = {}) => event("event_msg", { type, turn_id: turnId, ...fields });
-  const commandEvent = (id: string, type: string) => event("response_item", {
+  const commandEvent = (id: string, type: string, output?: string) => event("response_item", {
+    output,
     type,
     name: "exec_command",
     call_id: id,
@@ -322,9 +334,22 @@
   const running = (variant === "incomplete-turn" ? "" : task("task_started")) +
     (variant === "malformed" ? "{not json}\n" : "") +
     task("item_completed", { thread_id: session }) +
+    (variant === "prior-large-item" ? event("response_item", { type: "message", content: "x".repeat(1100000) }) : "") +
     commandEvent(background.itemId, "function_call") +
-    (variant === "no-yield-result" ? "" : commandEvent(background.itemId, "function_call_output")) +
+    (variant === "no-yield-result" ? "" : commandEvent(background.itemId, "function_call_output",
+      "Chunk ID: 00221a\nWall time: 0.3001 seconds\nProcess running with session ID 84222\nOriginal token count: 0\nOutput:\n")) +
     commandEvent(foreground.itemId, "function_call");
+  const abort = () => commandEvent(foreground.itemId, "function_call_output", "Wall time: 0.4 seconds\naborted by user");
+  const wait = variant === "write-stdin" || variant === "foreign-stdin";
+  const yielded = () => commandEvent(foreground.itemId, "function_call_output",
+    "Chunk ID: 99218f\nWall time: 0.3016 seconds\nProcess running with session ID 80456\nOriginal token count: 0\nOutput:\n");
+  const prefix = running + (variant === "early-abort" ? abort() : wait ? yielded() + event("response_item", {
+    type: "function_call", name: "write_stdin", call_id: "wait",
+    arguments: JSON.stringify({ session_id: variant === "foreign-stdin" ? 88111 : 80456, chars: "" }),
+    internal_chat_message_metadata_passthrough: { turn_id: turnId },
+  }) : "");
+  let checks = 0;
+  let append: (() => void) | undefined;
   const terminated: unknown[] = [];
   const terminalGone = Promise.withResolvers<void>();
   const verifying = Promise.withResolvers<void>();
@@ -391,9 +416,12 @@
         } else if (method === "thread/backgroundTerminals/list") {
           expect(params.threadId).toBe(thread);
           if (params.cursor === undefined) {
+            checks++;
+            if (variant === "late-append" && checks === 2) append?.();
             result = { data: [background], nextCursor: "second" };
           } else if (terminated.length === 0) {
-            const item = variant === "mismatched-process" ? { ...foreground, itemId: "other" } : foreground;
+            const changed = variant === "terminal-changed" && checks >= 2;
+            const item = changed || variant === "mismatched-process" ? { ...foreground, itemId: "other" } : foreground;
             result = { data: [item], nextCursor: null };
           } else {
             verifying.resolve();
@@ -410,9 +438,13 @@
           interrupted.resolve();
           void complete.promise.then(() => {
             // The foreground tool returns during cancellation. Its command can still be alive.
-            const finished = running + commandEvent(foreground.itemId, "function_call_output") +
+            const output = wait ? commandEvent("wait", "function_call_output", "aborted by user after 0.7s") :
+              variant === "early-abort" ? "" : variant === "late-yield" ? yielded() :
+              variant === "unknown-result" ? commandEvent(foreground.itemId, "function_call_output", "?") : abort();
+            const finished = prefix + output +
               task("turn_aborted", { reason: "interrupted", duration_ms: variant === "different-end" ? 7 : 6 });
-            if (variant !== "missing") {
+            if (variant === "late-append") append = () => writeFileSync(rollout, finished);
+            else if (variant !== "missing" && variant !== "fresh-after-unknown") {
               writeFileSync(rollout, variant === "truncated" ? finished.slice(0, -4) :
                 variant === "retired-turn" ? finished + task("task_started", { turn_id: "later" }) : finished);
             }
@@ -422,13 +454,15 @@
           return;
         } else if (method === "turn/start") {
           send({ method: "turn/started", params: { threadId: thread, turn: { id: turn } } });
-          if (variant !== "missing" && variant !== "unreadable-at-stop") {
+          if (variant !== "missing" && variant !== "fresh-after-unknown" && variant !== "unreadable-at-stop") {
             const beforeStop = variant === "rewritten" ? running.replace("yielded", "changed") :
               variant === "short-prelude" ? running.slice(0, -3) :
-              variant === "unflushed-result" ? running.split("\n").slice(0, 3).join("\n") + "\n" : running;
+              variant === "unflushed-result" ? running.split("\n").slice(0, 3).join("\n") + "\n" : prefix;
             writeFileSync(rollout, beforeStop);
           }
-          for (const { itemId, processId } of [background, foreground]) {
+          const order = variant === "parallel" ? [foreground, background] : [background, foreground];
+          if (variant === "reused-handle") order.unshift({ ...foreground, itemId: "previous" });
+          for (const { itemId, processId } of order) {
             const item = { type: "commandExecution", source: "unifiedExecStartup", id: itemId, processId };
             const base = { threadId: thread, turnId: turn };
             send({ method: "item/started", params: { ...base, item: { ...item, status: "inProgress" } } });
@@ -683,7 +717,13 @@
     }
     expect(await Promise.race([answer, call(14, "thread/read", {})])).toBeUndefined();
     complete.resolve();
-    if (variant !== "distinct" && variant !== "reuse") {
+    if (["distinct", "reuse", "prior-large-item", "parallel", "late-append", "write-stdin"].includes(variant)) {
+      expect(await Promise.race([answer, verifying.promise])).toBeUndefined();
+      expect(terminated).toEqual([{ threadId: thread, processId: foreground.processId }]);
+      terminalGone.resolve();
+      expect(await answer).toBe(204);
+      expect(readFileSync(join(registry, "second-answer"), "utf8")).toBe("204");
+    } else {
       terminalGone.resolve();
       const status = await answer;
       expect(terminated).toEqual([]);
@@ -691,13 +731,8 @@
       expect(readFileSync(join(registry, "second-answer"), "utf8")).toBe("503");
       expect(interruptCount).toBe(1);
       expect(starts).toHaveLength(0);
-      return;
+      if (variant !== "fresh-after-unknown") return;
     }
-    expect(await Promise.race([answer, verifying.promise])).toBeUndefined();
-    expect(terminated).toEqual([{ threadId: thread, processId: foreground.processId }]);
-    terminalGone.resolve();
-    expect(await answer).toBe(204);
-    expect(readFileSync(join(registry, "second-answer"), "utf8")).toBe("204");
     expect(interruptCount).toBe(1);
     expect(await respond(stop)).toBe(409);
     expect(starts).toHaveLength(0);
--- a/packages/claude-envoy/tests/codex-approvals.test.ts
+++ b/packages/claude-envoy/tests/codex-approvals.test.ts
@@ -141,6 +141,27 @@
   }
 })
 
+test("an interrupted turn can leave a command running", async () => {
+  const directory = mkdtempSync(join(tmpdir(), "codex-stop-"))
+  const path = join(directory, "rollout.jsonl")
+  writeFileSync(path, rollout([started, called]))
+  const relay = Bun.serve({
+    unix: join(directory, "relay.sock"),
+    fetch: () => new Response(null, { status: 503, headers: { "X-Codex-Turn": "interrupted" } }),
+  })
+  const live = open(directory, path)
+  try {
+    await live.follower.read()
+    const result = await live.ask<{ outcome: string; reason: string }>({ v: 1, type: "interrupt", turnId: pending.turnId })
+    expect(result.outcome).toBe("cannot_stop")
+    expect(result.reason).toMatch(/interrupt.*command.*running/i)
+  } finally {
+    relay.stop(true)
+    await live.stop()
+    rmSync(directory, { recursive: true, force: true })
+  }
+})
+
 test("a relay refusal while the same Codex turn runs leaves Stop unconfirmed", async () => {
   const directory = mkdtempSync(join(tmpdir(), "codex-stop-"))
   const path = join(directory, "rollout.jsonl")
W13_EOF
printf '%s  %s\n' fce413e9df5a5f5c96c5356799fdaaf047d8c636d61a9ad82fe11d13460fcced "$report/stop-test.patch" | sha256sum --check
git apply --check --index "$report/stop-test.patch"
git apply --index "$report/stop-test.patch"
git write-tree | tee "$report/stop-test.tree"
test "$(git write-tree)" = 9d7edc9e6970d556f3e36ae8be4a7ae2994dde36
test "$(git write-tree)" = 9d7edc9e6970d556f3e36ae8be4a7ae2994dde36
cat >"$report/stop-treatment.patch" <<'W13_EOF'
--- a/packages/envoy-client/src/dispatch-commands/codex-relay.ts
+++ b/packages/envoy-client/src/dispatch-commands/codex-relay.ts
@@ -1,6 +1,9 @@
-import { closeSync, constants, fstatSync, openSync, readSync } from "node:fs";
-import { appendFileSync, mkdirSync, readdirSync, renameSync, rmSync, writeFileSync } from "node:fs";
+import {
+  appendFileSync, closeSync, constants, fstatSync, mkdirSync, openSync, readSync, readdirSync,
+  renameSync, rmSync, writeFileSync,
+} from "node:fs";
 import { basename, dirname, isAbsolute, join, resolve } from "node:path";
+import { setTimeout as delay } from "node:timers/promises";
 import {
   AGENT_STREAM_INTERRUPT_ANSWER_MS,
   parseAgentStreamApprovalDecision,
@@ -82,7 +85,7 @@
     try {
       const stat = fstatSync(fd);
       if (!stat.isFile()) return;
-      const data = Buffer.alloc(Math.min(stat.size, 1024 * 1024));
+      const data = Buffer.alloc(Math.min(stat.size, 4 * 1024 * 1024));
       const offset = stat.size - data.length;
       if (readSync(fd, data, 0, data.length, offset) !== data.length || data.at(-1) !== 10) return;
       return { device: stat.dev, inode: stat.ino, size: stat.size, data };
@@ -94,16 +97,16 @@
   }
 }
 
-// An exec_command can return a background terminal while its item stays in progress.
-// The interrupted turn also writes outputs for aborted calls. Only outputs already on
-// disk before the interrupt prove that a command was handed back to the model.
+// Only the latest call on a live terminal determines whether the model was waiting.
+// Read backwards to bind repeated call IDs and ignore the completion order of parallel starts.
 function returnedCommands(
   before: RolloutTail | undefined,
   after: RolloutTail | undefined,
   threadId: string,
   turn: CodexObject,
   interruptAt: number,
-  commands: ReadonlyMap<string, string>
+  commands: ReadonlyMap<string, string>,
+  active: ReadonlySet<string>
 ): Set<string> | undefined {
   if (!before || !after || before.device !== after.device || before.inode !== after.inode ||
       after.size <= before.size || typeof turn.durationMs !== "number") return;
@@ -111,8 +114,14 @@
   const boundary = after.data.length - added;
   if (boundary <= 0 || !after.data.subarray(0, boundary).equals(before.data.subarray(-boundary))) return;
   const returned = new Set<string>();
-  const calls = [...commands];
-  const results = new Map<string, boolean>();
+  const classified = new Set<string>();
+  const calls = new Map<string, string[]>();
+  for (const [process, item] of commands) {
+    const group = calls.get(item) ?? [];
+    group.push(process);
+    calls.set(item, group);
+  }
+  const results = new Map<string, { prior: boolean; output: unknown }>();
   let ended = false;
   let session = false;
   const decoder = new TextDecoder("utf-8", { fatal: true });
@@ -128,7 +137,7 @@
     if (!row || !payload) return;
     if (row.type === "event_msg") {
       if (payload.type === "task_started") {
-        if (prior && payload.turn_id === turn.id && ended && session && !calls.length) return returned;
+        if (prior && payload.turn_id === turn.id && ended && session && !calls.size) return returned;
         return;
       }
       if (payload.type === "task_complete") return;
@@ -149,13 +158,40 @@
     if (payload.type === "function_call_output") {
       if (results.has(id) || typeof meta.create_time !== "number") return;
       const at = meta.create_time * 1000;
-      if (!Number.isFinite(at) || at === interruptAt || prior !== (at < interruptAt)) return;
-      results.set(id, prior);
-    } else if (payload.type === "function_call" && payload.name === "exec_command") {
-      const command = calls.pop();
-      if (!prior || !command || command[1] !== id || !results.has(id)) return;
-      if (results.get(id)) returned.add(command[0]);
+      if (!Number.isFinite(at) || (prior && at >= interruptAt + 1) || (!prior && at < interruptAt)) return;
+      results.set(id, { prior, output: payload.output });
+    } else if (payload.type === "function_call") {
+      const result = results.get(id);
       results.delete(id);
+      if (payload.name !== "exec_command" && payload.name !== "write_stdin") continue;
+      if (!prior || !result) return;
+      let process: string;
+      if (payload.name === "exec_command") {
+        const group = calls.get(id);
+        const started = group?.pop();
+        if (!group || !started) return;
+        if (!group.length) calls.delete(id);
+        process = started;
+      } else {
+        // Codex 0.171 does not send terminalInteraction while an empty write_stdin waits.
+        if (typeof payload.arguments !== "string") return;
+        const target = codexObject(JSON.parse(payload.arguments))?.session_id;
+        if (typeof target !== "number" || !Number.isSafeInteger(target)) return;
+        process = String(target);
+        if (!commands.has(process)) return;
+      }
+      if (!active.has(process)) continue;
+      if (typeof result.output !== "string") return;
+      // Only a native running-session header exempts a live process. An abort can
+      // already be on disk if a terminal Escape won the race with the browser.
+      if (result.prior) {
+        const handle = /^Chunk ID: [0-9a-f]+\nWall time: [0-9.]+ seconds\nProcess running with session ID (\d+)\n/.exec(result.output)?.[1];
+        if (handle !== process) return;
+        if (!classified.has(process)) returned.add(process);
+      } else if (!/^(?:Wall time: [0-9.]+ seconds\n)?aborted by user(?: after [0-9.]+s)?$/.test(result.output)) {
+        return;
+      }
+      classified.add(process);
     }
   }
 }
@@ -166,7 +202,7 @@
   readonly rollout: string | undefined;
   readonly commands: Map<string, string>;
   checking: { interrupt?: { turn: string; answer: Promise<number> } };
-  stoppedTurn?: string;
+  pausedTurn?: string;
   status: string;
   attached: boolean;
 }
@@ -262,7 +298,6 @@
     interruptAt: number,
     current: () => boolean
   ): Promise<number> => {
-    if (commands.size === 0) return 204;
     const running = async (skip?: ReadonlySet<string>) => {
       const remaining = new Set<string>();
       const cursors = new Set<string>();
@@ -274,10 +309,10 @@
         for (const row of page.data) {
           const terminal = codexObject(row);
           if (typeof terminal?.processId !== "string") throw new Error("Missing terminal ID");
-          if (!commands.has(terminal.processId) || skip?.has(terminal.processId)) continue;
+          if (!commands.get(terminal.processId)) throw new Error("Unknown Codex terminal");
           if (commands.get(terminal.processId) !== terminal.itemId)
             throw new Error("Codex terminal changed owners");
-          remaining.add(terminal.processId);
+          if (!skip?.has(terminal.processId)) remaining.add(terminal.processId);
         }
         if (page.nextCursor == null) break;
         if (typeof page.nextCursor !== "string" || cursors.has(page.nextCursor))
@@ -290,13 +325,24 @@
     const active = await running();
     if (!current()) return 503;
     if (!active.size) return 204;
-    const returned = returnedCommands(before, rolloutTail(rollout), threadId, turn, interruptAt, commands);
+    if (!before) return 503;
+    let after = rolloutTail(rollout);
+    // A completed turn may reach the socket just before the writer appends its last line.
+    for (const ms of [20, 50, 100]) {
+      if (after && after.size !== before.size &&
+          after.data.includes('"turn_aborted"', Math.max(0, after.data.length - (after.size - before.size)))) break;
+      await delay(ms);
+      if (!current()) return 503;
+      await running();
+      after = rolloutTail(rollout);
+    }
+    const returned = returnedCommands(before, after, threadId, turn, interruptAt, commands, active);
     if (!returned) return 503;
     for (const processId of active) {
-      if (returned.has(processId)) continue;
+      if (returned.has(processId) || !(await running()).has(processId)) continue;
       if (!current()) return 503;
       const result = await call("thread/backgroundTerminals/terminate", { threadId, processId });
-      if (typeof result.terminated !== "boolean") return 503;
+      if (result.terminated !== true) return 503;
     }
     return (await running(returned)).size === 0 && current() ? 204 : 503;
   };
@@ -327,6 +373,7 @@
     if (flushing.has(id) || reloading.has(id) || refused.has(id) || stopped) return;
     const thread = threads.get(id);
     const entries = messages.get(id);
+    if (thread?.pausedTurn !== undefined && interrupts.has(id)) return;
     if (thread?.admitted !== true || thread.status !== "idle" || !entries?.length) return;
     const task = (async () => {
       let entry = entries[0];
@@ -370,8 +417,8 @@
         return;
       }
       // Codex pauses its queue on interrupt. Only a fresh Send after a
-      // confirmed Stop can start its own submission from that paused queue.
-      const canStart = () => entry.afterStop !== undefined && entry.afterStop === thread.stoppedTurn &&
+      // confirmed interruption can start its own submission from that paused queue.
+      const canStart = () => entry.afterStop !== undefined && entry.afterStop === thread.pausedTurn &&
         threads.get(id) === thread && acceptsApprovals(id) && thread.status === "idle" &&
         entries[0] === entry;
       if (canStart()) {
@@ -456,7 +503,8 @@
           item.status === "inProgress" && typeof item.id === "string" &&
           typeof item.processId === "string" && typeof params?.turnId === "string" &&
           params.turnId === approvals.activeTurn(id)) {
-        thread.commands.set(item.processId, item.id);
+        // A repeated process handle cannot identify one lifetime of the command.
+        thread.commands.set(item.processId, thread.commands.has(item.processId) ? "" : item.id);
       }
       if (item?.type === "subAgentActivity" && item.kind === "started") {
         reportThread({ id: item.agentThreadId }, thread.admitted && !refused.has(id), thread.cwd);
@@ -468,7 +516,7 @@
       thread.status = "notLoaded";
       thread.attached = false;
     } else if (packet.method === "turn/started") {
-      delete thread.stoppedTurn;
+      delete thread.pausedTurn;
       const previous = interrupts.get(id);
       const turnId = codexObject(params?.turn)?.id;
       if (previous && previous.turn !== turnId) previous.finish(503);
@@ -477,6 +525,9 @@
     } else if (packet.method === "turn/completed") {
       const turn = codexObject(params?.turn);
       const stop = interrupts.get(id);
+      // An interrupted turn pauses the native queue even when a shell survives.
+      if (turn?.status === "interrupted" && typeof turn.id === "string" &&
+          turn.id === approvals.activeTurn(id)) thread.pausedTurn = turn.id;
       if (stop && turn?.id === stop.turn && approvals.activeTurn(id) === stop.turn) {
         if (turn.status !== "interrupted") stop.finish(409);
         else {
@@ -710,34 +761,39 @@
         if (control.type === "interrupt") {
           const stop = parseAgentStreamInterrupt(control);
           if (!stop) return new Response(null, { status: 409 });
+          const respond = (status: number) => new Response(null, {
+            status,
+            ...(status === 503 && thread.pausedTurn === stop.turnId && {
+              headers: { "X-Codex-Turn": "interrupted" },
+            }),
+          });
           const pending = checking.interrupt ?? interrupts.get(id);
           const active = approvals.activeTurn(id);
           if (pending) {
             if (active !== undefined && active !== pending.turn) return new Response(null, { status: 409 });
-            return new Response(null, {
-              status: pending.turn === stop.turnId ? await pending.answer : 409,
-            });
+            return respond(pending.turn === stop.turnId ? await pending.answer : 409);
           }
           if (active !== stop.turnId) return new Response(null, { status: 409 });
           if (checking !== thread.checking) return new Response(null, { status: 409 });
           const answered = Promise.withResolvers<number>();
           const finish = (status: number) => {
             if (interrupts.get(id)?.finish !== finish) return;
-            if (status === 204) thread.stoppedTurn = stop.turnId;
             thread.checking = {};
             interrupts.delete(id);
             clearTimeout(timer);
             answered.resolve(status);
+            if (thread.pausedTurn === stop.turnId) flush(id);
           };
-          const timer = setTimeout(() => finish(503), AGENT_STREAM_INTERRUPT_ANSWER_MS);
+          // The plugin's own timeout includes the two owner checks above and the return trip.
+          const timer = setTimeout(() => finish(503), AGENT_STREAM_INTERRUPT_ANSWER_MS - 500);
           const before = thread.commands.size ? rolloutTail(thread.rollout) : undefined;
-          const interruptAt = performance.timeOrigin + performance.now();
+          const interruptAt = Date.now();
           checking.interrupt = { turn: stop.turnId, answer: answered.promise };
           interrupts.set(id, { ...checking.interrupt, interruptAt, before, finish });
           // The RPC result only acknowledges the request. Wait for Codex's
           // interrupted completion on this connection before saying it stopped.
           void call("turn/interrupt", { threadId: id, turnId: stop.turnId }).catch(() => finish(503));
-          return new Response(null, { status: await answered.promise });
+          return respond(await answered.promise);
         }
         const decision = parseAgentStreamApprovalDecision(control, id);
         if (decision === null || approvals.browser(id, decision) !== "submitted")
@@ -782,7 +838,7 @@
       const entry: HeldMessage = {
         text: body.text,
         messageId: body.messageId,
-        afterStop: thread.stoppedTurn,
+        afterStop: thread.pausedTurn,
         finish: result.resolve,
         reported: false,
       };
--- a/packages/claude-envoy/src/codex/codex-approvals.ts
+++ b/packages/claude-envoy/src/codex/codex-approvals.ts
@@ -156,7 +156,7 @@
     if (record !== undefined) consume(record)
   }, { name: "Codex approval", warn })
 
-  const submit = async (instruction: object): Promise<number> => {
+  const submit = async (instruction: object): Promise<Response> => {
     const nonce = randomBytes(12).toString("hex")
     let consumed = false
     const responder = Bun.serve({
@@ -183,7 +183,7 @@
         signal: AbortSignal.any([signal, AbortSignal.timeout(AGENT_STREAM_INTERRUPT_ANSWER_MS)]),
         body: JSON.stringify({ thread: sessionId, pid: process.pid, nonce }),
       })
-      return response.status
+      return response
     } finally {
       await responder.stop(true)
     }
@@ -212,7 +212,14 @@
         if (request.turnId !== turn) return { v, outcome: "nothing_to_stop" }
         if (signal.aborted || relay.transcript() !== transcript)
           return { v, outcome: "cannot_stop", reason: "The Codex session changed. Check the terminal." }
-        const status = await submit(request)
+        const response = await submit(request)
+        const { status } = response
+        if (status === 503 && response.headers.get("X-Codex-Turn") === "interrupted") {
+          return {
+            v, outcome: "cannot_stop",
+            reason: "Codex interrupted the turn. A command may still be running. Check the terminal.",
+          }
+        }
         if (status === 204) return { v, outcome: "stopped", withdrawn: [] }
         if (status === 409) {
           if (request.turnId !== turn) return { v, outcome: "nothing_to_stop" }
@@ -221,7 +228,7 @@
       } catch (error) {
         if (!signal.aborted) warn(`Codex did not confirm Stop: ${messageFor(error)}`)
       }
-      return { v, outcome: "cannot_stop", reason: "Codex did not confirm the turn ended." }
+      return { v, outcome: "cannot_stop", reason: "Codex did not confirm Stop. A command may still be running. Check the terminal." }
     },
     async decide(decision: AgentStreamApprovalDecision): Promise<AgentStreamApprovalAck> {
       const request = current.get(decision.requestId)?.approval
@@ -231,7 +238,7 @@
         await relay.requireActive()
         if (signal.aborted || relay.transcript() !== transcript) return "unavailable"
         if (current.get(request.id)?.approval !== request) return "refused"
-        const status = await submit({ ...decision, v: AGENT_STREAM_PROTOCOL, type: "tool-approval" })
+        const { status } = await submit({ ...decision, v: AGENT_STREAM_PROTOCOL, type: "tool-approval" })
         if (status === 204) return "submitted"
         return status === 409 ? "refused" : "unavailable"
       } catch (error) {
W13_EOF
printf '%s  %s\n' 3dededf2891495e283a8fd355ae4ad00955acd58770383b313dde15070249d01 "$report/stop-treatment.patch" | sha256sum --check
git apply --check --index "$report/stop-treatment.patch"
git apply --index "$report/stop-treatment.patch"
git write-tree | tee "$report/stop-treatment.tree"
test "$(git write-tree)" = c372e41ac1c92d02556585c88f990a0d94bfb68b
sha256sum /work/in/viewer.patch | tee "$report/viewer.patch.sha256"
git apply --check --index /work/in/viewer.patch
git apply --index /work/in/viewer.patch
git write-tree | tee "$report/viewer-integrated.tree"
test "$(cat "$report/viewer-integrated.tree")" = dc7104cb67cab7431d16a0a366a141bdff275df4
native_ask_pg=$(mktemp -d /work/tmp/native-ask-pg.XXXXXXXX)
native_ask_fetch() {
  curl --fail --silent --show-error --location --max-time 90 "$1" -o "$native_ask_pg/$2"
  printf '%s  %s\n' "$3" "$native_ask_pg/$2" | sha256sum -c
}
native_ask_fetch https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz postgres.tgz 53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4
native_ask_fetch 'https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pgvector/postgresql-18-pgvector_0.8.7-2.pgdg24.04%2B1_amd64.deb' vector.deb 6ea44b99e9fec7453638ea598f4cc9adc228f3de250700a523a9c716326f5a03
native_ask_fetch 'https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb' textsearch.deb 5889340d153f7454e773725d187f196cd8d2914c51e0cee9fba518e9ab83ba33
tar -xzf "$native_ask_pg/postgres.tgz" -C "$native_ask_pg" --strip-components=1
for native_ask_extension in vector textsearch; do
  dpkg-deb -x "$native_ask_pg/$native_ask_extension.deb" "$native_ask_pg/$native_ask_extension"
  cp -a "$native_ask_pg/$native_ask_extension/usr/lib/postgresql/18/lib/." "$native_ask_pg/lib/"
  cp -a "$native_ask_pg/$native_ask_extension/usr/share/postgresql/18/extension/." "$native_ask_pg/share/extension/"
done
"$native_ask_pg/bin/initdb" -D "$native_ask_pg/data" -U postgres --locale=C --encoding=UTF8 --no-sync
# The candidate, previous release and Send control each start their own pool.
"$native_ask_pg/bin/pg_ctl" -D "$native_ask_pg/data" -l "$native_ask_pg/postgres.log" -o '-c listen_addresses=127.0.0.1 -c unix_socket_directories= -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off -c dynamic_shared_memory_type=mmap -p 55432' -w start
dsn='postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable'
psql "$dsn" -X -v ON_ERROR_STOP=1 -c 'SHOW max_connections; CREATE EXTENSION vector; CREATE EXTENSION pg_textsearch; SELECT extname FROM pg_extension ORDER BY extname;'
native_ask_compat=$(mktemp -d /work/tmp/native-ask-compat.XXXXXXXX)
curl -fsSL --max-time 60 'https://deb.debian.org/debian/pool/main/s/socat/socat_1.8.0.3-1+deb13u1_amd64.deb' -o "$native_ask_compat/socat.deb"
dpkg-deb -x "$native_ask_compat/socat.deb" "$native_ask_compat/socat"
curl -fsSL --max-time 60 'https://deb.debian.org/debian/pool/main/t/tcp-wrappers/libwrap0_7.6.q-36_amd64.deb' -o "$native_ask_compat/libwrap.deb"
dpkg-deb -x "$native_ask_compat/libwrap.deb" "$native_ask_compat/socat"
mkdir -p "$native_ask_compat/bin"
printf '#!/bin/sh\nLD_LIBRARY_PATH="%s/socat/usr/lib/x86_64-linux-gnu" exec "%s/socat/usr/bin/socat" "$@"\n' \
  "$native_ask_compat" "$native_ask_compat" >"$native_ask_compat/bin/socat"
chmod 700 "$native_ask_compat/bin/socat"
run_path="$native_ask_compat/bin:$PATH"
env PATH="$run_path" socat -V
trap '"$native_ask_pg/bin/pg_ctl" -D "$native_ask_pg/data" -m immediate -w stop' EXIT
git show HEAD:scripts/e2e/envoy-session-delivery.sh >scripts/e2e/w13-services.sh
printf '%s  %s\n' f456b440d65d6dc2d8865ff72610f75aa892c8712aa7d3ff1f1bf8f76145a567 scripts/e2e/w13-services.sh | sha256sum --check
python3 - <<'PY'
from pathlib import Path
old=Path('scripts/e2e/dispatch-live-requests.sh').read_text()
stages = {
    '  TMUX_BUILD_PREFIX="$scratch/tmux" bash "$root/scripts/e2e/lib/build-tmux.sh" >"$proof/logs/tmux.log" 2>&1':
        '  TMUX_BUILD_PREFIX="$scratch/tmux" timeout --kill-after=10s 720s bash "$root/scripts/e2e/lib/build-tmux.sh" 2>&1 | tee "$proof/logs/tmux.log"',
    'codex_install_pinned "$scratch/codex"':
        'printf "W13 setup: installing pinned Codex\n"\ncodex_install_pinned "$scratch/codex"',
    'build_pair "$root" "$current"':
        'printf "W13 setup: building candidate web and plugin\n"\nbuild_pair "$root" "$current"',
    'start_stack head ':
        'printf "W13 setup: starting isolated Dispatch stack\n"\nstart_stack head ',
}
for before, after in stages.items():
    assert old.count(before) == 1
    old=old.replace(before, after)
assert old.count('scripts/e2e/envoy-session-delivery.sh') == 2
old=old.replace('scripts/e2e/envoy-session-delivery.sh','scripts/e2e/w13-services.sh')
for start in ('start_stack old ', 'start_stack no-send '):
    assert old.count(start) == 1
one=''.join(line for line in old.splitlines(keepends=True) if not line.startswith(('start_stack old ', 'start_stack no-send ')))
assert one.count('lib/live-requests.ts')==1
one=''.join(line for line in one.splitlines(keepends=True) if not line.startswith(('build_pair \"$old\"', 'ln -s \"$current/cli', '  go build -tags testhooks -overlay')))
one=one.replace('for variant in observe wait no-send;', 'for variant in observe;').replace('for variant in observe wait;', 'for variant in observe;').replace('\"$scratch/bin/no-send\" ', '')
Path('scripts/e2e/crossing.sh').write_text(one.replace('lib/live-requests.ts', 'lib/w13-crossing.ts'))
m=Path('scripts/e2e/lib/live-requests-model.ts').read_text()
assert m.count('return message(fixture.done);')==1
Path('scripts/e2e/lib/w13-crossing-model.ts').write_text(m.replace('return message(fixture.done);', 'const peer = /Reply (W13-CROSS-[a-f0-9-]+-ACK)\\./u.exec(words);\n    return message(peer ? peer[1] : fixture.done);'))
Path('scripts/e2e/lib/occurrence-model.ts').write_text(m.replace('function anthropic(', 'export function anthropic(').replace('function responses(', 'export function responses('))
PY

python3 - <<'PY'
from pathlib import Path
p=Path('scripts/e2e/lib/no-native-ask-codex-runtime.ts')
s=p.read_text()
needle='const { data: packet } = record("server", id, fields(JSON.parse(String(data))));'
assert s.count(needle)==1
s=s.replace('upstream.onmessage = ({ data }) => {','upstream.onmessage = async ({ data }) => {').replace(needle, needle.replace('data: packet','data: packet, barrier')+'\n          if(barrier)await barrier;')
p.write_text(s)
PY
cat >scripts/e2e/lib/w13-crossing-work.ts <<'W13_DRIVER'
import { withBrowser } from './live-conversation-browser';
import { within } from './live-conversation-runtime';
import { person } from './live-requests-fixtures';
import { appendFileSync, existsSync, mkdirSync, readFileSync, readdirSync, writeFileSync, realpathSync } from 'node:fs';
import { join, resolve } from 'node:path';
import assert from 'node:assert/strict';
import { Journal, waitFor, fields, blocks, text, render } from './live-conversation-runtime';
import { startBridge, startPi, recorder } from './live-requests-host';
import { fixture } from './live-requests-fixtures';
import { anthropic, responses } from './occurrence-model';
import { codexRuntime } from './no-native-ask-codex-runtime';
const [,,scratch,proof,head,base]=process.argv;
const stack=await waitFor('private stack',async()=>{
 const path=join(scratch,'stack-head/services.json');return existsSync(path)?JSON.parse(readFileSync(path,'utf8')):undefined;
},120000);
assert.match(stack.listener,/^http:\/\/127\.0\.0\.1:\d+$/);
const rig={root:resolve(import.meta.dir,'../../..'),work:join(scratch,'head'),stack,path:process.env.PATH};


import {readOffered} from './no-native-ask-codex-model';import {startPane} from './live-requests-pane';import {sse} from './no-native-ask-model';
const log=recorder(join(proof,'work.jsonl'),head,base);
import {readTakenMessages} from '../../../packages/claude-envoy/src/taken-messages';
const scenario=process.argv.at(-1);const mode=scenario.replace(/^good-/, '');const polling=mode==='wait';const fault=!polling&&!scenario.startsWith('good');let asked=false;let waitHandle;for(const host of ['codex']){
 const codex=host==='codex',pi=host==='pi';
 const folder=join(scratch,'structured-'+host+'-'+scenario),evidence=join(proof,host),cwd=join(folder,'cwd');mkdirSync(cwd,{recursive:true});mkdirSync(evidence);
 const data=fixture({host,scenario:'no-prompt',choice:'approve'},cwd);
 const trace='W13-DECISION-'+host;const task='W13-local-check-'+host;const planId='tool_plan_'+host,cmdId='tool_run_'+host;
 let sequence=0,planned=false,issued=false,seen=false;const effect=join(cwd,'pid'),after=join(cwd,'bad');
 const command=`python3 -c 'import time,os,pathlib; pathlib.Path("${effect}").write_text(str(os.getpid())); time.sleep(14); pathlib.Path("${after}").write_text("late")'`;
 const survivor=join(cwd,'survivor'),survived=join(cwd,'survived');let yielded=false;
 const background=`python3 -c 'import time,os,pathlib; pathlib.Path("${survivor}").write_text(str(os.getpid())); time.sleep(21); pathlib.Path("${survived}").write_text(str(os.getpid()))'`;
 let planSupported=false,finishedTask=false;
 const procReport=(pid)=>{try{const p=`/proc/${pid}`;return {pid,cmd:readFileSync(p+'/cmdline','utf8').split('\0').slice(0,4),stat:readFileSync(p+'/stat','utf8').split(') ').at(-1).split(' ').slice(0,20)}}catch{return null}};
 function think(model,id,tool){
  if(codex)return sse([{type:'response.created',response:{id}},
   {type:'response.output_item.done',item:{type:'reasoning',id:'rs_'+id,summary:[{type:'summary_text',text:trace}]}},
   {type:'response.output_item.done',item:tool},{type:'response.completed',response:{id,usage:{input_tokens:12,output_tokens:8,total_tokens:20,output_tokens_details:{reasoning_tokens:3}}}}]);
  return sse([{type:'message_start',message:{id,type:'message',role:'assistant',model,content:[],stop_reason:null,stop_sequence:null,usage:{input_tokens:12,output_tokens:1}}},
   {type:'content_block_start',index:0,content_block:{type:'thinking',thinking:'',signature:''}},
   {type:'content_block_delta',index:0,delta:{type:'thinking_delta',thinking:trace}},
   {type:'content_block_delta',index:0,delta:{type:'signature_delta',signature:'W13-local-signature'}},{type:'content_block_stop',index:0},
   {type:'content_block_start',index:1,content_block:{...tool,input:{}}},{type:'content_block_delta',index:1,delta:{type:'input_json_delta',partial_json:JSON.stringify(tool.input)}},
   {type:'content_block_stop',index:1},{type:'message_delta',delta:{stop_reason:'tool_use',stop_sequence:null},usage:{output_tokens:8}},{type:'message_stop'}]);
 }
 const endpoint=Bun.serve({hostname:'127.0.0.1',port:0,idleTimeout:60,async fetch(req){
  if(req.method!=='POST')return new Response(null,{status:404});if(new URL(req.url).pathname.endsWith('count_tokens'))return Response.json({input_tokens:7});
  const body=await req.json();const id=`fixture_${++sequence}`;assert(sequence<=65);
  const messages=blocks(body.messages??body.input),input=render(messages.filter(b=>b.role==='user'));
  const tools=blocks(body.tools);const answer=(value:string)=>codex?responses(id,{type:'message',id:`msg_${id}`,role:'assistant',status:'completed',phase:'final_answer',content:[{type:'output_text',annotations:[],text:value}]}):anthropic(body.model,id,{type:'text',text:value});
  const name=pi?'todo':codex?'update_plan':'TaskCreate';const plan=tools.find(x=>x.name===name);const offered=codex?readOffered(body).leaf:tools.map(t=>t.name);
  const call=(name,args,callId)=>codex?{type:'function_call',id:`fc_${id}`,call_id:callId,name,arguments:JSON.stringify(args)}:{type:'tool_use',id:callId,name,input:args};
  if(!tools.length&&!codex)return answer('Local');
  if(input.includes('W13-FOLLOW'))return answer('W13-FINISHED');
  if(input.includes('W13-STOP-WORK')){
   if(codex&&!yielded){yielded=true;return responses(id,call('exec_command',{cmd:background,yield_time_ms:300},'tool_w13_yielded'))}if(issued){
    if(polling&&!asked){
      const output=messages.findLast(m=>m.type==='function_call_output'&&m.call_id===cmdId);
      const handle=String(output?.output??'').match(/Process running with session ID (\d+)/)?.[1];
      const active=runtime.wire.backend.findLast(x=>x.packet.params?.item?.id===cmdId&&x.packet.method==='item/started');
      assert(handle&&handle===active.packet.params.item.processId&&offered.includes('write_stdin'));
      waitHandle=handle;asked=true;log({id,waitHandle,polling,tool:'write_stdin',output:output.output.slice(0,208)});
      return responses(id,call('write_stdin',{session_id:Number(handle),chars:'',yield_time_ms:30000},'w13_waiting_input'));
    }
    return answer('WORK-RAN-THROUGH');
   }issued=true;
   const t=call(pi?'bash':codex?'exec_command':'Bash',codex?{cmd:command,yield_time_ms:polling?300:30000}:{command},cmdId);return codex?responses(id,t):anthropic(body.model,id,t);
  }
  if(!input.includes('W13-PLAN'))return answer(input.includes('W13-HELLO-IN')?'W13-HELLO':'W13-SEED-READY');
  if(planned){const last=messages.slice(-2);if(render(last).includes(planId))seen=true;log({host,seen,last:render(last).slice(-1300)});if(pi&&!finishedTask){finishedTask=true;return anthropic(body.model,id,call('todo',{op:'done',task,i:'Finish local check'},'tool_done_pi'))}return answer('W13-PLAN-ANSWER')}
  planned=true;planSupported=offered.includes(name);log({host,id,plan,offered,planSupported});if(!planSupported){assert(codex&&offered.includes('exec_command'));return think(body.model,id,call('exec_command',{cmd:'printf W13-TOOL-DETAIL'},planId))}
  const args=pi?{op:'init',i:'Check local work',list:[{phase:'Review',items:[task]}]}:codex?{plan:[{step:task,status:'in_progress'}]}:{subject:task,description:'Check the local fixture',activeForm:'Checking the local fixture'};
  return think(body.model,id,call(name,args,planId));
 }});
 let runtime,session;
 try{
  const run={scratch,rig,folder,evidence,fixture:data,model:{url:endpoint.url.origin},record:log};
  const probePath=join(evidence,'relay-only.jsonl');let heldThread,heldTurn,otherTurn=Bun.randomUUIDv7();
  const shadow=(snapshot)=>{
   const actual=runtime.rollout(heldThread);
   if(mode==='start')assert(!existsSync(probePath));
   if(mode==='fork')writeFileSync(probePath,actual.slice(0,-5));
   if(mode==='resume')writeFileSync(probePath,actual.replaceAll(heldTurn,otherTurn));
   log({snapshot,heldThread,heldTurn,otherTurn,mode,original:actual.length,bytes:existsSync(probePath)?readFileSync(probePath).length:null});
   if(existsSync(probePath))writeFileSync(join(evidence,'observed-'+snapshot+'.jsonl'),readFileSync(probePath));
  };
  if(codex){runtime=await codexRuntime(rig,'structure-'+scenario,{model:'gpt-5.5',modify(row){
    const {packet}=row;
    if(fault&&row.route==='backend'&&row.direction==='server'){
      if(packet.result?.thread?.path)return {...packet,result:{...packet.result,thread:{...packet.result.thread,path:probePath}}};
      if(heldTurn&&packet.method==='turn/completed'&&packet.params.turn.id===heldTurn&&packet.params.turn.status==='interrupted')shadow('interrupted');
    }
    return packet;
  }});const sch=join(evidence,'schema');mkdirSync(sch);
   const spec=Bun.spawnSync([runtime.codex,'app-server','generate-json-schema','--experimental','--out',sch]);log({schema:spec.exitCode});
   const cfg=join(runtime.home,'config.toml');const settings=readFileSync(cfg,'utf8').replace(/^base_url = .+$/m,`base_url = "${endpoint.url.origin}/v1"`);assert(settings.includes(endpoint.url.origin));writeFileSync(cfg,settings);
   const pane=await runtime.pane('served',[runtime.dispatch,'codex']);await runtime.thread('thread/start');await runtime.trust();const prev=runtime.wire.terminal.length;await pane.send('/new');let thread=await runtime.thread('thread/start',prev);const target=thread;
   if(mode==='fork'||mode==='resume'){
    const cut=runtime.wire.backend.length;await pane.send('W13-SEED');
    await waitFor('seed turn for real terminal operation',async()=>runtime.wire.backend.slice(cut).find(x=>x.packet.method==='turn/completed'&&x.packet.params?.threadId===target&&x.packet.params?.turn?.status==='completed'),25000);
    const otherCut=runtime.wire.terminal.length;let newer;
    if(mode==='resume'){
     await pane.send('/new');newer=await runtime.thread('thread/start',otherCut);assert.notEqual(newer,target);
     const resumeCut=runtime.wire.terminal.length;await pane.send(`/resume ${target}`);thread=await runtime.thread('thread/resume',resumeCut);assert.equal(thread,target);
    }else if(mode==='fork'){
     await pane.send('/fork');thread=await runtime.thread('thread/fork',otherCut);assert.notEqual(thread,target);
    }else throw new Error(mode);
    log({host,mode,target,newer,thread});
   }
   session={session:thread,send:(msg)=>pane.send(msg),close:async()=>{}};
  }else session=await (pi?startPi(run):host==='pane'?startPane(run):startBridge(run));
  const id=session.session;await session.send('W13-HELLO-IN');
  await within('Native task and stop '+host,async({signal})=>withBrowser(stack.url,person,process.env.LEGION_TEST_CHROMIUM??Bun.which('chromium')??undefined,join(evidence,'work.zip'),signal,async view=>{
   const page=view.page;const snapshot=async(mode)=>{
    const rows=await page.getByTestId('agent-plan-row').allInnerTexts();const visible=await page.getByTestId('agent-reasoning').allInnerTexts();const toggles=await page.locator('[data-testid="agent-reasoning-toggle"]').evaluateAll(nodes=>nodes.map(n=>n.getAttribute('aria-expanded')));
    const frames=view.frames.filter(r=>['plan','turn','subagents'].includes(r.frame.kind)||render(r.frame).includes(planId)).slice(-12);
    log({host,id,mode,rows,visible,toggles,frames,body:(await page.locator('body').innerText()).slice(-900)});return {rows,visible,toggles};
   };
   try{
    await view.open(id);await view.replayed();await page.getByText('W13-HELLO',{exact:true}).last().waitFor({state:'visible',timeout:18000});
    await session.send('W13-PLAN');await page.getByText(/^(W13-PLAN-ANSWER|PLAN-ABSENT)$/).last().waitFor({state:'visible',timeout:26000});
    if(planSupported)await waitFor('task reached the live session',async()=>view.frames.find(r=>r.frame.kind==='plan'&&JSON.stringify(r.frame).includes(task)),10000);const first=await snapshot('live');await view.reload();await view.replayed();const reloaded=await snapshot('reload');
    await session.send('W13-STOP-WORK');const proc=await waitFor('active native shell process',async()=>{const pid=existsSync(effect)?Number(readFileSync(effect,'utf8')):0;if(pid<=1)return;try{const stat=readFileSync(`/proc/${pid}/stat`,'utf8').split(') ').at(-1).split(' ');return {pid,birth:stat[19]}}catch{}},22000);
    const live=()=>{try{const s=readFileSync(`/proc/${proc.pid}/stat`,'utf8').split(') ').at(-1).split(' ');return s[19]===proc.birth&&s[0]!=='Z'}catch{return false}};
    if(polling)await waitFor('actual write_stdin call',async()=>asked&&runtime.rollout(id).includes('w13_waiting_input')||undefined,9000);
    const group=page.getByRole('button',{name:/^Ran [23] commands$/});
    if(!polling){
      await group.waitFor({state:'visible',timeout:9000});
      const controls=await group.getAttribute('aria-controls');assert(controls&&new Set(controls.split(' ')).size===2);
      if(await group.getAttribute('aria-expanded')==='false')await group.click();
      await page.locator(`[data-tool-call-id="${cmdId}"]`).first().waitFor({state:'visible',timeout:4000});
    }
    const actual=procReport(proc.pid);assert(actual&&live()&&actual.cmd.join(' ').includes(effect));log({host,id,proc,actual,before:live(),polling});
    const sample=async stage=>{const data=await runtime.rpc('thread/backgroundTerminals/list',{threadId:id});log({id,stage,data});return data};
    const active=await waitFor('the actual foreground start',async()=>runtime.wire.backend.findLast(x=>x.packet.params?.threadId===id&&x.packet.params?.item?.id===cmdId&&x.packet.method==='item/started'),6000);
    const yieldedStart=runtime.wire.backend.findLast(x=>x.packet.method==='item/started'&&x.packet.params?.item?.id==='tool_w13_yielded'&&x.packet.params.threadId===id&&x.packet.params.turnId===active.packet.params.turnId);assert(yieldedStart);
    const both=await waitFor('both native process handles listed after their starts',async()=>{const pre=await sample('before');const data=pre.result.data;assert(Array.isArray(data));return [active,yieldedStart].every(row=>data.some(t=>t.itemId===row.packet.params.item.id&&t.processId===row.packet.params.item.processId))?pre:undefined},6000);
    assert.equal(both.result.data.length,2);
    const itemRead=await runtime.rpc('thread/items/read',{threadId:id,turnId:active.packet.params.turnId,itemIds:['tool_w13_yielded',cmdId]});log({itemRead});
    const listed=await runtime.rpc('thread/items/list',{threadId:id,turnId:active.packet.params.turnId});log({listed});
    writeFileSync(join(evidence,'before.jsonl'),runtime.wire.backend.map(x=>JSON.stringify(x)).join('\n'));writeFileSync(join(evidence,'rollout-before.jsonl'),runtime.rollout(id));
    const bgProc=codex?procReport(Number(readFileSync(survivor,'utf8'))):null;if(codex){log({host,id,bgProc});assert(bgProc&&bgProc.pid!==proc.pid&&bgProc.cmd.join(' ').includes(survivor))}const click=performance.now();
    let reply;page.on('response',async r=>{if(r.url().endsWith('/interrupts')&&r.request().method()==='POST'){const aliveAtHttp=live();reply={status:r.status(),aliveAtHttp,yieldedHttp:procReport(bgProc.pid),body:await r.json()};log({host,id,reply})}});
    heldThread=id;heldTurn=active.packet.params.turnId;if(fault)shadow('before');
    const interruptURL = `${stack.url}/api/v1/agents/${encodeURIComponent(id)}/interrupts`;
    const stopRequests = [];
    page.on('request', request => {
      if (request.url() === interruptURL && request.method() === 'POST') stopRequests.push(request.postDataJSON());
    });
    let stopError;
    if (fault) {
      try { await view.stop(); } catch (err) { stopError = String(err); }
    } else {
      const stop = page.getByRole('button', {name: 'Stop', exact: true});
      await stop.evaluate(button => {
        button.dataset.w13TrustedClicks = '0';
        button.addEventListener('click', event => {
          if (event.isTrusted) button.dataset.w13TrustedClicks = String(Number(button.dataset.w13TrustedClicks) + 1);
        });
      });
      let release;
      const released = new Promise(resolve => { release = resolve; });
      await page.route(interruptURL, async route => {
        await released;
        await route.continue();
      });
      const stopping = view.stop().catch(err => { stopError = String(err); });
      try {
        const held = page.getByRole('button', {name: 'Stopping…', exact: true});
        await held.waitFor({state: 'visible', timeout: 4500});
        await waitFor('first browser Stop request', async () => stopRequests[0], 4500);
        assert.equal(await held.getAttribute('aria-disabled'), 'true');
        await held.click({force: true, timeout: 4500});
        assert.equal(await held.getAttribute('data-w13-trusted-clicks'), '2');
      } finally {
        release();
        await stopping;
        await page.unroute(interruptURL);
      }
      assert.equal(stopError, undefined);
    }
    assert.deepEqual(stopRequests.map(request => request.turn_id), [heldTurn]);
    log({id, mode, stopRequests});
    await waitFor('Stop outcome',async()=>reply?.body?.turn_id===heldTurn||undefined,6000);
    const status=await page.getByTestId('agent-stop-outcome').innerText();
    const aliveAtSuccess=live(),yieldedAtSuccess=procReport(bgProc.pid);log({id,aliveAtSuccess,yieldedAtSuccess,status,stopError,reply,waitHandle,heldTurn});
    await sample('after');
    const msg = 'W13-FOLLOW-' + crypto.randomUUID();
    const composer = page.getByTestId('agent-composer');
    const send = composer.getByRole('button', {name: 'Send', exact: true});
    const sendURL = `${stack.url}/api/v1/agents/${encodeURIComponent(id)}/messages`;
    const sendRequests = [];
    page.on('request', request => {
      if (request.url() === sendURL && request.method() === 'POST') sendRequests.push(request.postDataJSON());
    });
    let sent;
    if (fault) {
      sent = await view.send(msg);
    } else {
      await send.evaluate(button => {
        button.dataset.w13TrustedClicks = '0';
        button.addEventListener('click', event => {
          if (event.isTrusted) button.dataset.w13TrustedClicks = String(Number(button.dataset.w13TrustedClicks) + 1);
        });
      });
      let release;
      const released = new Promise(resolve => { release = resolve; });
      await page.route(sendURL, async route => {
        if (route.request().method() === 'POST') await released;
        await route.continue();
      });
      const submitting = view.send(msg);
      try {
        await waitFor('first browser Send request', async () => sendRequests[0], 6000);
        await send.click({force: true, timeout: 4500});
        assert.equal(await send.getAttribute('data-w13-trusted-clicks'), '2');
      } finally {
        release();
        try { sent = await submitting; } finally { await page.unroute(sendURL); }
      }
    }
    assert.deepEqual(sendRequests.map(request => request.body), [msg]);
    log({id, mode, sendRequests, stored: sent.id});
    const attempts=()=>runtime.wire.backend.filter(r=>r.packet.method==='thread/queue/add'&&r.packet.params.threadId===id&&JSON.stringify(r.packet.params).includes(msg));
    const userItems=()=>runtime.wire.backend.filter(r=>r.packet.method==='item/completed'&&r.packet.params.threadId===id&&r.packet.params.item?.type==='userMessage'&&attempts().some(a=>a.packet.params.clientUserMessageId===r.packet.params.item.clientId));
    const marker=async()=>(await readTakenMessages(runtime.pluginData,id,new Set([sent.id]))).has(sent.id);
    const capture=async stage=>{
      const beforeMarker=await marker();const req=await fetch(`${stack.url}/api/v1/messages/${sent.id}`,{headers:{'X-Dispatch-User':stack.person}});assert(req.ok);const {message}=await req.json();assert(message.id===sent.id&&message.body===msg&&message.author.kind==='user');
      const queued=await runtime.rpc('thread/queue/list',{threadId:id});const take=await marker();
      const measured={id,stage,sent:sent.id,msg,queued:queued.result,attempt:message.deliveries[0],beforeMarker,take,users:userItems().map(x=>x.sequence),inRollout:runtime.rollout(id).includes(msg),calls:attempts().map(x=>x.sequence),late:existsSync(after),alive:live()};log(measured);return measured;
    };
    await waitFor('native admission',async()=>attempts()[0]||undefined,11000).catch(()=>{});await capture('browser-admission');
    await Bun.sleep(Math.max(1,15000-(performance.now()-click)));
    const survivorNow=procReport(bgProc.pid);log({windowMs:performance.now()-click,survivorNow,late:existsSync(after),alive:live()});
    await waitFor('yielded process marker',async()=>existsSync(survived)&&Number(readFileSync(survived,'utf8'))===bgProc.pid||undefined,27000);
    const final=await capture('browser-final');const screen=await snapshot('finished');
    const ends=runtime.wire.backend.filter(x=>x.packet.method==='thread/backgroundTerminals/terminate');
    const answer=await page.getByText('W13-FINISHED',{exact:true}).last().isVisible();log({id,mode,answer,afterWindowMs:performance.now()-click,late:existsSync(after),yieldedPid:bgProc.pid,survivingPid:Number(readFileSync(survived,'utf8')),ends:ends.map(x=>x.packet.params.processId)});
    assert(yieldedAtSuccess?.stat[19]===bgProc.stat[19]&&survivorNow?.stat[19]===bgProc.stat[19]);assert(!live());
    if(fault){assert(/interrupt.*command.*running/i.test(status));assert(reply.body.outcome==='cannot_stop'&&reply.aliveAtHttp&&existsSync(after)&&!ends.length&&status===reply.body.reason);}
    else {assert.equal(reply.body.outcome,'stopped');assert(!reply.aliveAtHttp&&!aliveAtSuccess&&!existsSync(after)&&ends.length===1&&ends[0].packet.params.processId===active.packet.params.item.processId,'foreground survived or wrong terminal');}
    log({id,case:'legacy-disposition',receipt:final.attempt.write_receipt??null,attempt:final.attempt.attempt,accepted:final.attempt.accepted_at});
    assert(final.attempt.write_receipt==null&&final.attempt.written_at==null,'unexpected write-receipt schema in isolated legacy source');
    assert(final.attempt.accepted_as==='user_turn'&&final.attempt.accepted_at&&final.beforeMarker&&final.attempt.state==='sent'&&final.queued.data.length===0&&final.take&&final.inRollout&&final.users.length===1&&answer,'browser Send did not complete');
    assert.equal(final.attempt.message_id, sent.id);
    assert.equal(final.attempt.session_id, id);
    assert.equal(final.attempt.attempt, 1);
    assert.ok(final.attempt.envelope_id);
    assert.equal(attempts().length, 1);
    await view.reload();
    assert(view.frames.some(row => row.mode === 'replay'));
    const user = page.getByText(msg, {exact: true});
    await user.waitFor({state: 'visible', timeout: 15000});
    assert.equal(await user.count(), 1);
    await page.getByText('W13-FINISHED', {exact: true}).last().waitFor({state: 'visible', timeout: 15000});
    const reconnected = await capture('after-reconnect');
    assert.deepEqual(reconnected.attempt, final.attempt);
    assert.deepEqual(reconnected.users, final.users);
    assert.equal(reconnected.calls.length, 1);
    assert(reconnected.beforeMarker && reconnected.take && reconnected.inRollout);
    log({id,mode,replayed:view.frames.filter(row => row.mode === 'replay').length,verdict:'PASS'});
   }finally{await snapshot('final').catch(()=>{});writeFileSync(join(evidence,'backend.jsonl'),runtime.wire.backend.map(x=>JSON.stringify(x)).join('\n'));writeFileSync(join(evidence,'rollout.jsonl'),runtime.rollout(id));writeFileSync(join(evidence,'raw-terminal.json'),JSON.stringify(runtime.wire.terminal.filter(x=>x.packet.method?.startsWith('rawResponse'))));}
  }),120000);
 }catch(e){log({host,error:String(e?.stack??e).slice(0,680),sequence,planned,issued});process.exitCode=1}
 finally{await session?.close();await runtime?.close();await endpoint.stop(true)}
}

W13_DRIVER
cat >scripts/e2e/lib/w13-crossing.ts <<'WRAP'
import {mkdirSync,appendFileSync} from 'node:fs';import {join} from 'node:path';
const [,,scratch,proof,...other]=process.argv;let fail=false;
for(const item of ["resume", "good-resume"]){
 const dir=join(proof,item);mkdirSync(dir);
 const child=Bun.spawn([process.execPath,join(import.meta.dir,'w13-crossing-work.ts'),scratch,dir,...other,item],{stdout:'inherit',stderr:'inherit'});
 const result=await child.exited;console.log({item,result});appendFileSync(join(proof,'live-cases.jsonl'),JSON.stringify({item,result})+'\n');if(result!==0)fail=true;
}
if(fail)process.exitCode=1;
WRAP
sha256sum scripts/e2e/lib/w13-crossing*.ts scripts/e2e/crossing.sh
LEGION_TEST_PG_DSN="$dsn" PATH="$run_path" GOMAXPROCS=3 GOFLAGS=-p=3 bash scripts/e2e/crossing.sh approval
