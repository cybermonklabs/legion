import { afterEach, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import * as path from "node:path";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import { everyRowSkills, roleSkills } from "@legion/pi-shared/role-skills";
import {
  type Cleanup,
  call,
  type LegionPane,
  messageStream,
  ompNatsGuard,
  type Reply,
  type Request,
  runLegionPane,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { caseHookTimeout } from "../../../bazel/bun/case-hook";

const guard = ompNatsGuard();

const COLD_PANE_GUARD_MS = 600_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
}, 600_000);

const SUPERPOWERS_START_MARKER = "superpowers:using-superpowers bootstrap for pi";

const SUPERPOWERS_EXTENSION = path.resolve(
  import.meta.dir,
  "../node_modules/superpowers/.pi/extensions/superpowers.ts"
);

const DOGFOOD = path.resolve(
  import.meta.dir,
  "../node_modules/compound-engineering/skills/ce-dogfood"
);
const DOGFOOD_REFERENCE = "references/agent-browser-driver.md";
const FAST_FEEDBACK_FILE = "legion-fast-feedback/SKILL.md";
const GOAL_CHECK_REFERENCE = "legion-goal-check/assets/goal-check.md";

function stringField(value: unknown, name: string): string {
  if (typeof value !== "object" || value === null || !(name in value)) return "";
  const found: unknown = Reflect.get(value, name);
  return typeof found === "string" ? found : "";
}

function firstTurn(pane: LegionPane): Request {
  const turn = pane.turns().find((request) => request.body.system !== undefined);
  if (turn === undefined) throw new Error("the pane sent no model request with a system prompt");
  return turn;
}

function toollessAnswers(): (url: URL, body: Record<string, unknown>) => Response | undefined {
  let answered = 0;
  return (url, body) => {
    if (
      url.pathname !== "/anthropic/v1/messages" ||
      body.system !== undefined ||
      Array.isArray(body.tools)
    )
      return undefined;
    answered += 1;
    return new Response(
      messageStream([{ type: "text", text: "Routing hint." }], `toolless_${answered}`),
      { headers: { "content-type": "text/event-stream" } }
    );
  };
}

function listedSkills(request: Request): string[] {
  const system = request.body.system;
  const text = Array.isArray(system)
    ? system.map((block) => stringField(block, "text")).join("\n")
    : String(system);
  const block = /<skills>\n([\s\S]*?)\n<\/skills>/.exec(text);
  if (block === null) return [];
  return (block[1] ?? "")
    .split("\n")
    .flatMap((line) => /^- ([^:\s]+):/.exec(line)?.[1] ?? [])
    .sort();
}

function toolNames(request: Request): string[] {
  const tools = request.body.tools;
  if (!Array.isArray(tools)) throw new Error(`the request offers no tool list: ${tools}`);
  return tools.map((tool) => stringField(tool, "name"));
}

function taskAgents(request: Request): string[] {
  const tools = request.body.tools;
  if (!Array.isArray(tools)) throw new Error("the request offers no tools");
  const task = tools.find((tool) => stringField(tool, "name") === "task");
  if (task === undefined) throw new Error("the request offers no task tool");
  return [...stringField(task, "description").matchAll(/^- `([^`]+)`/gm)]
    .flatMap((match) => match[1] ?? [])
    .sort();
}

const AGENTS_DIR = path.resolve(import.meta.dir, "..", "agents");
const SHIPPED_AGENTS = readdirSync(AGENTS_DIR)
  .filter((file) => file.endsWith(".md"))
  .map((file) => {
    const name = /^name: (\S+)$/m.exec(readFileSync(path.join(AGENTS_DIR, file), "utf8"))?.[1];
    if (name === undefined) throw new Error(`agents/${file} has no name`);
    return name;
  })
  .sort();

async function pane(
  binary: string,
  nats: string,
  who: "architect" | "tester" | "person"
): Promise<LegionPane> {
  const person = who === "person";
  const read: Reply =
    who === "tester"
      ? [call("read", { path: `skill://ce-dogfood/${DOGFOOD_REFERENCE}:raw` })]
      : [
          call("read", { path: "skill://sdd" }),
          call("read", { path: `skill://${FAST_FEEDBACK_FILE}:raw` }),
          call("read", { path: `skill://${GOAL_CHECK_REFERENCE}:raw` }),
        ];
  const settle: Reply = [{ type: "text", text: "Done for now." }];
  return runLegionPane(
    binary,
    [read, settle],
    {
      name: `role-skills-${who}`,
      role: person ? "implementer" : who,
      tree: "LEGION-1",
      issue: who === "architect" ? "LEGION-1" : "LEGION-2",
      nats,
      dispatch: true,
      skills: true,
      legion: !person,
      extensions: person ? [SUPERPOWERS_EXTENSION] : [],
      prompt: "Your task.",
      answer: toollessAnswers(),
    },
    cleanup
  );
}

