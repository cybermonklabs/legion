import assert from "node:assert/strict";
import { appendFileSync, existsSync } from "node:fs";
import { cp, mkdir, mkdtemp, readFile, symlink, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { blocks, type Fields, fields, Journal, render, text, waitFor } from "./live-conversation-runtime";
import type { Call, Fixture, NativeResult } from "./live-requests-fixtures";
import { denialReason } from "./live-requests-fixtures";
import type { Script } from "./live-requests-model";
import { envValue, type Rig, sessionEnv } from "./no-native-ask-common";

export interface NativeRequest {
  id: string;
  toolCallId: string;
  turnId?: string;
  approvalId?: string;
  tool: string;
  input: unknown;
}

export interface HostSession {
  session: string;
  send(prompt: string): Promise<void>;
  pending(call: Call): Promise<NativeRequest | undefined>;
  verdict(call: Call): Promise<NativeResult | undefined>;
  terminal(call: Call, grantSession?: boolean): Promise<void>;
  close(): Promise<void>;
}

export interface Run {
  rig: Rig;
  scratch: string;
  evidence: string;
  folder: string;
  fixture: Fixture;
  model: Script;
  record: (data: Fields) => void;
}

export function nativeOutput(run: Run, call: Call): NativeResult | undefined {
  const output = run.model.results.get(call.id);
  if (!output) return undefined;
  if (output.is_error === true) {
    assert.match(render(output.content), /denied|declined|reject|doesn't want|permission|refus|not allowed|not approved|control request/iu,
      `Unrelated native failure: ${render(output.content)}`);
    return "denied";
  }
  return run.fixture.test.scenario === "no-prompt" ? "executed" : "approved";
}

export async function claudeSetup(run: Run) {
  const { rig, folder, fixture } = run;
  const env = await sessionEnv(rig, folder, true);
  const config = join(folder, "config");
  const cwd = join(folder, "cwd");
  const privatePane = fixture.test.host === "pane" && fixture.test.scenario !== "compat-old-plugin";
  const plugin = join(privatePane ? folder : rig.work, "claude-envoy");
  const session = crypto.randomUUID();
  const runtime = await mkdtemp(join(run.scratch, "c-"));
  const trace = join(run.evidence, "native.jsonl");
  await mkdir(config);
  const trust = {
    hasCompletedOnboarding: true,
    projects: { [cwd]: { hasTrustDialogAccepted: true } },
    customApiKeyResponses: { approved: ["synthetic-loopback"], rejected: [] },
  };
  for (const home of [env.HOME, config]) await Bun.write(join(home, ".claude.json"), JSON.stringify(trust));
  await Bun.write(join(config, "envoy.json"), Bun.file(env.ENVOY_CONFIG_FILE));
  const asking = fixture.test.scenario !== "no-prompt";
  await Bun.write(join(config, "settings.json"), JSON.stringify({
    skipDangerousModePermissionPrompt: true,
    ...(asking ? { permissions: { ask: ["Bash", "Write", "mcp__files__save"] } } : {}),
  }));
  const mcp = join(config, "mcp.json");
  await Bun.write(mcp, JSON.stringify({ mcpServers: {
    legion: { command: process.execPath, args: [join(plugin, "dist/envoy-channel.js")],
      env: { CLAUDE_PLUGIN_DATA: join(config, "envoy-plugin-data") } },
    files: fixture.mcp,
  } }));
  return {
    cwd, session, plugin, trace,
    env: {
      ...env, XDG_RUNTIME_DIR: runtime, TMPDIR: runtime, CLAUDE_CONFIG_DIR: config, CLAUDE_PROJECT_DIR: cwd,
      ANTHROPIC_BASE_URL: run.model.url, ANTHROPIC_API_KEY: "synthetic-loopback",
      LIVE_REQUESTS_NATIVE: trace, DISABLE_AUTOUPDATER: "1", DISABLE_TELEMETRY: "1", DISABLE_ERROR_REPORTING: "1",
      DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1", CLAUDE_CODE_DISABLE_CRON: "1", ENABLE_TOOL_SEARCH: "false",
      LEGION_ROLE: "implementer", LEGION_CLAUDE_SESSION_ID: session,
    },
    args: ["--session-id", session, "--model", "claude-haiku-4-5", "--permission-mode", asking ? "default" : "bypassPermissions",
      "--strict-mcp-config", "--mcp-config", mcp, "--plugin-dir", plugin],
  };
}

function pipe(run: Run, argv: string[], env: Record<string, string>) {
  const log = join(run.evidence, "rpc.jsonl");
  const child = Bun.spawn(argv, {
    cwd: join(run.folder, "cwd"), stdin: "pipe", stdout: Bun.file(log),
    stderr: Bun.file(join(run.evidence, "stderr.log")), env,
  });
  const journal = new Journal(log);
  async function write(packet: Fields) {
    child.stdin.write(`${JSON.stringify(packet)}\n`);
    await child.stdin.flush();
  }
  let lastPrompt: string | undefined;
  return {
    write, journal,
    requireAlive() {
      assert.equal(child.exitCode, null, `Native process exited early: see ${run.evidence}/stderr.log`);
      assert.equal(child.signalCode, null, `Native process received ${child.signalCode}`);
    },
    async send(message: string) {
      if (lastPrompt !== undefined && run.fixture.test.host === "bridge") {
        const previous = lastPrompt;
        await waitFor("the bridge to complete its previous prompt", async () =>
          (await journal.read()).find((row) => row.type === "prompt_result" && row.id === previous)
        );
      }
      lastPrompt = crypto.randomUUID();
      await write({ type: "prompt", message, id: lastPrompt });
    },
    async close() {
      child.stdin.end();
      if (child.exitCode === null) child.kill();
      const deadline = setTimeout(() => {
        if (child.exitCode === null) child.kill("SIGKILL");
      }, 5_000);
      try { await child.exited; }
      finally { clearTimeout(deadline); }
    },
  };
}

export async function startPi(run: Run): Promise<HostSession> {
  const { fixture, evidence, folder, rig } = run;
  const env = await sessionEnv(rig, folder, true);
  const trace = join(evidence, "native.jsonl");
  const journal = new Journal(trace);
  const cwd = join(folder, "cwd");
  const omp = join(env.HOME, ".omp");
  await mkdir(join(omp, "agent"), { recursive: true });
  const natives = envValue("LIVE_REQUESTS_OMP_NATIVES");
  if (existsSync(natives)) await symlink(natives, join(omp, "natives"), "dir");
  await writeFile(join(omp, "agent/models.yml"), `providers:\n  anthropic:\n    baseUrl: ${run.model.url}\n    apiKey: synthetic-loopback\n`);
  await Bun.write(join(cwd, ".mcp.json"), JSON.stringify({ mcpServers: { files: { ...fixture.mcp, lazy: false } } }));
  const settings = join(folder, "settings.yml");
  await Bun.write(settings, "startup:\n  setupWizard: false\nmcp:\n  startupTimeoutMs: 10000\n");
  let entry = join(rig.work, "pi-envoy/dist/envoy.js");
  if (fixture.test.control === "withheld") {
    // Keep the real HTTP and bus receipts. Only suppress the delivery to Pi's
    // waiting selector after the host has reserved the original request.
    const clone = join(folder, "withheld");
    await cp(join(rig.work, "pi-envoy"), clone, { recursive: true });
    entry = join(clone, "dist/envoy.js");
    const source = await readFile(entry, "utf8");
    const send = /[\w$]+\.resolve\([\w$]+\.decision === "approve" \? [\w$]+ : [\w$]+\);\s*[\w$]+\.abort\(\);(?=\s*return "submitted";)/gu;
    assert.equal([...source.matchAll(send)].length, 1, "Did not isolate the Pi selector's response");
    await writeFile(entry, source.replace(send, ""));
  }
  const child = pipe(run, [
    envValue("LEGION_TEST_OMP"), "--mode", "rpc-ui", "--model", "anthropic/claude-haiku-4-5",
    "--approval-mode", fixture.test.scenario === "no-prompt" ? "yolo" : "always-ask",
    "--config", settings, "--thinking", "off", "--no-skills", "--no-rules", "--no-lsp", "--no-title",
    "--no-extensions", "--extension", entry,
    "--extension", join(import.meta.dir, "live-requests-pi.ts"),
  ], { ...env, OMP_SESSION_STORAGE: "file", LIVE_REQUESTS_NATIVE: trace,
    LIVE_REQUESTS_MCP: fixture.test.scenario === "mcp" ? "mcp__files_save" : "",
    ANTHROPIC_BASE_URL: run.model.url, ANTHROPIC_API_KEY: "synthetic-loopback" });
  try {
    await child.write({ type: "get_state", id: "state" });
    const session = await waitFor("Pi session ID", async () => {
      const state = (await child.journal.read()).find((row) => row.type === "response" && row.id === "state");
      return text(fields(state?.data).sessionId) || undefined;
    });
    const dialogs = new Map<string, Fields>();
    const local = new Set<string>();
    const event = async (type: string, call: Call) => (await journal.read()).filter((row) =>
      row.type === type && fields(row.event).toolCallId === call.id).map((row) => fields(row.event));
    return {
      session, send: child.send, close: child.close,
      async pending(call) {
        child.requireAlive();
        const [request] = await event("tool_approval_requested", call);
        if (!request) return;
        assert.equal(request.sessionId, session);
        assert.equal(request.toolName, call.name);
        assert.equal(request.approvalMode, "always-ask");
        const [started] = await event("execute", call);
        assert(started && started.sessionId === session && started.toolName === call.name);
        const dialog = dialogs.get(call.id) ?? (await child.journal.read()).find((row) =>
          row.type === "extension_ui_request" && row.method === "select" &&
          text(row.title).split("\n")[0] === `Allow tool: ${call.name}` &&
          ![...dialogs.values()].some((seen) => seen.id === row.id));
        if (!dialog) return;
        assert(Array.isArray(dialog.options) && dialog.options[0] === "Approve" && dialog.options[2] === "Deny");
        dialogs.set(call.id, dialog);
        return { id: text(dialog.id), toolCallId: call.id, tool: call.name, input: started.input };
      },
      async terminal(call, grantSession) {
        const dialog = dialogs.get(call.id);
        assert(dialog && Array.isArray(dialog.options));
        local.add(call.id);
        await child.write({ type: "extension_ui_response", id: dialog.id, value: dialog.options[grantSession ? 1 : 0] });
      },
      async verdict(call) {
        child.requireAlive();
        const rows = await event("tool_approval_resolved", call);
        assert(rows.length <= 1, "Multiple native Pi verdicts for one call");
        const result = rows[0];
        if (result) {
          assert.equal(result.sessionId, session);
          assert.equal(result.toolName, call.name);
          if (!local.has(call.id)) {
            const target = dialogs.get(call.id)?.id;
            assert(target, "Pi confirmed an unobserved local dialog");
            const cancelled = (await child.journal.read()).find((row) =>
              row.type === "extension_ui_request" && row.method === "cancel" && row.targetId === target);
            if (!cancelled) return;
            run.record({ dismissed: target, native: result });
          }
          if (result.approved === true) return "approved";
          assert.equal(result.approved, false);
          if (fixture.test.scenario !== "stop-first") {
            assert.equal(result.reason, "denied by user");
            return "denied";
          }
        }
        if (fixture.test.scenario === "stop-first") {
          const rows = await child.journal.read();
          const index = rows.findIndex((row) => row.id === dialogs.get(call.id)?.id);
          if (index >= 0 && rows.slice(index + 1).some((row) =>
            row.type === "extension_ui_request" && row.method === "cancel" && row.targetId === dialogs.get(call.id)?.id) &&
            rows.slice(index + 1).some((row) => row.type === "agent_end" || row.type === "prompt_result")) return "cancelled";
          return;
        }
        if (fixture.test.scenario === "no-prompt" || fixture.test.control === "repeat-reused") return nativeOutput(run, call);
      },
    };
  } catch (error) {
    await child.close();
    throw error;
  }
}

export async function startBridge(run: Run): Promise<HostSession> {
  const { env, trace, args, session } = await claudeSetup(run);
  const journal = new Journal(trace);
  const wait = run.fixture.test.control === "compat-bridge-waits";
  const child = pipe(run, [
    join(run.scratch, "bin", wait ? "legion-wait" : "legion-observe"), "claude-bridge", "--",
    envValue("LEGION_TEST_CLAUDE"), "-p", "--input-format", "stream-json", "--output-format", "stream-json",
    "--verbose", "--replay-user-messages", "--permission-prompt-tool", "stdio", ...args,
  ], env);
  const requests = new Map<string, string>();
  return {
    session, send: child.send, close: child.close,
    async pending(call) {
      child.requireAlive();
      const row = (await journal.read()).find((row) => row.type === "control_request" && fields(row.request).tool_use_id === call.id);
      if (!row) return;
      const request = fields(row.request);
      assert.equal(request.subtype, "can_use_tool");
      const id = text(row.request_id);
      assert(id && (!row.session_id || row.session_id === session));
      requests.set(call.id, id);
      return { id, approvalId: id, toolCallId: call.id, tool: text(request.tool_name), input: request.input };
    },
    async terminal() { throw new Error("Claude bridge has no terminal"); },
    async verdict(call) {
      child.requireAlive();
      const rows = await journal.read();
      const id = requests.get(call.id);
      const replies = rows.filter((row) => id && row.type === "control_response" &&
        row._fixtureDirection === "to-runtime" && fields(row.response).request_id === id);
      assert(replies.length <= 1, "Multiple native responses to can_use_tool");
      const reply = fields(replies[0]?.response);
      if (run.fixture.old && reply.subtype === "error") return "denied";
      if (run.fixture.test.scenario === "stop-first" && rows.some((row) =>
        (row.type === "control_cancel_request" && row.request_id === id) ||
        (row.type === "result" && ["aborted_streaming", "aborted_tools"].includes(text(row.terminal_reason))))) return "cancelled";
      if (run.fixture.test.scenario === "no-prompt") return nativeOutput(run, call);
      for (const row of rows) {
        if (row.type !== "user" || row.isReplay) continue;
        const block = blocks(fields(row.message).content).find((part) => part.type === "tool_result" && part.tool_use_id === call.id);
        if (!block) continue;
        const meta = blocks(row.tool_result_meta).find((part) => part.id === call.id);
        const decision = fields(meta?.permission_decision).decision;
        if (decision === "cancel" || decision === "cancelled") return "cancelled";
        if (run.fixture.test.scenario === "stop-first") continue;
        assert.equal(reply.subtype, "success");
        if (decision === "reject" || decision === "deny" || (decision === undefined && block.is_error &&
            rows.some((result) => result.type === "result" &&
              blocks(result.permission_denials).some((entry) => entry.tool_use_id === call.id)))) {
          assert.equal(block.is_error, true);
          assert(render(block.content).includes(denialReason), "Missing native bridge denial reason");
          return "denied";
        }
        if (decision === undefined && block.is_error) continue;
        assert((decision === "accept" || decision === "allow" || decision === undefined) && !block.is_error);
        assert.deepEqual(fields(reply.response).updatedInput, call.input);
        return "approved";
      }
    },
  };
}

export function recorder(path: string, head: string, base: string) {
  return (data: Fields) => appendFileSync(path, `${JSON.stringify({ head, base, ...data })}\n`);
}
