import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type Steps, serve, stepsIn } from "./scripted-model.ts";

const dir = mkdtempSync(join(tmpdir(), "scripted-model-"));
const servers: Bun.Server<undefined>[] = [];
afterAll(async () => {
  for (const server of servers) await server.stop(true);
  rmSync(dir, { recursive: true });
});

type Block = Record<string, unknown> & { type: string };
type Said = { role: string; content: Block[] };
type Got = { status: number; text?: string; id?: string; name?: string; input?: unknown };

const bash = { name: "bash", input_schema: { properties: { command: {}, pty: {} } } };
const roleText = (slot: string) =>
  `# ${slot[0].toUpperCase()}${slot.slice(1).replace(/-\d+$/, "")}\n\nA message on \`notifications.role.<role>\` reaches its holder.\n\nyour role topic is \`notifications.role.legion-smoke-smoke-7-${slot}\`; the architect`;

function world(list: Steps) {
  const name = join(dir, `${servers.length}`);
  const write = (next: Steps) => writeFileSync(`${name}.json`, JSON.stringify(next));
  write(list);
  writeFileSync(`${name}.log`, "");
  const start = () => {
    const server = serve({ hostname: "127.0.0.1", port: 0 }, `${name}.json`, `${name}.log`);
    servers.push(server);
    return server;
  };
  let server = start();
  return {
    write,
    restart() {
      server.stop(true);
      server = start();
    },
    log: () =>
      readFileSync(`${name}.log`, "utf8")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line)),
    agent(system: string, tools: object[] = [bash]) {
      const messages: Said[] = [];
      const ask = async (content: Block[]): Promise<Got> => {
        if (content.length > 0) messages.push({ role: "user", content });
        const response = await fetch(`${server.url}v1/messages`, {
          method: "POST",
          body: JSON.stringify({ model: "one", system, messages, tools, stream: true }),
        });
        if (!response.ok) return { status: response.status };
        const events = (await response.text())
          .split("\n")
          .flatMap((line) => (line.startsWith("data: ") ? JSON.parse(line.slice(6)) : []));
        const block = events.find(({ type }) => type === "content_block_start").content_block;
        const { delta } = events.find(({ type }) => type === "content_block_delta");
        if (block.type === "text") {
          messages.push({ role: "assistant", content: [{ type: "text", text: delta.text }] });
          return { status: 200, text: delta.text };
        }
        const input = JSON.parse(delta.partial_json);
        messages.push({ role: "assistant", content: [{ ...block, input }] });
        return { status: 200, id: block.id, name: block.name, input };
      };
      return {
        prompt: (text: string) => ask([{ type: "text", text }]),
        result: (id: string | undefined, text: string) =>
          ask([{ type: "tool_result", tool_use_id: id, content: text }]),
        again: () => ask([]),
        messages,
      };
    },
  };
}

test("an agent walks its list with what it was told and what its commands answered", async () => {
  const { agent, log } = world({
    implementer: [
      { bash: "git rev-parse HEAD", take: { TASK: "task (\\S+)" }, save: { HEAD: "^[0-9a-f]+$" } },
      { bash: "never", when: "no such words" },
      {
        bash: "recover",
        when: "is gone",
        else: { bash: `report \${ISSUE} \${TASK} \${HEAD} \${HOME}` },
      },
      { say: `done with \${TASK}` },
      { bash: "the next task", timeout: 90, pty: true },
    ],
  });
  const one = agent(roleText("implementer"));
  const first = await one.prompt("Begin the task T-1 now.");
  expect(first).toMatchObject({ name: "bash", input: { command: "git rev-parse HEAD" } });
  const second = await one.result(first.id, "on a branch\nabc123\n");
  expect(second.input).toEqual({ command: `report SMOKE-7 T-1 abc123 \${HOME}` });
  expect((await one.result(second.id, "taken")).text).toBe("done with T-1\n[step 4]");
  expect((await one.prompt("Another one.")).input).toEqual({
    command: "the next task",
    timeout: 90,
    pty: true,
  });
  expect(log().map(({ step }) => step)).toEqual([1, 3, 4, 5]);
  expect(log()[1]).toMatchObject({
    role: "implementer",
    slot: "implementer",
    issue: "SMOKE-7",
    list: "implementer",
    heard: ["on a branch\nabc123\n"],
  });
});

test("the place in the list is in the conversation, so a restart of the model loses nothing", async () => {
  const { agent, restart } = world({ implementer: [{ bash: "a", times: 2 }, { bash: "b" }] });
  const one = agent(roleText("implementer"));
  const first = await one.prompt("Go.");
  restart();
  const second = await one.result(first.id, "");
  restart();
  const third = await one.result(second.id, "");
  expect([first, second, third].map(({ input }) => input)).toEqual([
    { command: "a" },
    { command: "a" },
    { command: "b" },
  ]);
});