// If this test fails because it is brittle, delete it.
test.skipIf(guard.skip)(
  "a role lists every skill of its row alone and reads a listed skill's reference through skill://, with no community start text and no ask tool, and keeps the dispatch-first text; a person's session keeps what it had; every session offers the plugin's agents",
  async () => {
    useRowGuard(
      caseHookTimeout({ "//packages/pi-legion:bun_test_plugin": 300_000 }) ?? COLD_PANE_GUARD_MS
    );
    const { binary, nats } = guard.setup();
    const every = everyRowSkills();
    const ours = new Set(Object.values(every).flat());
    const theirs = (request: Request) => listedSkills(request).filter((name) => !ours.has(name));

    const [personPane, architectPane, testerPane] = await Promise.all([
      pane(binary, nats, "person"),
      pane(binary, nats, "architect"),
      pane(binary, nats, "tester"),
    ]);

    const person = firstTurn(personPane);
    const personBody = JSON.stringify(person.body);
    expect(personBody).toContain(SUPERPOWERS_START_MARKER);
    expect(personBody).toContain(DISPATCH_FIRST_MARKER);
    expect(listedSkills(person).filter((name) => ours.has(name))).toEqual([...every.legion]);
    expect(theirs(person)).toContain("dispatch-first");
    const catalog = taskAgents(person);
    expect(catalog.filter((name) => SHIPPED_AGENTS.includes(name))).toEqual(SHIPPED_AGENTS);

    const skills = path.resolve(import.meta.dir, "../../../skills");
    const feedbackText = readFileSync(path.join(skills, FAST_FEEDBACK_FILE), "utf8");
    const goalCheckText = readFileSync(path.join(skills, GOAL_CHECK_REFERENCE), "utf8");
    for (const [who, run] of [
      ["person", personPane],
      ["architect", architectPane],
    ] as const) {
      const [missing, feedback, reference] = run.toolResults();
      expect(missing?.is_error, who).toBe(true);
      expect(missing?.text, who).toContain("Unknown skill: sdd");
      expect(feedback?.is_error, who).toBe(false);
      expect(feedback?.text, who).toContain(feedbackText);
      expect(reference?.is_error, who).toBe(false);
      expect(reference?.text, who).toContain(goalCheckText);
    }

    for (const [role, run] of [
      ["architect", architectPane],
      ["tester", testerPane],
    ] as const) {
      const turn = firstTurn(run);
      const row = Object.values(roleSkills(role)).flat().sort();
      expect(
        listedSkills(turn).filter((name) => ours.has(name)),
        role
      ).toEqual(row);
      if (role === "tester") {
        const [reference] = run.toolResults();
        expect(reference?.is_error, role).toBe(false);
        expect(reference?.text, role).toContain(
          readFileSync(path.join(DOGFOOD, DOGFOOD_REFERENCE), "utf8")
        );
      }
      expect(theirs(turn), role).toEqual(theirs(person));
      const body = JSON.stringify(turn.body);
      expect(body, role).not.toContain(SUPERPOWERS_START_MARKER);
      expect(body, role).toContain(DISPATCH_FIRST_MARKER);
      expect(toolNames(turn), role).not.toContain("ask");
      expect(taskAgents(turn), role).toEqual(catalog);
    }
  },
  600_000
);

test.skipIf(guard.skip)(
  "a generated retrospective can read its skill and both references through skill://",
  async () => {
    useRowGuard(
      caseHookTimeout({ "//packages/pi-legion:bun_test_plugin": 300_000 }) ?? COLD_PANE_GUARD_MS
    );
    const { binary, nats } = guard.setup();
    const pluginDirectory = process.env.LEGION_TEST_PLUGIN_DIR;
    const files = ["references/before-you-complete.md", "references/update-body.md"];
    const uri = "skill://legion-retro";
    const reads = [uri, ...files.map((file) => `${uri}/${file}:raw`)];
    const implementerSkill = "skill://legion-fast-feedback";
    const settle: Reply = [{ type: "text", text: "Done for now." }];
    const launch = (name: string, role: string, paths: readonly string[], generated = false) =>
      runLegionPane(
        binary,
        [paths.map((path) => call("read", { path })), settle],
        {
          name,
          role,
          tree: "LEGION-1",
          issue: "LEGION-2",
          nats,
          dispatch: true,
          skills: true,
          ...(pluginDirectory === undefined ? {} : { pluginDirectory }),
          env: {
            LEGION_ROLE_TYPE: "review",
            ...(generated ? { LEGION_GENERATED_RETRO: "1" } : {}),
          },
          prompt: "Your task.",
          answer: toollessAnswers(),
        },
        cleanup
      );

    const [retro, authored, reviewer] = await Promise.all([
      launch("generated-retro", "retro", [...reads, implementerSkill], true),
      launch("authored-retro", "retro", [uri, "skill://requesting-code-review"]),
      launch("ordinary-reviewer", "reviewer", [uri]),
    ]);

    const [skill, ...references] = retro.toolResults();
    expect(skill?.is_error, skill?.text).toBe(false);
    const skills =
      pluginDirectory === undefined
        ? path.resolve(import.meta.dir, "../../../skills")
        : path.join(pluginDirectory, "pi-legion", "dist", "skills");
    for (const [index, file] of files.entries()) {
      const contents = readFileSync(path.join(skills, "legion-retro", file), "utf8");
      expect(references[index]?.text, file).toContain(contents);
      expect(references[index]?.is_error, file).toBe(false);
    }
    const [authoredMissing, fallback] = authored.toolResults();
    for (const [missing, name] of [
      [references[files.length], "legion-fast-feedback"],
      [authoredMissing, "legion-retro"],
      [reviewer.toolResults()[0], "legion-retro"],
    ] as const) {
      expect(missing?.text).toContain(`Unknown skill: ${name}`);
      expect(missing?.is_error).toBe(true);
    }
    expect(fallback?.is_error, fallback?.text).toBe(false);
  },
  600_000
);
