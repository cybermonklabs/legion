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

test("an agent whose role text names no topic gets its issue from its first message", async () => {
  const { agent, log } = world({
    architect: [{ say: `the issue is \${ISSUE}` }],
    planner: [{ say: `the issue is \${ISSUE}` }],
  });
  const said = async (system: string, text: string) =>
    (await agent(system).prompt(text)).text?.split("\n")[0];
  expect(await said("# Architect", "SMOKE-7 is yours and its tree is open.")).toBe(
    "the issue is SMOKE-7"
  );
  expect(await said("# Planner", "Work on task default/planner of SMOKE-8 as planner.")).toBe(
    "the issue is SMOKE-8"
  );
  expect(log().map(({ issue }) => issue)).toEqual(["SMOKE-7", "SMOKE-8"]);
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
