import assert from "node:assert/strict";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { blocks, type Fields, fields, Journal, render, text, waitFor } from "./live-conversation-runtime";
import { type Call, label, person, stdinText } from "./live-requests-fixtures";
import type { HostSession, NativeRequest, Run } from "./live-requests-host";
import { type Change, type Control, relaySource } from "./no-native-ask-codex-control";
import { codexRuntime } from "./no-native-ask-codex-runtime";

const controller = "packages/envoy-client/src/dispatch-commands/codex-approvals.ts";

// Compile the actual launcher. The hold is inside the browser path immediately
// before submit(), so the terminal and the held request still race through it.
function launcher(run: Run): Control | undefined {
  const { scenario, control } = run.fixture.test;
  const changes: Change[] = [];
  const change = (find: string, replace: string) => changes.push({ source: controller, find, replace });
  if (scenario === "codex-attribution") {
    const order = JSON.stringify(join(run.evidence, "order.jsonl"));
    const release = JSON.stringify(join(run.folder, "release"));
    change('import { isDeepStrictEqual } from "node:util";', `import { isDeepStrictEqual } from "node:util";
import { appendFileSync as record, existsSync as released } from "node:fs";
let attempted;
function witness(key, id, decider) { record(${order}, JSON.stringify({key, id, decider}) + "\\n"); }`);
    change("browser(thread: string, decision: AgentStreamApprovalDecision) {", "async browser(thread: string, decision: AgentStreamApprovalDecision) {");
    changes.push({ source: relaySource, find: 'approvals.browser(id, decision) !== "submitted"', replace: 'await approvals.browser(id, decision) !== "submitted"' });
    change('const action = decision.decision === "approve" ? "accept" : "decline";', `witness("held", request.rpcId, decision.actor);
        attempted = decision.actor;
        while (!released(${release})) await Bun.sleep(5);
        const action = decision.decision === "approve" ? "accept" : "decline";`);
    change("if (request.submitted !== undefined || request.resolved) return false;", `witness("submit", request.rpcId, decider);
    if (request.submitted !== undefined || request.resolved) return false;`);
    if (control === "codex-credit-last-attempt") {
      change("request.decider = decider;", "request.decider = attempted ?? decider;");
    }
  }
  if (scenario === "codex-unrecorded") change("request.decider = decider;", "");
  if (control === "family-skipped") change('const result = request.family === "mcp"', "const result = false");
  if (control === "stdin-reused") {
    change("const turns = new Map<string, Turn>();", "const turns = new Map<string, Turn>(); let grant;");
    change("request.decider = decider;", `request.decider = decider;
    if (request.family === "command" && request.submitted === "approved") grant = { result: packet.result, decider };`);
    change("publish(thread, request.approval);", `publish(thread, request.approval);
      if (request.family === "writeStdin" && grant) submit(request, {id: request.rpcId, result: grant.result}, grant.decider);`);
  }
  return changes.length ? { target: "launcher", changes } : undefined;
}

