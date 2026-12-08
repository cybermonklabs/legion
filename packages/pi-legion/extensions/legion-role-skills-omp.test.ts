import { afterEach, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import * as path from "node:path";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import { everyRowSkills, roleSkills } from "@legion/pi-shared/role-skills";
import {
  type Cleanup,
  type LegionPane,
  ompNatsGuard,
  type Request,
  runLegionPane,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";

// What the real Oh My Pi gives a session from this plugin, read off the first model request the
// binary sends: Oh My Pi decides what the request carries, so the plugin's own state cannot show
// it. A role the daemon launches lists the skills of its own row and no other row's, and its
// request carries no community start text and no `ask` tool, and keeps the `dispatch-first` text.
// A person's own session lists Legion's own skills and no community skill, and keeps the
// `dispatch-first` text too. The skills of every other source (pi-envoy's, which its own extension
// adds) stay the same in both. Every session, a role's and a person's, offers the same task
// agents: each agent this plugin ships in its agents/ directory.
//
// Each absence has a control that reads the same request the same way:
// - The person's session loads superpowers' own Oh My Pi extension from the release pi-legion
//   bundles, so its request carries that package's start text. A role loads no community
//   extension, so its request must not.
// - The person's session has Dispatch as the roles have it, so both requests carry the
//   `dispatch-first` text.
// - `ask`: Oh My Pi builds that tool only for a session with a terminal (`--mode rpc` has none),
//   and every role the daemon launches runs `--mode rpc`. The control that the same read sees
//   `ask` when the host offers it is in controller-start-omp.test.ts: the operator's interactive
//   controller offers it, and the daemon's RPC controller does not.
//
// The guard names what the run needs: LEGION_TEST_OMP, the fork pin CI's pi-legion job installs,
// and LEGION_TEST_NATS_URL, the server a pane's registration needs. A run without both skips,
// except on GitHub Actions.
const guard = ompNatsGuard();

// Each row starts cold Oh My Pi panes, which needs far more than Bun's 5000 ms default: the row
// calls `useRowGuard` for the shared wait's deadline and passes the same value as `test`'s third
// argument for Bun's row kill, and the afterEach, whose cleanup kills a real Oh My Pi, passes it
// as its own hook timeout (packages/pi-legion/package.json's "//" note).
const COLD_PANE_GUARD_MS = 600_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** The line superpowers' Oh My Pi extension puts in the start text it adds to every request
 *  (`.pi/extensions/superpowers.ts`, BOOTSTRAP_MARKER, at the release pi-legion pins). */
const SUPERPOWERS_START_MARKER = "superpowers:using-superpowers bootstrap for pi";

/** superpowers' own Oh My Pi extension, in the release this plugin bundles. */
const SUPERPOWERS_EXTENSION = path.resolve(
  import.meta.dir,
  "../node_modules/superpowers/.pi/extensions/superpowers.ts"
);

/** A skill whose frontmatter says `disable-model-invocation`: Oh My Pi loads it and leaves it out
 *  of the prompt's list, and the role loads it by name (compound-engineering's ce-dogfood). */
const HIDDEN_SKILL = "ce-dogfood";

/** The string `name` of an object of a request body, or "" where it holds none. */
function stringField(value: unknown, name: string): string {
  if (typeof value !== "object" || value === null || !(name in value)) return "";
  const found: unknown = Reflect.get(value, name);
  return typeof found === "string" ? found : "";
}

/** The first Messages request of `pane`'s run: what the model was given first. */
function firstTurn(pane: LegionPane): Request {
  const turn = pane.turns().find((request) => request.body.system !== undefined);
  if (turn === undefined) throw new Error("the pane sent no model request with a system prompt");
  return turn;
}

/** The skills the system prompt lists, by name: the `- <name>: <description>` lines of its
 *  `<skills>` block (Oh My Pi's `prompts/system/system-prompt.md` at the pin). */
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

/** The names of the tools a Messages request offers the model. */
function toolNames(request: Request): string[] {
  const tools = request.body.tools;
  if (!Array.isArray(tools)) throw new Error(`the request offers no tool list: ${tools}`);
  return tools.map((tool) => stringField(tool, "name"));
}

/** The agents the `task` tool offers, by name: the `` - `<name>` `` lines of its description. */
function taskAgents(request: Request): string[] {
  const tools = request.body.tools;
  if (!Array.isArray(tools)) throw new Error("the request offers no tools");
  const task = tools.find((tool) => stringField(tool, "name") === "task");
  if (task === undefined) throw new Error("the request offers no task tool");
  return [...stringField(task, "description").matchAll(/^- `([^`]+)`/gm)]
    .flatMap((match) => match[1] ?? [])
    .sort();
}

/** The agents this plugin ships: the frontmatter `name` of each file in its agents/ directory. */
const AGENTS_DIR = path.resolve(import.meta.dir, "..", "agents");
const SHIPPED_AGENTS = readdirSync(AGENTS_DIR)
  .filter((file) => file.endsWith(".md"))
  .map((file) => {
    const name = /^name: (\S+)$/m.exec(readFileSync(path.join(AGENTS_DIR, file), "utf8"))?.[1];
    if (name === undefined) throw new Error(`agents/${file} has no name`);
    return name;
  })
  .sort();

/** Runs one pane for a single turn and returns it: a role the daemon launched, with the daemon's
 *  environment and boot token (`runLegionPane`'s default), or a person's own session. */
async function pane(
  binary: string,
  nats: string,
  who: "architect" | "tester" | "person"
): Promise<LegionPane> {
  const person = who === "person";
  return runLegionPane(
    binary,
    [[{ type: "text", text: "Read." }]],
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
    },
    cleanup
  );
}

test.skipIf(guard.skip)(
  "a role lists its row's skills alone, with no community start text and no ask tool, and keeps the dispatch-first text; a person's session keeps what it had; every session offers the plugin's agents",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { binary, nats } = guard.setup();
    const every = everyRowSkills();
    const ours = new Set(Object.values(every).flat());
    const theirs = (request: Request) => listedSkills(request).filter((name) => !ours.has(name));

    // The control first: the person's session shows the start text that the role's request must
    // not, and the dispatch-first text that both carry.
    const person = firstTurn(await pane(binary, nats, "person"));
    const personBody = JSON.stringify(person.body);
    expect(personBody).toContain(SUPERPOWERS_START_MARKER);
    expect(personBody).toContain(DISPATCH_FIRST_MARKER);
    expect(listedSkills(person).filter((name) => ours.has(name))).toEqual([...every.legion]);
    // Not vacuous: the other source lists skills of its own.
    expect(theirs(person)).toContain("dispatch-first");
    // The one agent catalog: the person's session offers each agent the plugin ships.
    const catalog = taskAgents(person);
    expect(catalog.filter((name) => SHIPPED_AGENTS.includes(name))).toEqual(SHIPPED_AGENTS);

    for (const role of ["architect", "tester"] as const) {
      const turn = firstTurn(await pane(binary, nats, role));
      const row = Object.values(roleSkills(role)).flat();
      // Exactly the row of this plugin's skills: only the architect's holds brainstorming, and no
      // row holds the community skills of another. Every other source's skills stay.
      expect(
        listedSkills(turn).filter((name) => ours.has(name)),
        role
      ).toEqual(row.filter((name) => name !== HIDDEN_SKILL).sort());
      expect(theirs(turn), role).toEqual(theirs(person));
      const body = JSON.stringify(turn.body);
      expect(body, role).not.toContain(SUPERPOWERS_START_MARKER);
      expect(body, role).toContain(DISPATCH_FIRST_MARKER);
      expect(toolNames(turn), role).not.toContain("ask");
      expect(taskAgents(turn), role).toEqual(catalog);
    }
  },
  COLD_PANE_GUARD_MS
);