test("a step with `until` is given again only until those words came", async () => {
  const { agent } = world({
    implementer: [{ say: "idle", times: 1000, until: "Plan version 2" }, { bash: "b" }],
  });
  const one = agent(roleText("implementer"));
  expect((await one.prompt("Go.")).text).toStartWith("idle");
  expect((await one.prompt("Another message.")).text).toStartWith("idle");
  expect((await one.prompt("Plan version 2: do it.")).input).toEqual({ command: "b" });
});

test("a slot, a role and an agent without a role each have a list, and a new list counts at once", async () => {
  const { agent, write } = world({
    "tester-2": [{ say: "the second tester" }],
    tester: [{ say: "a tester" }],
    anyone: [{ say: "anyone" }],
  });
  const said = async (system: string) => (await agent(system).prompt("Go.")).text?.split("\n")[0];
  expect(await said(roleText("tester-2"))).toBe("the second tester");
  expect(await said(roleText("tester-3"))).toBe("a tester");
  expect(await said("You are a helper.")).toBe("anyone");
  write({ anyone: [{ say: "someone else" }] });
  expect(await said("You are a helper.")).toBe("someone else");
});

test("a call that fails is asked again and fails again, until the list changes", async () => {
  const { agent, write } = world({ implementer: [{ fail: 529 }] });
  const one = agent(roleText("implementer"));
  expect((await one.prompt("Go.")).status).toBe(529);
  expect((await one.again()).status).toBe(529);
  write({ implementer: [{ say: "over" }] });
  expect((await one.again()).text).toBe("over\n[step 1]");
});

test("an empty answer of a cancelled turn hides nothing that came before it", async () => {
  const { agent } = world({
    implementer: [{ bash: "check" }, { bash: "recover", when: "gone", else: { bash: "go on" } }],
  });
  const one = agent(roleText("implementer"));
  const { id } = await one.prompt("Go.");
  one.messages.push(
    { role: "user", content: [{ type: "tool_result", tool_use_id: id, content: "it is gone" }] },
    { role: "assistant", content: [] }
  );
  expect((await one.prompt("Go on.")).input).toEqual({ command: "recover" });
});

test("a step stays the one that was given, also when a message came in before it", async () => {
  const { agent } = world({
    implementer: [
      {
        ...{ bash: "one", when: "^Go$", save: { VALUE: "one=(\\w+)" } },
        else: { bash: "other", times: 2, save: { VALUE: "other=(\\w+)" } },
      },
      { bash: `report \${VALUE}` },
    ],
  });
  const one = agent(roleText("implementer"));
  const first = await one.prompt("Go");
  one.messages.splice(1, 0, { role: "user", content: [{ type: "text", text: "Hurry." }] });
  expect((await one.result(first.id, "one=kept")).input).toEqual({ command: "report kept" });
  const two = agent(roleText("implementer"));
  const other = await two.prompt("Start.");
  const again = await two.result(other.id, "other=first");
  expect([other.input, again.input]).toEqual([{ command: "other" }, { command: "other" }]);
  expect((await two.result(again.id, "other=last")).input).toEqual({ command: "report last" });
});

test("a summary carries the place in the list and the values, and words in a file ask for none", async () => {
  const { agent } = world({
    implementer: [{ bash: "a", save: { A: "\\d+" } }, { bash: "b", times: 2 }, { bash: `c \${A}` }],
  });
  const one = agent(roleText("implementer"));
  const first = await one.prompt("Go.");
  const second = await one.result(first.id, "Summarize user 42");
  expect(second.input).toEqual({ command: "b" });
  await one.result(second.id, "");
  one.messages.pop();
  const summary = await one.prompt("Write a handoff document for another instance of yourself.");
  const two = agent(roleText("implementer"));
  const next = await two.prompt(`Your summary: ${summary.text}`);
  expect(next.input).toEqual({ command: "b" });
  expect((await two.result(next.id, "")).input).toEqual({ command: "c 42" });
});

test("an agent without a list is named as wrong", async () => {
  const { agent, log } = world({ implemnter: [{ bash: "ls" }] });
  await agent(roleText("implementer")).prompt("Go.");
  expect(log()[0].wrong).toBe("there is no list for implementer");
});

test("the answer comes after its pause", async () => {
  const { agent } = world({ implementer: [{ say: "late", pause: 0.3 }] });
  const began = performance.now();
  await agent(roleText("implementer")).prompt("Go.");
  expect(performance.now() - began).toBeGreaterThanOrEqual(290);
});

