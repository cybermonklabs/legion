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

printf '%s  %s\n' e9cd68c1f0733c5889db1e8f267cfd3069a7501d78f00af301d62d7054181426 /work/in/viewer.patch | sha256sum --check
git apply --index /work/in/viewer.patch
git write-tree | tee "$report/viewer-final.tree"
test "$(cat "$report/viewer-final.tree")" = e6eeaae6cb9c443ab892f624262319ad2b0eba8b
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/contracts && bun run gen:api && bun run build)

row=packages/dispatch/web/src/features/agent-view/parts/event-rows.tsx
cp "$row" "$report/event-rows-original.tsx"
python3 - "$row" <<'W13_HIDE_VIEWER'
from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text()
branch = '      if (data.backgroundJobs !== undefined) {\n        return (\n          <BackgroundResult'
assert source.count(branch) == 1
path.write_text(source.replace(branch, branch.replace('data.backgroundJobs !== undefined', 'false')))
W13_HIDE_VIEWER
control=0
(cd packages/dispatch && bun run test:web web/src/features/agent-view/AgentConversationPage.test.tsx -t 'Oh My Pi background results remain compact') >"$report/compact-disabled.log" 2>&1 || control=$?
cp "$report/event-rows-original.tsx" "$row"
git diff --exit-code -- "$row"
printf 'compact-disabled\t%s\n' "$control" > "$report/viewer-verdicts.tsv"
cat "$report/compact-disabled.log"
test "$control" = 1
python3 - "$report/compact-disabled.log" <<'W13_RED'
from pathlib import Path
import re, sys
log = Path(sys.argv[1]).read_text()
assert re.search(r'^\(fail\).*Oh My Pi background results remain compact', log, flags=re.M), log
W13_RED

result=0
run_case() {
  local name=$1 code=0
  shift
  "$@" >"$report/$name.log" 2>&1 || code=$?
  printf '%s\t%s\n' "$name" "$code" >> "$report/viewer-verdicts.tsv"
  cat "$report/$name.log"
  if [[ "$code" != 0 ]]; then result=1; fi
}
run_case dispatch bash -c 'cd packages/dispatch && bun run test:web web/src/features/agent-view/AgentConversationPage.test.tsx web/src/features/agent-view/AgentThread.boundary.test.tsx web/src/features/agent-view/conversation.test.ts web/src/features/agent-view/agent-history.test.ts'
run_case pi-envoy bash -c 'cd packages/pi-envoy && bun run test:main extensions/envoy.test.ts src/transcript-messages.test.ts'
run_case pi-shared bash -c 'cd packages/pi-shared && bun run test:main src/agent-stream-history.test.ts src/agent-stream.test.ts'
run_case contracts bash -c 'cd packages/contracts && bun run test src/agent-stream.test.ts'
run_case pi-envoy-types bash -c 'cd packages/pi-envoy && bun run typecheck'
run_case pi-shared-types bash -c 'cd packages/pi-shared && bun run typecheck'
exit "$result"
