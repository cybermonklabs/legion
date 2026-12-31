import assert from "node:assert/strict";
import { existsSync, mkdirSync, readFileSync, rmdirSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { Server } from "node:net";
import { basename, dirname, join } from "node:path";
import { json, object, parseJSON, readObject, records, runCommand, writeJSON, type RecordObject } from "./codex-recovery-io.ts";

const RELEASE = "example-release";
const PROJECT = "EXAMPLE";
const REPO = "example/recovery-staging-sandbox";
const TARGET = { mode: "staging", project: PROJECT, repo: REPO, dispatch: "https://dispatch.staging.example", github: "https://api.github.com" };
const PREVIOUS_STATE: Record<string, string> = { before: "started", resumed: "interrupted", completed: "released", later: "completed" };

type CaseName = "agent" | "launcher" | "container" | "replacement";
interface FixtureState {
  case: CaseName;
  issue: string;
  title: string;
  spec: string;
  fault: string;
  native_status: string;
  native_events: RecordObject[];
  state: string;
  serial: number;
  run_dir: string;
  file?: string;
  restored?: boolean;
  lean?: boolean;
  census?: boolean;
}

function optionalBool(value: unknown): boolean | undefined {
  assert(value === undefined || typeof value === "boolean");
  return value;
}

function readState(path: string): FixtureState | undefined {
  if (!existsSync(path)) return undefined;
  const value = readObject(path);
  const { case: caseName, issue, title, spec, fault, native_status, native_events, state, serial, run_dir, file } = value;
  assert(caseName === "agent" || caseName === "launcher" || caseName === "container" || caseName === "replacement");
  assert(typeof issue === "string" && typeof title === "string" && typeof spec === "string" && typeof fault === "string"
    && typeof native_status === "string" && typeof state === "string" && typeof serial === "number" && typeof run_dir === "string"
    && (file === undefined || typeof file === "string"));
  return { case: caseName, issue, title, spec, fault, native_status, native_events: records(native_events), state, serial, run_dir, file,
    restored: optionalBool(value.restored), lean: optionalBool(value.lean), census: optionalBool(value.census) };
}

function output(value: unknown): void { console.log(json(value)); }

function issueRead(state: FixtureState) {
  return { key: state.issue, title: state.title, project: PROJECT, repo: REPO, status: state.native_status, last_seq: state.native_events.length, labels: [] };
}

function runtime(state: FixtureState, stage: string, fault: string) {
  const isNew = stage !== "before";
  function identity(component: string) {
    let changed = isNew && (state.case === component || state.case === "replacement" ||
      (state.case === "container" && ["agent", "launcher"].includes(component)));
    if (isNew && component === "disk" && fault === "wrong-disk") changed = state.case !== "replacement";
    if (isNew && component === "pod" && fault === "wrong-pod") changed = state.case !== "replacement";
    if (isNew && component === state.case && fault === "no-restart") changed = false;
    return `${component}-${changed ? 2 : 1}`;
  }
  return { issue: state.issue, program: "codex", run: "attempt-a", turn: isNew ? "turn-b" : "turn-a",
    generation: isNew ? 2 : 1, launch: isNew ? 2 : 1, disk_owner_pod: isNew && fault === "wrong-disk-owner" ? "foreign-pod" : identity("pod"),
    pod: identity("pod"), disk: identity("disk"), agent: identity("agent"), launcher: identity("launcher"), container: identity("container") };
}

function contents(stage: string, fault: string): string {
  let marker = "-- checkpoint ab12ab12ab12ab12ab12ab12ab12ab12\n";
  const theorem = "theorem codexRecovery (n : Nat) : 0 + n = n := by\n";
  if (["completed", "later"].includes(stage) && fault !== "unfinished-proof") return marker + theorem + "  simp\n";
  if (stage === "resumed" && fault === "changed-bytes") marker = marker.replaceAll("ab12", "cd34");
  return marker + theorem + "  sorry\n";
}

function option(args: string[], name: string): string {
  const index = args.indexOf(name);
  assert(index >= 0 && index + 1 < args.length);
  return args[index + 1];
}

function event(state: FixtureState, type: string, payload: RecordObject): RecordObject {
  return { seq: state.native_events.length + 1, issue_key: state.issue, type, payload };
}

async function dispatchFixture(root: string, state: FixtureState, fault: string, args: string[]): Promise<number> {
  assert(!Object.hasOwn(process.env, "STAGING_RUN_SCRATCH_TOKEN") && !Object.hasOwn(process.env, "DISPATCH_TOKEN"));
  const issuePath = `/api/v1/issues/${state.issue}`;
  async function stoppedCapture() {
    assert.equal(state.state, "cleaned");
    const stopped = join(state.run_dir, "snapshots", "stopped");
    if (!existsSync(stopped)) {
      const result = await runCommand([Bun.which("bun") ?? "bun", "staging-run.ts", "capture", "--run-dir", state.run_dir, "--label", "stopped"], 30, {}, undefined, null);
      process.stderr.write(result.stderr);
      assert.equal(result.code, 0);
    }
    return stopped;
  }
  if (args[0] === "api") {
    const path = new URL(option(args, "--path"), "http://dispatch");
    assert(path.pathname.startsWith("/api/v1/"));
    if (path.pathname === issuePath && !path.search) output(issueRead(state));
    else {
      assert.equal(path.pathname, `${issuePath}/events`);
      const cursor = Number(path.searchParams.get("after"));
      const limit = Number(path.searchParams.get("limit"));
      assert(path.searchParams.has("after") && path.searchParams.has("limit") && Number.isInteger(cursor) && Number.isInteger(limit));
      let events = state.native_events;
      if (state.state === "cleaned" && state.census) {
        events = records(parseJSON(readFileSync(join(await stoppedCapture(), "events.json"))));
        if (["reopen-during-census", "stopped-history-regressed"].includes(fault) && Number(readFileSync(join(root, "workflow-reads"), "utf8")) > 2)
          events = events.slice(0, 4);
        if (existsSync(join(root, "final-workflow-read"))) {
          if (fault === "lost-cleanup-reply-stale") events = events.slice(0, 4);
          if (fault === "cleanup-history-prefix" || fault === "lost-cleanup-reply-prefix") {
            const seq = fault === "cleanup-history-prefix" ? 4 : 5;
            const { payload } = events[seq - 1];
            assert(object(payload));
            payload.rewritten = true;
          }
        }
      }
      output(events.slice(cursor, cursor + limit));
    }
    return 0;
  }
  assert.equal(args[0], "proxy");
  assert.equal(process.env.DISPATCH_TOKEN_BROKER, "1");
  assert.equal(process.env.DISPATCH_URL, "https://dispatch.staging.example");
  assert.equal(process.env.AGENT_SECRETS_URL, "https://broker.staging.example");
  const socket = option(args, "--socket");
  let requestError: unknown;
  const server = createServer(async (req, res) => {
    try {
      assert.equal(req.method, "GET");
      assert(!Object.hasOwn(req.headers, "authorization"));
      assert(req.url);
      const path = new URL(req.url, "http://dispatch");
      let data: unknown;
      if (path.pathname === `/api/v2/projects/${PROJECT}/issues`) {
        assert.equal(state.state, "created");
        assert.equal(fault, "lost-create");
        assert.deepEqual(new Set(path.searchParams.keys()), new Set(["updated_from", "limit"]));
        assert.deepEqual(path.searchParams.getAll("limit"), ["100"]);
        data = { items: [issueRead(state)], total: 1, limit: 100, offset: 0 };
      } else {
        assert.equal(path.pathname, `/api/v2/issues/${state.issue}/workflow`);
        assert(!path.search);
        const receipt = readObject(join(await stoppedCapture(), "controller-receipts.json"));
        const workflow = receipt.workflow;
        assert(object(workflow));
        if (fault === "first-stopped-receipt" && !existsSync(join(root, "first-workflow-read"))) {
          writeFileSync(join(root, "first-workflow-read"), "");
          const report = records(workflow.attempts)[0].report;
          assert(object(report));
          report.id = "receipt-b";
        }
        if (["reopen-during-census", "stopped-history-regressed"].includes(fault)) {
          const reads = join(root, "workflow-reads");
          const count = existsSync(reads) ? Number(readFileSync(reads, "utf8")) + 1 : 1;
          writeFileSync(reads, String(count));
          if (count !== 2) Object.assign(workflow, { revision: 4, status: "backlog" });
        }
        if (fault.startsWith("lost-cleanup-reply-") || fault === "cleanup-history-prefix") {
          writeFileSync(join(root, "final-workflow-read"), "");
          if (fault === "lost-cleanup-reply-stale") Object.assign(workflow, { revision: 4, status: "backlog" });
        }
        data = workflow;
      }
      const body = Buffer.from(json(data));
      res.writeHead(200, { "Content-Length": body.length });
      res.end(body);
    } catch (error) {
      requestError = error;
      res.destroy();
    }
  });
  const bound = Promise.withResolvers<void>();
  server.once("error", bound.reject);
  server.listen(socket, bound.resolve);
  await bound.promise;
  try {
    const boundary = args.indexOf("--");
    assert(boundary >= 0 && args.length > boundary + 1);
    const child = Bun.spawn(args.slice(boundary + 1), {
      env: { ...process.env, DISPATCH_PROXY_SOCKET: socket }, stdin: "inherit", stdout: "inherit", stderr: "inherit",
    });
    const code = await child.exited;
    if (requestError !== undefined) throw requestError;
    return code;
  } finally {
    const closed = Promise.withResolvers<void>();
    server.close(error => error ? closed.reject(error) : closed.resolve());
    await closed.promise;
  }
}

function faultFixture(state: FixtureState, fault: string, args: string[], stateFile: string): number {
  const [op, caseName, issue, requestedRelease, filename, ...tail] = args;
  assert(!Object.hasOwn(process.env, "STAGING_RUN_SCRATCH_TOKEN"));
  assert.deepEqual([caseName, issue, requestedRelease], [state.case, state.issue, RELEASE]);
  if (op === "arm") {
    assert(state.state === "created" && state.spec.includes(`\`${filename}\``));
    Object.assign(state, { state: "armed", file: filename });
  } else if (op === "wait") {
    assert(tail.length === 1 && Object.hasOwn(PREVIOUS_STATE, tail[0]));
    assert.equal(state.state, PREVIOUS_STATE[tail[0]]);
    if (tail[0] === "later") assert(state.lean);
    output({ session: "worker-session" });
  } else if (op === "interrupt" || op === "release") {
    const [stage, next] = op === "interrupt" ? ["before", "interrupted"] : ["resumed", "released"];
    assert(state.state === stage && filename === state.file);
    const observed = runtime(state, stage, fault);
    const hold = op === "release" && fault === "late-gate" ? "new-hold-5" : "persistent-hold-4";
    assert.deepEqual(tail, [observed.pod, String(observed.generation), String(observed.launch), hold]);
    state.state = next;
    if (fault === "interrupt-failure" && op === "interrupt") {
      writeJSON(stateFile, state);
      console.error("private fixture interruption diagnostic");
      return 9;
    }
    if (op === "interrupt") output({ id: caseName === "replacement" ? "native-round-7" : "targeted-action-7" });
  } else {
    assert(op === "off" && !["created", "cleaned"].includes(state.state));
    state.restored = true;
  }
  writeJSON(stateFile, state);
  return 0;
}

async function invokeHook(args: string[], phase: string, payload: object): Promise<RecordObject> {
  const env = { ...process.env };
  delete env.STAGING_RUN_SCRATCH_TOKEN;
  const response = await runCommand([option(args, "--recovery-hook"), phase], 30, { stdin: Buffer.from(json(payload)), env }, undefined, null);
  process.stderr.write(response.stderr);
  assert.equal(response.code, 0);
  if (phase === "before-refs") {
    const data = parseJSON(response.stdout);
    assert(object(data));
    return data;
  }
  return {};
}

async function cleanupFixture(root: string, state: FixtureState, fault: string, args: string[], runDir: string): Promise<number> {
  assert((state.state === "created" && ["partial-create", "lost-create"].includes(fault)) || state.restored);
  const lostReply = fault.startsWith("lost-cleanup-reply-");
  const clean = state.state === "later" && (lostReply || [
    "none", "", "deferred-task-read", "default-elan", "stop-during-cleanup", "stop-append", "stop-duplicate",
    "native-slot-key", "stop-open-slot", "first-stopped-receipt", "capture-workflow-advance", "newer-stopped-history",
    "earlier-reopen", "receipt-without-authorization", "late-reopen", "late-close", "stale-stopped-workflow",
    "conflicting-stop-authorization", "conflicting-stopped-workflow", "reopen-during-census", "stopped-history-regressed", "cleanup-history-prefix",
  ].includes(fault));
  assert.notEqual(args.includes("--abort"), clean);
  if (clean) {
    const captured = records(parseJSON(readFileSync(join(runDir, "snapshots", "later", "events.json"))));
    if (fault === "capture-workflow-advance") captured.push({ seq: 4, issue_key: state.issue, type: "comment.created", payload: {} });
    assert.deepEqual(state.native_events, captured);
  }
  if (fault === "earlier-reopen") {
    for (const status of ["backlog", "in_progress"])
      state.native_events.push(event(state, "issue.updated", { status, changed: ["status"] }));
  }
  const stateFile = join(root, "state.json");
  writeJSON(stateFile, state);
  const kind = state.native_status === "triage" ? "triage" : "admitted";
  await invokeHook(args, "before-stop", { issue: issueRead(state), kind });
  state.native_status = "backlog";
  state.native_events.push(event(state, "issue.updated", { status: "backlog", changed: ["status"] }));
  if (fault === "stale-stopped-workflow") state.native_events.push(event(state, "comment.created", {}));
  let stopped: RecordObject = issueRead(state);
  if (fault === "newer-stopped-history") state.native_events.push(event(state, "workflow.task.closed", {}));
  writeJSON(stateFile, state);
  if (kind === "triage") await invokeHook(args, "before-refs", { issue: stopped });
  if (fault !== "receipt-without-authorization") stopped = await invokeHook(args, "before-refs", { issue: stopped });
  if (fault === "stop-during-cleanup") {
    const driver = process.ppid;
    assert(readFileSync(`/proc/${driver}/cmdline`).toString().split("\0").includes(dirname(dirname(runDir))));
    process.kill(driver, "SIGTERM");
  }
  state.state = "cleaned";
  state.census = clean;
  const result = { issue: state.issue, status: stopped.status, last_seq: stopped.last_seq, branches: [], pulls: [] };
  writeJSON(join(runDir, "cleanup.json"), result);
  if (lostReply) {
    const status = fault === "lost-cleanup-reply-close" ? "done" : "backlog";
    state.native_status = status;
    state.native_events.push({ seq: 5, issue_key: state.issue, type: status === "done" ? "issue.closed" : "comment.created", payload: { status } });
    return 74;
  }
  output(result);
  return 0;
}

function stoppedFixture(state: FixtureState, fault: string, args: string[], runDir: string): void {
  assert(state.state === "cleaned" && !args.includes("--session"));
  const snapshot = join(runDir, "snapshots", "stopped");
  mkdirSync(snapshot);
  const issueRecord = issueRead(state);
  const events = [...state.native_events];
  const saved = readObject(join(runDir, "snapshots", "later", "controller-receipts.json"));
  const issue = state.issue;
  let status = issueRecord.status;
  const append = (type: string, payload: RecordObject) => events.push({ seq: events.length + 1, issue_key: issue, type, payload });
  if (fault === "stop-duplicate") append("workflow.report.accepted", { run: "attempt-a", receipt: "receipt-after-later" });
  if (["late-reopen", "reopen-during-census"].includes(fault)) {
    for (const change of ["todo", "backlog"]) append("issue.updated", { status: change, changed: ["status"] });
  }
  if (["late-close", "conflicting-stopped-workflow"].includes(fault)) {
    append("issue.closed", { status: "done" });
    if (fault === "late-close") status = "done";
  }
  if (fault === "stopped-history-regressed") append("comment.created", {});
  if (fault === "stale-stopped-workflow") events.pop();
  if (fault === "conflicting-stop-authorization") events[events.length - 1] = { ...events[events.length - 1], type: "issue.closed", payload: { status: "done" } };
  const revision = events[events.length - 1].seq;
  assert(typeof revision === "number");
  Object.assign(issueRecord, { last_seq: revision, status });
  const { protocol, release, case: caseName, workflow } = saved;
  assert(object(workflow));
  Object.assign(workflow, { status, revision });
  records(workflow.tasks)[0].cancelled = fault !== "stop-open-slot";
  const receipt = { protocol, issue, release, case: caseName, workflow, phase: "stopped" };
  const files = { "issue.json": issueRecord, "events.json": events, "steps.json": { tasks: [] }, "controller-receipts.json": receipt };
  for (const [path, payload] of Object.entries(files)) writeJSON(join(snapshot, path), payload);
  writeJSON(join(snapshot, "index.json"), { issue, files: Object.keys(files), errors: {} });
}

function captureFixture(state: FixtureState, fault: string, args: string[], runDir: string): number {
  assert.equal(option(args, "--session"), "worker-session");
  const stage = option(args, "--label");
  assert.equal(state.state, PREVIOUS_STATE[stage]);
  state.state = stage;
  if (stage === "before" && fault === "stale-runner-lock") return 9;
  const receiptRuntime = runtime(state, stage, fault);
  const { launch, issue } = receiptRuntime;
  const filename = state.file;
  assert(filename);
  const thread = stage !== "before" && ["fresh-conversation", "loss-and-thread"].includes(fault) ? "thread-fresh" : "thread-native";
  const session = "worker-session";
  const finished = ["completed", "later"].includes(stage);
  const events = [...state.native_events];
  const accept = (seq: number, run: string, receipt: string) => events.push({ seq, issue_key: issue, type: "workflow.report.accepted", payload: { run, receipt } });
  const report = finished ? { id: "receipt-a", issue, run: "attempt-a", launch, session, status: "applied", verdict: "pass" } : null;
  if (report) {
    if (stage === "completed") accept(3, "attempt-a", "receipt-a");
    if (fault === "stale-completion") report.launch = 1;
    if (stage === "later" && fault === "duplicate-completion") accept(4, "attempt-a", "receipt-b");
  }
  const taskKey = fault === "native-slot-key" ? "default/recover" : "b-recover";
  const attempt = { id: "attempt-a", task: "recover", task_key: taskKey, current: true, report, decision: finished ? "pass" : "waiting",
    launches: Array.from({ length: launch }, (_, i) => ({ number: i + 1, session, retired: i + 1 < launch,
      placement: { workspace: "pod", place_key: runtime(state, i === 0 ? "before" : stage, fault).pod } })) };
  const attempts = [attempt];
  if (stage === "later" && ["duplicate-recreated-task", "unattributed-run"].includes(fault)) accept(4, "attempt-b", "receipt-b");
  if (stage === "later" && fault === "duplicate-recreated-task") {
    assert(report);
    attempts.push({ ...attempt, id: "attempt-b", task: "recreated-task", report: { ...report, id: "receipt-b", run: "attempt-b" } });
  }
  state.native_events = [...events];
  if (stage === "later" && fault === "event-gap") events.shift();
  const entries: { type: string; payload: RecordObject }[] = [{ type: "session_meta", payload: { id: thread } }];
  const row = (type: string, payload: RecordObject) => entries.push({ type, payload });
  const turnStart = (turn_id: string) => row("event_msg", { type: "task_started", turn_id });
  if (stage === "before" || fault !== "lost-history") {
    turnStart("turn-a");
    row("response_item", { id: "nudge", type: "message", role: "user", content: [{ type: "input_text", text: "A task waits for you." }] });
    const provenance = { internal_chat_message_metadata_passthrough: { turn_id: "turn-a" } };
    row("response_item", { type: "function_call", name: "exec_command", call_id: "get-task", arguments: json({ cmd: "dispatch start-task" }), ...provenance });
    if (stage === "before" || fault !== "lost-task-content") {
      const instructions = `### Task instructions\n\nProve the theorem in ${filename}\n`;
      const result = { type: "function_call_output", call_id: fault === "wrong-task-call" ? "unrelated" : "get-task",
        output: `Process exited with code 0\nOutput:\n${instructions}`, ...provenance };
      row("response_item", result);
      if (["deferred-task-read", "deferred-task-failed", "deferred-task-background"].includes(fault)) {
        const failed = fault === "deferred-task-failed";
        result.output = "Process running with session ID 67591\nOutput:\n";
        if (failed) result.output += `${instructions}\nProcess exited with code 0\n`;
        row("event_msg", { type: "item_completed", turn_id: "turn-a", item: { type: "CommandExecution", id: "get-task",
          status: failed ? "failed" : "completed", exit_code: failed ? 4 : 0, aggregated_output: instructions } });
        if (fault === "deferred-task-read") {
          row("response_item", { type: "function_call", name: "write_stdin", call_id: "task-poll", arguments: json({ session_id: 67591, chars: "", yield_time_ms: 1000 }), ...provenance });
          row("response_item", { type: "function_call_output", call_id: "task-poll", output: `Process exited with code 0\nOutput:\n${instructions}`, ...provenance });
        }
      }
    }
  }
  if (fault === "preexisting-resumed-turn") turnStart("turn-b");
  if (stage !== "before" && fault !== "preexisting-resumed-turn" && (fault !== "missing-turn" || stage !== "resumed")) turnStart(receiptRuntime.turn);
  if (finished) row("event_msg", { type: "task_complete", turn_id: receiptRuntime.turn,
    ...(stage === "completed" && fault === "native-error" ? { error: { message: "scripted provider failure" } } : {}) });
  const { pod, disk, generation } = receiptRuntime;
  const scope = { issue, pod, disk, generation, launch };
  function fileRecord(path: string, text: string | null): RecordObject {
    return { ...scope, path, bytes_b64: text ? Buffer.from(text).toString("base64") : null };
  }
  const file = fileRecord(filename, contents(stage, fault));
  const gate: RecordObject = { ...scope, id: "persistent-hold-4", state: "held", writes_since_checkpoint: 0, held_at: 10, read_at: stage === "before" ? 11 : 40 };
  const workflow: RecordObject = { issue, project: PROJECT, repository: REPO, attempts, tasks: [{ id: "recover", key: taskKey, cancelled: false }] };
  const runtimeRecord: RecordObject = receiptRuntime;
  const receipt: RecordObject = { protocol: "codex-recovery-v2", issue, release: RELEASE, case: state.case, phase: stage, runtime: runtimeRecord, workflow, file, gate };
  if (stage === "resumed") {
    const old = runtime(state, "before", fault);
    const caseName = state.case;
    const replacement = caseName === "replacement";
    const target = replacement ? old.pod : old[caseName];
    const action = replacement ? "native-round-7" : "targeted-action-7";
    let outcome = { agent: "agent-exit", launcher: "launcher-exit", container: "container-restart", replacement: "planned-round-replaced" }[state.case];
    if (fault === "wrong-cause") outcome = replacement ? "pod-evicted" : "container-restart";
    receipt.interruption = { id: action, outcome, target, old: { issue: old.issue, pod: old.pod, disk: old.disk, generation: old.generation, launch: old.launch }, new: scope,
      native: "observation-37", ...(replacement ? { operation: "pod-update-operation-9", external_disruption: fault === "concurrent-eviction" } : {}) };
    gate.writer_at = 30;
    if (fault === "late-gate") Object.assign(gate, { id: "new-hold-5", held_at: 35 });
    if (fault === "loss-and-thread") Object.assign(file, { bytes_b64: null, present: false });
    if (fault === "missing-bytes") file.bytes_b64 = null;
    if (fault === "missing-observation") delete runtimeRecord.disk;
    if (fault === "early-edit") gate.writes_since_checkpoint = 1;
    if (fault === "stale-launch") runtimeRecord.launch = 1;
    if (fault === "wrong-phase") receipt.phase = "before";
    if (fault === "wrong-issue") receipt.issue = "EXAMPLE-99";
  }
  if (state.case !== "replacement" && fault !== "missing-worktree") receipt.worktree_changes = fault === "early-commit" ? [] : [filename];
  if (state.case === "replacement") {
    const commit = "a".repeat(40);
    receipt.head = fault !== "wrong-head" || stage !== "resumed" ? commit : "b".repeat(40);
    receipt.worktree_changes = fault === "dirty-checkpoint" ? [filename] : [];
    const scratch = fileRecord(`${filename}.unpushed`, stage === "before" || fault === "scratch-survived" ? "unsaved work\n" : null);
    if (scratch.bytes_b64 === null) scratch.present = false;
    if (stage === "resumed" && fault === "scratch-contradictory") scratch.present = true;
    if (stage === "resumed" && fault === "scratch-unobserved") delete scratch.present;
    receipt.scratch = scratch;
    if (stage === "before" && fault !== "missing-origin")
      receipt.origin = { ...fileRecord(filename, contents(stage, fault)), repo: REPO, ref: `refs/heads/legion/${issue}.recover`, commit };
  }
  const snapshot = join(runDir, "snapshots", stage);
  mkdirSync(join(snapshot, "sessions"), { recursive: true });
  const files = { "issue.json": issueRead(state), "events.json": events, "steps.json": { tasks: [] }, "controller-receipts.json": receipt,
    "sessions/worker-session.json": { entries } };
  if (stage === "later" && fault === "capture-workflow-advance") {
    const revision = state.native_events.length + 1;
    state.native_events.push(event(state, "comment.created", {}));
    const status = { issue, project: PROJECT, repository: REPO, status: state.native_status, revision };
    Object.assign(workflow, status);
    writeJSON(join(runDir, "recovery-observations.jsonl"), { workflow: { ...status, phase: stage } }, undefined, true);
  }
  for (const [path, data] of Object.entries(files)) writeJSON(join(snapshot, path), data);
  const index = { issue, files: Object.keys(files), errors: {} };
  writeJSON(join(snapshot, "index.json"), index);
  const manifest = readObject(join(runDir, "manifest.json"));
  manifest.captured = true;
  writeJSON(join(runDir, "manifest.json"), manifest);
  output(index);
  return 0;
}

async function fixture(program: string, args: string[]): Promise<number> {
  if (program === "signal-child") {
    await Bun.sleep(30_000);
    return 0;
  }
  if (program === "lean" && basename(args[1]) === "Preflight.lean") {
    const proof = args[1];
    assert.deepEqual(args, ["-DwarningAsError=true", proof]);
    assert.equal(readFileSync(proof, "utf8"), "theorem codexRecovery (n : Nat) : 0 + n = n := by\n  exact Nat.zero_add n\n");
    const root = dirname(dirname(proof));
    if (existsSync(join(root, "expect-elan"))) {
      const home = process.env.HOME;
      assert(home === dirname(proof));
      return existsSync(join(process.env.ELAN_HOME ?? join(home, ".elan"), "toolchain-ready")) ? 0 : 1;
    }
    return existsSync(join(root, "lean-unavailable")) ? 1 : 0;
  }
  const root = program === "lean" ? dirname(dirname(dirname(args[1]))) : process.env.FIXTURE_ROOT;
  assert(root);
  const stateFile = join(root, "state.json");
  let state = readState(stateFile);
  const fault = program === "lean" ? state?.fault : process.env.FIXTURE_FAULT;
  assert(typeof fault === "string");
  if (program === "lean") {
    assert(state);
    const proof = args[1];
    assert.deepEqual(args, ["-DwarningAsError=true", proof]);
    assert(basename(proof) === state.file && readFileSync(proof, "utf8") === contents("completed", fault));
    state.lean = true;
    writeJSON(stateFile, state);
    return fault === "lean-failure" ? 1 : 0;
  }
  if (["controller", "transcript", "stop"].includes(program)) {
    assert(!Object.hasOwn(process.env, "STAGING_RUN_SCRATCH_TOKEN"));
    assert(program === "controller" && args[0] === "--preflight");
    assert.equal(option(args, "--release"), RELEASE);
    output({ protocol: fault === "adapter" ? "unavailable" : "codex-recovery-v2", release: RELEASE, case: option(args, "--case") });
    return 0;
  }
  if (program === "fault") {
    assert(!Object.hasOwn(process.env, "STAGING_RUN_SCRATCH_TOKEN"));
    if (args[0] === "preflight") {
      assert.deepEqual(args.slice(2), [RELEASE]);
      output({ protocol: "codex-recovery-v2", case: args[1], release: RELEASE });
      return 0;
    }
    assert(state);
    return faultFixture(state, fault, args, stateFile);
  }
  if (program === "dispatch") {
    assert(state);
    return dispatchFixture(root, state, fault, args);
  }
  assert(program === "bun" && basename(args.shift() ?? "") === "staging-run.ts");
  const command = args[0];
  const runDir = option(args, "--run-dir");
  const lock = join(runDir, ".lock");
  if (command !== "create") mkdirSync(lock);
  if (command === "create") {
    assert(!state || state.state === "cleaned");
    const caseLabel = option(args, "--case");
    const caseName = caseLabel.replace(/^codex-recovery-/, "").split("-", 1)[0];
    assert(caseName === "agent" || caseName === "launcher" || caseName === "container" || caseName === "replacement");
    const spec = readFileSync(option(args, "--spec-file"), "utf8");
    const serial = (state?.serial ?? 0) + 1;
    const issue = `EXAMPLE-${serial}`;
    const title = `[staging-run ${caseLabel} 00000000-0000-4000-8000-000000000001]`;
    const session = process.env.DISPATCH_SESSION_ID;
    const created = { seq: 1, issue_key: issue, type: "issue.created",
      payload: { title, project: PROJECT, repo: REPO, status: "triage" }, actor: { kind: "session", id: session, proven: true } };
    state = { case: caseName, issue, title, spec, fault, native_status: "triage", native_events: [created], state: "created", serial, run_dir: runDir };
    mkdirSync(runDir);
    const manifest = { issue, title, branches: [], pulls: [], captured: false, target: TARGET };
    await invokeHook(args, "before-create", { label: caseLabel, title, target: TARGET, session });
    if (fault === "lost-create") {
      writeJSON(stateFile, state);
      return 9;
    }
    writeJSON(join(runDir, "manifest.json"), manifest);
    output({ issue, case: caseLabel });
    writeJSON(stateFile, state);
    return fault === "partial-create" ? 9 : 0;
  }
  assert(state);
  let code = 0;
  if (command === "start") {
    assert.equal(state.state, "armed");
    state.state = "started";
    state.native_status = "in_progress";
    state.native_events.push(event(state, "issue.updated", { status: "in_progress", changed: ["status"] }));
    output({ key: state.issue, status: "todo" });
  } else if (command === "cleanup") code = await cleanupFixture(root, state, fault, args, runDir);
  else {
    assert.equal(command, "capture");
    if (option(args, "--label") === "stopped") stoppedFixture(state, fault, args, runDir);
    else code = captureFixture(state, fault, args, runDir);
  }
  writeJSON(stateFile, state);
  if (!(command === "capture" && fault === "stale-runner-lock" && code === 9)) rmdirSync(lock);
  return code;
}

if (import.meta.main) {
  process.umask(0o077);
  const [program, ...args] = process.argv.slice(2);
  process.exitCode = await fixture(program, args);
} else if (process.env.FIXTURE_FAULT === "proxy-unavailable") {
  Object.defineProperty(Server.prototype, "listen", { value() { throw Object.assign(new Error("fixture Unix sockets unavailable"), { code: "EADDRNOTAVAIL" }); } });
}