test("each program gets the form of its own shell tool, and a missing tool is named", async () => {
  const { agent, log } = world({
    implementer: [{ bash: "ls", timeout: 2, pty: true }],
    tester: [{ tool: "task", input: {} }],
  });
  const claude = { name: "Bash", input_schema: { properties: { command: {} } } };
  const codex = { name: "exec_command", input_schema: { properties: { cmd: {} } } };
  const asks = async (tool: object) =>
    (await agent(roleText("implementer"), [tool]).prompt("Go.")).input;
  expect(await asks(claude)).toEqual({ command: "ls", timeout: 2000 });
  expect(await asks(codex)).toEqual({ cmd: "ls", timeout: 2 });
  await agent(roleText("tester")).prompt("Go.");
  expect(log().at(-1).wrong).toBe("the request offers no tool task, only bash");
});

test("a side question of the program takes no step", async () => {
  const { agent, log } = world({ implementer: [{ bash: "ls" }] });
  expect((await agent(roleText("implementer"), []).prompt("A title?")).text).toBe(
    "A scripted agent"
  );
  expect(log()).toMatchObject([{ aside: true, step: null }]);
});

test.each([
  ["no act", [{ when: "x" }]],
  ["two acts", [{ bash: "ls", say: "x" }]],
  ["an unknown field", [{ bash: "ls", wait: 3 }]],
  ["a wrong kind", [{ bash: 3 }]],
  ["no times", [{ bash: "ls", times: 0 }]],
  ["a pattern that is no text", [{ bash: "ls", save: { A: 3 } }]],
  ["a broken pattern", [{ bash: "ls", when: "(" }]],
  ["a broken else", [{ bash: "ls", when: "x", else: {} }]],
  ["no list", { bash: "ls" }],
])("a list with %s is refused", (_, list) => {
  expect(() => stepsIn(JSON.stringify({ implementer: list }))).toThrow();
});

const exec = {
  type: "function",
  name: "exec_command",
  parameters: { properties: { cmd: {}, tty: {} } },
};
const envoy = {
  type: "namespace",
  name: "mcp__envoy",
  tools: [{ type: "function", name: "envoy_whoami" }],
};
type Item = Record<string, unknown> & { type: string };
function codex(
  server: Bun.Server<undefined>,
  instructions: string,
  tools: object[] = [exec, envoy],
  inInput = false
) {
  const input: Record<string, unknown>[] = [
    { type: "message", role: "developer", content: [{ type: "input_text", text: "sandbox" }] },
    ...(inInput ? [{ type: "additional_tools", role: "developer", tools }] : []),
  ];
  const ask = async (
    items: Record<string, unknown>[],
    path = "v1/responses"
  ): Promise<Got & { item?: Item }> => {
    input.push(...items);
    const response = await fetch(`${server.url}${path}`, {
      method: "POST",
      body: JSON.stringify({
        ...{ model: "gpt", instructions, input, stream: true },
        ...(inInput ? {} : { tools }),
      }),
    });
    if (!response.ok) return { status: response.status, text: await response.text() };
    if (path.endsWith("/compact")) {
      const { output } = await response.json();
      input.splice(1, input.length, ...output);
      return { status: 200, text: output[0].content[0].text };
    }
    const events = (await response.text())
      .split("\n")
      .flatMap((line) => (line.startsWith("data: ") ? JSON.parse(line.slice(6)) : []));
    expect(events.at(-1).type).toBe("response.completed");
    const { item } = events.find(({ type }) => type === "response.output_item.done");
    input.push(item);
    if (item.type === "message") return { status: 200, text: item.content[0].text, item };
    const given = item.arguments === undefined ? item.action : JSON.parse(item.arguments);
    return { status: 200, id: item.call_id, name: item.name, input: given, item };
  };
  return {
    prompt: (text: string) =>
      ask([{ type: "message", role: "user", content: [{ type: "input_text", text }] }]),
    result: (id: string | undefined, output: string) =>
      ask([{ type: "function_call_output", call_id: id, output }]),
    said: (id: string | undefined, output: unknown) =>
      ask([{ type: "custom_tool_call_output", call_id: id, output }]),
    compact: () => ask([], "v1/responses/compact"),
  };
}