export async function startCodex(run: Run): Promise<HostSession> {
  const { fixture, rig, model } = run;
  const { scenario, control } = fixture.test;
  const variant = launcher(run);
  const runtime = await codexRuntime(rig, label(fixture.test), {
    model: "gpt-5.5", ...(variant && { control: variant }),
  });
  try {
    const config = join(runtime.home, "config.toml");
    const original = await readFile(config, "utf8");
    const ask = scenario !== "no-prompt";
    // read-only forces apply_patch to ask even for a file in the checkout.
    // exec_command requests escalation explicitly; the MCP tool asks independently.
    const toml = original
      .replace('approval_policy = "never"', `approval_policy = "${ask ? "on-request" : "never"}"`)
      .replace('sandbox_mode = "danger-full-access"', `sandbox_mode = "${ask ? "read-only" : "danger-full-access"}"`)
      .replace(/^base_url = .+$/mu, `base_url = "${model.url}/v1"`);
    assert(toml.includes(`base_url = "${model.url}/v1"`));
    if (ask) assert(toml.includes('approval_policy = "on-request"') && toml.includes('sandbox_mode = "read-only"'));
    await writeFile(config, `${toml}
[mcp_servers.files]
command = ${JSON.stringify(fixture.mcp.command)}
args = ${JSON.stringify(fixture.mcp.args)}
tools = { save = { approval_mode = "${ask ? "prompt" : "approve"}" } }
`);
    const pane = await runtime.pane("served", [runtime.dispatch, "codex"]);
    await runtime.thread("thread/start");
    await runtime.trust();
    const previous = runtime.wire.terminal.length;
    await pane.send("/new");
    const session = await runtime.thread("thread/start", previous);
    const requests = new Map<string, Fields>();
    const backend = () => runtime.wire.backend.filter(({ direction, packet }) =>
      direction === "server" && fields(packet.params).threadId === session).map(({ packet }) => packet);
    function native(call: Call): NativeRequest | undefined {
      const events = backend();
      const commandId = fixture.calls[0]?.id;
      const id = call.family === "stdin" ? commandId : call.id;
      assert(id);
      const item = events.find((packet) => packet.method === "item/started" && fields(fields(packet.params).item).id === id);
      const started = fields(fields(item?.params).item);
      const request = events.find((packet) => {
        const params = fields(packet.params);
        if (call.family === "mcp") return packet.method === "mcpServer/elicitation/request" && params.serverName === "files" &&
          fields(params._meta).codex_approval_kind === "mcp_tool_call" && fields(params._meta).tool_name === "save";
        if (params.itemId !== id) return false;
        if (call.family === "file") return packet.method === "item/fileChange/requestApproval";
        return packet.method === "item/commandExecution/requestApproval" && params.kind === (call.family === "stdin" ? "writeStdin" : "command");
      });
      if (!request) return;
      const params = fields(request.params);
      assert(request.id !== undefined && text(params.turnId));
      let input: unknown = params;
      if (call.family === "file" || call.family === "mcp") {
        assert.equal(fields(item?.params).turnId, params.turnId);
        assert.equal(started.status, "inProgress");
        if (call.family === "file") {
          assert.equal(started.type, "fileChange");
          const changes = blocks(started.changes);
          assert.equal(changes.length, 1);
          assert.equal(changes[0]?.path, call.marker);
          assert(text(changes[0]?.diff).includes(call.contents.trim()));
          input = { changes };
        } else {
          assert.equal(started.type, "mcpToolCall");
          assert.equal(started.server, "files");
          assert.equal(started.tool, "save");
          input = fields(params._meta).tool_params;
          assert.deepEqual(started.arguments, input);
          assert.deepEqual(input, call.input);
        }
      } else if (call.family === "stdin") {
        assert.equal(params.approvalId, call.id);
        assert(text(params.command).includes(stdinText));
        assert(text(params.command).includes(String(fields(call.input).session_id)));
      } else assert(text(params.command).includes(call.marker));
      requests.set(call.id, request);
      return { id: String(request.id), toolCallId: id, tool: call.name, input, turnId: text(params.turnId) };
    }
    return {
      session,
      send: pane.send,
      async pending(call) { return native(call); },
      async terminal(call) {
        const request = requests.get(call.id);
        assert(request);
        const screen = await waitFor("terminal's native Codex approval", async () => {
          const rows = pane.screen();
          return /Yes, proceed|Yes, allow/iu.test(rows) && rows.includes("effect") ? rows : undefined;
        });
        run.record({ terminalPrompt: screen });
        pane.key("Enter");
        await waitFor("one terminal submission through the relay", async () =>
          runtime.wire.terminal.find((row) => row.direction === "client" && row.packet.id === request.id && fields(row.packet.result).decision === "accept"));
      },
      async verdict(call) {
        const packets = backend();
        const request = requests.get(call.id);
        if (!request) {
          if (scenario === "no-prompt" && packets.some((row) => {
            const item = fields(fields(row.params).item);
            return row.method === "item/completed" && item.id === call.id && item.status === "completed" && item.exitCode === 0;
          })) return "executed";
          return;
        }
        const params = fields(request.params);
        if (scenario === "stop-first" && packets.some((row) => {
          const turn = fields(fields(row.params).turn);
          return row.method === "turn/completed" && turn.id === params.turnId && turn.status === "interrupted";
        })) return "cancelled";
        const responses = runtime.wire.backend.filter(({ packet, direction }) => direction === "client" &&
          packet.method === undefined && packet.id === request.id && packet.result !== undefined);
        assert(responses.length <= 1, "Multiple writes reached Codex for one request");
        if (!responses[0]) return;
        const result = fields(responses[0].packet.result);
        if (control === "family-skipped") assert.deepEqual(result, { decision: "accept" });
        const resolved = packets.some((row) => row.method === "serverRequest/resolved" && fields(row.params).requestId === request.id);
        if (!resolved) return;
        const items = packets.filter((row) => row.method === "item/completed" && fields(row.params).turnId === params.turnId)
          .map((row) => fields(fields(row.params).item)).filter((item) => item.id === call.id);
        assert(items.length <= 1, "Duplicate native completion");
        const item = items[0];
        if (call.family === "stdin") {
          const input = packets.filter((row) => row.method === "item/commandExecution/terminalInteraction" &&
            fields(row.params).itemId === params.itemId && text(fields(row.params).stdin) !== "");
          if (input.length) {
            assert.deepEqual(input.map((row) => fields(row.params).stdin), [`${stdinText}\n`]);
            return "approved";
          }
          if (render(model.results.get(call.id)?.output).includes("write_stdin rejected: rejected by user")) return "denied";
          return;
        }
        const stdin = fixture.calls[1];
        if (scenario === "codex-stdin" && stdin && model.results.has(call.id) && native(stdin)) return "approved";
        if (!item) return;
        if (item.status === "declined" || fields(item.error).message === "user rejected MCP tool call") return "denied";
        if (control === "family-skipped" && item.status === "failed") {
          assert(item.error, "No native error after the wrong-family reply");
          run.record({ rejectedCommandReply: item.error });
          return;
        }
        if (item.status === "completed" && (call.family !== "command" || item.exitCode === 0)) return "approved";
        throw new Error(`Unexpected native tool completion: ${render(item)}`);
      },
      async close() {
        try {
          if (control === "family-skipped") {
            const id = requests.get(fixture.calls[0]?.id ?? "")?.id;
            assert(id !== undefined);
            const responses = runtime.wire.backend.filter(({ direction, packet }) =>
              direction === "client" && packet.method === undefined && packet.id === id);
            assert.equal(responses.length, 1);
            assert.deepEqual(responses[0]?.packet.result, { decision: "accept" });
          }
          if (scenario === "codex-attribution") {
            const order = await new Journal(join(run.evidence, "order.jsonl")).read();
            assert.deepEqual(order.map((row) => [row.key, fields(row.decider).kind]), [["held", "person"], ["submit", "terminal"], ["submit", "person"]]);
            assert.equal(fields(order[2]?.decider).name, person);
            const id = order[0]?.id;
            assert(id !== undefined && order.every((row) => row.id === id));
            const writes = runtime.wire.backend.filter(({ direction, packet }) => direction === "client" && packet.method === undefined && packet.id === id);
            assert.equal(writes.length, 1);
            assert.equal(fields(writes[0]?.packet.result).decision, "accept");
            assert.equal(new Set(runtime.wire.backend.map((row) => row.connection)).size, 1);
            run.record({ order, writes });
          }
          for (const { direction, packet } of runtime.wire.backend) {
            if (packet.result !== undefined && packet.method === undefined && direction === "server") continue;
            if (fields(packet.params).threadId === session || (direction === "client" && packet.result)) {
              run.record({ direction, packet });
            }
          }
        } finally { await runtime.close(); }
      },
    };
  } catch (error) {
    await runtime.close();
    throw error;
  }
}