test("Codex walks its list through the responses API, with its shell tool and the tools of a server", async () => {
  const { log } = world({
    implementer: [
      { bash: "git rev-parse HEAD", save: { HEAD: "^[0-9a-f]+$" }, pty: true },
      { tool: "envoy_whoami" },
      { say: `done with \${HEAD}` },
    ],
  });
  const one = codex(servers.at(-1) as Bun.Server<undefined>, roleText("implementer"));
  const first = await one.prompt("Begin.");
  expect(first).toMatchObject({
    name: "exec_command",
    input: { cmd: "git rev-parse HEAD", tty: true },
  });
  expect(first.id).toMatch(/^step_1_/);
  const second = await one.result(first.id, "abc123\n");
  expect(second.item).toMatchObject({
    type: "function_call",
    name: "envoy_whoami",
    namespace: "mcp__envoy",
  });
  expect((await one.result(second.id, "{}")).text).toBe("done with abc123\n[step 3]");
  expect(log().map(({ step, slot, issue }) => [step, slot, issue])).toEqual([
    [1, "implementer", "SMOKE-7"],
    [2, "implementer", "SMOKE-7"],
    [3, "implementer", "SMOKE-7"],
  ]);
});

test("a shell that takes a list of words gets milliseconds, and a local shell gets a call of its own", async () => {
  world({ implementer: [{ bash: "sleep 5", timeout: 30 }, { bash: "ls" }] });
  const server = servers.at(-1) as Bun.Server<undefined>;
  const properties = { command: { type: "array" }, timeout_ms: {} };
  const shell = { type: "function", name: "shell", parameters: { properties } };
  const first = await codex(server, roleText("implementer"), [shell]).prompt("Go.");
  expect(first.input).toEqual({ command: ["bash", "-lc", "sleep 5"], timeout_ms: 30000 });
  const local = await codex(server, roleText("implementer"), [{ type: "local_shell" }]).prompt(
    "Go."
  );
  expect(local.item).toMatchObject({
    type: "local_shell_call",
    action: { type: "exec", command: ["bash", "-lc", "sleep 5"], timeout_ms: 30000 },
  });
});

test("Codex's compaction keeps the place in the list, and a call that fails gets OpenAI's error", async () => {
  const { write } = world({ implementer: [{ bash: "a" }, { bash: "b" }, { say: "end" }] });
  const server = servers.at(-1) as Bun.Server<undefined>;
  const one = codex(server, roleText("implementer"));
  const first = await one.prompt("Go.");
  expect(first.input).toEqual({ cmd: "a" });
  await one.result(first.id, "done");
  expect((await one.compact()).text).toContain('"step":"2"');
  expect((await one.prompt("Go on.")).text).toBe("end\n[step 3]");
  write({ implementer: [{ fail: 503 }] });
  const failed = await codex(server, roleText("implementer")).prompt("Go.");
  expect(failed.status).toBe(503);
  expect(JSON.parse(failed.text ?? "")).toMatchObject({ error: { type: "server_error" } });
});

test("Codex in code mode runs a step in exec, and waits on a cell that runs on", async () => {
  world({
    implementer: [
      { bash: "make test", save: { CODE: "exit (\\d+)" }, timeout: 5 },
      { tool: "view_image", input: { path: "a.png" } },
      { say: `ended with \${CODE}` },
    ],
  });
  const wait = { type: "function", name: "wait", parameters: { properties: { cell_id: {} } } };
  const functions = [{ type: "custom", name: "exec" }, wait];
  const mode = [{ type: "namespace", name: "functions", tools: functions }];
  const one = codex(servers.at(-1) as Bun.Server<undefined>, roleText("implementer"), mode, true);
  const first = await one.prompt("Go.");
  expect(first.item).toMatchObject({ type: "custom_tool_call", name: "exec" });
  const script = String(first.item?.input).split("\n");
  expect(script[0]).toBe('// @exec: {"yield_time_ms":5000}');
  const command = { cmd: "make test", yield_time_ms: 30000 };
  expect(script).toContain(`let r = await tools.exec_command(${JSON.stringify(command)});`);
  const running = [{ type: "input_text", text: "Script running with cell ID 3:1" }];
  const waits = await one.said(first.id, running);
  expect(waits.item).toMatchObject({ type: "function_call", name: "wait" });
  expect(waits.item).not.toHaveProperty("namespace");
  expect(waits.input).toEqual({ cell_id: "3:1", yield_time_ms: 30000 });
  expect(waits.id).toMatch(/^cell_1_/);
  const image = await one.result(waits.id, "Script completed\nexit 2");
  expect(String(image.item?.input)).toContain('await tools.view_image({"path":"a.png"});');
  expect(image.id).toMatch(/^step_2_/);
  expect((await one.said(image.id, "Script completed")).text).toBe("ended with 2\n[step 3]");
});

test("Codex's own request for a summary takes no step", async () => {
  world({ implementer: [{ bash: "a" }] });
  const one = codex(servers.at(-1) as Bun.Server<undefined>, roleText("implementer"));
  const said = await one.prompt("You are performing a CONTEXT CHECKPOINT COMPACTION. Write it.");
  expect(said.text).toContain("[steps so far:");
});
