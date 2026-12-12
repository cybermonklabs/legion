/**
 * The corpus of real plans (dispatch://INFRA-6542/spec#b-r-corpus) as values of the plan type of
 * plan_form.qnt. Quint reads no Markdown, so this script writes the value of each plan from its
 * plan file, and gen/plans.test.ts fails when a committed value differs from its output.
 *
 *   bun tests/models/plan-workflow/gen/plans.ts extract <path to plan-corpus.md>
 *     writes corpus/<issue>-<variant>.md for each section of the document headed
 *     `## INFRA-<n>, <variant>`: the task blocks of its fenced md blocks in order, each as its
 *     `:::plan_task{...}` line as written and its closing `:::`, and no block text.
 *   bun tests/models/plan-workflow/gen/plans.ts extract --check <path to plan-corpus.md>
 *     writes nothing; prints each committed corpus/*.md that differs from what extract would
 *     write, with its first differing line, and exits 1 on any difference, 0 when all match.
 *   bun tests/models/plan-workflow/gen/plans.ts write [<out dir>]
 *     reads every corpus/*.md and writes corpus/<name>.qnt for each plan, with a `quint test` of
 *     the plan's shape, and corpus/all.qnt with every plan; into <out dir> when one is given.
 *
 * The script reads the `:::plan_task{...}` lines of a plan file and their attributes `#id`,
 * `parent`, `needs`, `steps`, `attests`, `merges` and `owner`; a plan file holds no block text.
 * corpus/README.md states how it reads them and the model's rule for counting a plan's shape.
 */
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

export const CORPUS_DIR = join(import.meta.dir, "..", "corpus");

/**
 * `list[i]`, for an index that the caller holds to be in range: it throws, naming the index, where
 * `list` has no element at `i`. The scripts and tests of gen/ share it.
 */
export function at<T>(list: ArrayLike<T>, i: number): T {
  const x = list[i];
  if (x === undefined) throw new Error(`no element at index ${i} of a list of ${list.length}`);
  return x;
}

/**
 * `record[key]`, for a key that the caller holds to be in `record`: it throws, naming the key and
 * the keys that `record` has, where `record` has no value for `key`.
 */
export function get<V>(record: Readonly<Record<string, V>>, key: string): V {
  const v = record[key];
  if (v === undefined) {
    throw new Error(`no entry "${key}" (known: ${Object.keys(record).join(", ")})`);
  }
  return v;
}

/** The failures that the model allows for each step: one added part for each such failure. */
const FAILURES = 1;

/** R5's default steps, for a task block with neither `steps` nor `owner`. */
const DEFAULT_STEPS = "planner implementer tester+reviewer acceptance:owner";

export type Role = "Impl" | "Test" | "Review" | "Other";

const ROLE_TYPES: Record<string, Role> = {
  implementer: "Impl",
  tester: "Test",
  reviewer: "Review",
};

/** One `:::plan_task{...}` line of a plan file. */
interface Block {
  id: string;
  attrs: Map<string, string>;
  line: number;
}

export interface TaskDef {
  /** The block id, or `<sub-owner id>+added<k>` for an added part. */
  id: string;
  parent: number;
  sub: boolean;
  subAgent: number;
  needs: number[];
  merges: boolean;
  attests: number[];
  hasAttests: boolean;
  added: boolean;
}

export interface StepDef {
  task: number;
  role: Role;
  agent: number;
  pos: number;
  /** The step as the plan writes it, as `reviewer:sr`. */
  label: string;
}

export interface Plan {
  name: string;
  tasks: TaskDef[];
  steps: StepDef[];
  /** For each added part: the sub-owner task's number and why the model needs the part. */
  addedFor: { task: number; reason: string }[];
}

export interface Shape {
  tasks: number;
  parts: number;
  depth: number;
  steps: number;
  sharedKeys: number;
  separateMerges: number;
  longestChain: number;
}

const SECTION = /^## (INFRA-\d+), (normal|speed)$/;

/**
 * Each plan of plan-corpus.md by its file name: the task blocks of its section's fenced md blocks,
 * in order, each as its `:::plan_task{...}` line as written and its closing `:::` line, with one
 * blank line between blocks. Every other line is left out: the repository is public, and the text
 * of a block names private infrastructure.
 */
export function extractPlans(doc: string): Map<string, string> {
  const plans = new Map<string, string[]>();
  let section: string[] | undefined;
  let fenced = false;
  let open: { line: string; at: number } | undefined;
  const unclosed = (at: number) =>
    new Error(`plan-corpus.md:${at}: a plan_task block with no closing ::: in its fenced block`);
  doc.split("\n").forEach((line, i) => {
    if (fenced) {
      if (line === "```") {
        if (open !== undefined) throw unclosed(open.at);
        fenced = false;
      } else if (line.startsWith(":::plan_task")) {
        if (open !== undefined) throw unclosed(open.at);
        open = { line, at: i + 1 };
      } else if (line === ":::" && open !== undefined) {
        section?.push(`${open.line}\n:::\n`);
        open = undefined;
      }
      return;
    }
    if (line === "```md") {
      fenced = true;
      return;
    }
    if (!line.startsWith("## ")) return;
    const heading = SECTION.exec(line);
    section = undefined;
    if (heading === null) return;
    const name = `${heading[1]}-${heading[2]}`;
    if (plans.has(name)) throw new Error(`plan-corpus.md:${i + 1}: a second section ${line}`);
    section = [];
    plans.set(name, section);
  });
  if (fenced) throw new Error("plan-corpus.md: a fenced md block has no end");
  return new Map(
    [...plans].map(([name, blocks]) => {
      if (blocks.length === 0) {
        throw new Error(`plan-corpus.md: the section of ${name} has no plan_task block`);
      }
      return [name, blocks.join("\n")];
    })
  );
}

const ATTRIBUTE = /\s*(?:#([^\s"=}]+)|([A-Za-z][\w-]*)="([^"]*)")/y;

/** The `:::plan_task{...}` lines of a plan file, with their attributes. */
function readBlocks(text: string, name: string): Block[] {
  const blocks: Block[] = [];
  text.split("\n").forEach((line, i) => {
    if (!line.startsWith(":::plan_task")) return;
    const where = `${name}.md:${i + 1}`;
    if (!line.startsWith(":::plan_task{") || !line.endsWith("}")) {
      throw new Error(`${where}: a plan_task line that is not :::plan_task{...}`);
    }
    const body = line.slice(":::plan_task{".length, -1);
    const attrs = new Map<string, string>();
    let id: string | undefined;
    ATTRIBUTE.lastIndex = 0;
    while (ATTRIBUTE.lastIndex < body.trimEnd().length) {
      const from = ATTRIBUTE.lastIndex;
      const [, hash, attr, value] = ATTRIBUTE.exec(body) ?? [];
      if (hash !== undefined) {
        if (id !== undefined) throw new Error(`${where}: a second id #${hash}`);
        id = hash;
      } else if (attr !== undefined && value !== undefined) {
        if (attrs.has(attr)) throw new Error(`${where}: a second ${attr}`);
        attrs.set(attr, value);
      } else {
        throw new Error(`${where}: cannot read the attributes from "${body.slice(from)}"`);
      }
    }
    if (id === undefined) throw new Error(`${where}: a plan_task with no #id`);
    blocks.push({ id, attrs, line: i + 1 });
  });
  return blocks;
}

/** The block id of a reference `dispatch://.../artifact/<doc>#b-<id>`. */
function blockId(reference: string, where: string): string {
  const id = /#b-([^\s#]+)$/.exec(reference)?.[1];
  if (id === undefined) throw new Error(`${where}: "${reference}" names no block (#b-<id>)`);
  return id;
}

/** The plan value of a plan file, with the added parts that the model needs. */
export function planOf(name: string, text: string): Plan {
  const blocks = readBlocks(text, name);
  const index = new Map<string, number>();
  blocks.forEach((b, t) => {
    if (index.has(b.id)) throw new Error(`${name}.md:${b.line}: a second block #${b.id}`);
    index.set(b.id, t);
  });
  const refs = (b: Block, attr: string): number[] =>
    (b.attrs.get(attr) ?? "")
      .split(/\s+/)
      .filter((r) => r !== "")
      .map((r) => {
        const id = blockId(r, `${name}.md:${b.line}`);
        const t = index.get(id);
        if (t === undefined) {
          throw new Error(
            `${name}.md:${b.line}: block #${b.id} has ${attr} #${id}, which is no block of the plan`
          );
        }
        return t;
      });
  const parents = blocks.map((b) => {
    const named = refs(b, "parent");
    if (named.length > 1) throw new Error(`${name}.md:${b.line}: block #${b.id} has two parents`);
    return named[0] ?? -1;
  });
  blocks.forEach((b, t) => {
    const parent = at(parents, t);
    if (parent !== -1 && !at(blocks, parent).attrs.has("owner")) {
      throw new Error(
        `${name}.md:${b.line}: block #${b.id} is an element: its parent #${at(blocks, parent).id} has no owner, and a plan of the model has no element`
      );
    }
  });

  // Agents: the issue's owner is 0; sub-owners take 1, 2, ... in block order; then each key at its
  // first step, and each unkeyed step, take the next numbers in step order.
  let next = 1;
  const subAgents = blocks.map((b) => (b.attrs.has("owner") ? next++ : -1));
  const keys = new Map<string, number>();
  const steps: StepDef[] = [];
  blocks.forEach((b, t) => {
    const written = b.attrs.get("steps") ?? (b.attrs.has("owner") ? "" : DEFAULT_STEPS);
    const positions = written.split(/\s+/).filter((p) => p !== "");
    positions.forEach((position, pos) => {
      for (const label of position.split("+")) {
        const [role, key, ...rest] = label.split(":");
        if (role === undefined || role === "" || key === "" || rest.length > 0) {
          throw new Error(
            `${name}.md:${b.line}: block #${b.id} has a step "${label}" that is not role or role:key`
          );
        }
        let agent: number;
        if (key === undefined) agent = next++;
        else if (key === "owner") {
          const parent = at(parents, t);
          agent = parent === -1 ? 0 : at(subAgents, parent);
        } else {
          const known = keys.get(key);
          if (known === undefined) keys.set(key, next);
          agent = known ?? next++;
        }
        steps.push({
          task: t,
          role: Object.hasOwn(ROLE_TYPES, role) ? get(ROLE_TYPES, role) : "Other",
          agent,
          pos,
          label,
        });
      }
    });
  });

  const tasks: TaskDef[] = blocks.map((b, t) => {
    const merges = b.attrs.get("merges");
    if (merges !== undefined && merges !== "true" && merges !== "false") {
      throw new Error(`${name}.md:${b.line}: block #${b.id} has merges="${merges}"`);
    }
    return {
      id: b.id,
      parent: at(parents, t),
      sub: b.attrs.has("owner"),
      subAgent: at(subAgents, t),
      needs: refs(b, "needs"),
      merges: merges === "true",
      attests: refs(b, "attests"),
      hasAttests: b.attrs.has("attests"),
      added: false,
    };
  });
  return withAddedParts({ name, tasks, steps, addedFor: [] });
}

/**
 * The added part of R24 (plan_form.qnt, `added`): a sub-owner task that a step outside it attests,
 * or that merges by itself, gets one added part for each allowed failure. The model brings it in
 * when the sub-owner gets a return (workflow.qnt, `resetTarget`). The steps of an added part take
 * fresh agents, numbered after the plan's highest.
 */
export function withAddedParts(plan: Plan): Plan {
  const { tasks, steps } = plan;
  let next = Math.max(0, ...tasks.map((d) => d.subAgent), ...steps.map((s) => s.agent)) + 1;
  const needing = tasks.flatMap((d, t) => {
    if (!d.sub) return [];
    const inside = subtree(plan, t);
    const attested = steps.some((s) => !inside.has(s.task) && targets(plan, s).includes(t));
    const merges = mergesBy(plan, t);
    const reasons = [
      attested ? "a step outside it attests it" : "",
      merges ? "it merges by itself" : "",
    ].filter((r) => r !== "");
    return reasons.length === 0 ? [] : [{ task: t, reason: reasons.join(" and ") }];
  });
  for (const { task: t, reason } of needing) {
    const needs = partsOf(plan, t);
    for (let k = 1; k <= FAILURES; k++) {
      const part = tasks.length;
      tasks.push({
        id: `${at(tasks, t).id}+added${k}`,
        parent: t,
        sub: false,
        subAgent: -1,
        needs,
        merges: false,
        attests: [],
        hasAttests: false,
        added: true,
      });
      steps.push({ task: part, role: "Impl", agent: next++, pos: 0, label: "implementer" });
      steps.push({ task: part, role: "Test", agent: next++, pos: 1, label: "tester" });
      plan.addedFor.push({ task: t, reason });
    }
  }
  return plan;
}

// The derivations of plan_form.qnt that this script needs, with the same names.

function partsOf(p: Plan, t: number): number[] {
  return p.tasks.flatMap((d, j) => (d.parent === t ? [j] : []));
}

function implTask(p: Pick<Plan, "steps">, t: number): boolean {
  return p.steps.some((s) => s.task === t && s.role === "Impl");
}

/** plan_form.qnt `targets`: the tasks that a step attests, of those that hold work (`holdsWork`). */
export function targets(p: Pick<Plan, "tasks" | "steps">, s: StepDef): number[] {
  if (s.role !== "Test" && s.role !== "Review") return [];
  if (implTask(p, s.task)) return [s.task];
  const d = at(p.tasks, s.task);
  return (d.hasAttests ? d.attests : d.needs).filter((j) => implTask(p, j) || at(p.tasks, j).sub);
}

/** plan_form.qnt `mergesBy`: the task merges by itself. */
function mergesBy(p: Plan, t: number): boolean {
  const d = at(p.tasks, t);
  return d.merges || (d.parent === -1 && p.tasks.every((u) => !u.needs.includes(t)));
}

/** plan_form.qnt `subtree`: the task and its parts, at every level. */
function subtree(p: Plan, t: number): Set<number> {
  const seen = new Set([t]);
  for (const j of seen) for (const u of partsOf(p, j)) seen.add(u);
  return seen;
}

/** plan_form.qnt `lineage`: the task and the tasks it stands under. */
function lineage(p: Plan, t: number): Set<number> {
  const seen = new Set<number>();
  for (let j = t; j >= 0 && j < p.tasks.length && !seen.has(j); j = at(p.tasks, j).parent) {
    seen.add(j);
  }
  return seen;
}

/** plan_form.qnt `ancestors`: every task that the task needs, directly or through others. */
function ancestors(p: Plan, t: number): Set<number> {
  const seen = new Set(at(p.tasks, t).needs);
  for (const j of seen) for (const u of at(p.tasks, j).needs) seen.add(u);
  return seen;
}

/** plan_form.qnt `shape`, step for step. */
export function shape(p: Plan): Shape {
  const ts = p.tasks
    .map((_, t) => t)
    .filter((t) => ![...lineage(p, t)].some((j) => at(p.tasks, j).added));
  const counted = new Set(ts);
  const ss = p.steps.filter((s) => counted.has(s.task));
  const needs = (t: number) => {
    const d = at(p.tasks, t);
    return d.needs.filter((j) => counted.has(j) && at(p.tasks, j).parent === d.parent);
  };
  let longestChain = 0;
  if (ts.some((t) => ancestors(p, t).has(t))) {
    // On refused cycles, count simple paths, not walks around the cycle.
    const walk = (t: number, path: Set<number>): number =>
      Math.max(
        path.size,
        ...needs(t)
          .filter((j) => !path.has(j))
          .map((j) => walk(j, new Set([...path, j])))
      );
    for (const t of ts) longestChain = Math.max(longestChain, walk(t, new Set([t])));
  } else {
    const lengths = new Map<number, number>();
    const length = (t: number): number => {
      const known = lengths.get(t);
      if (known !== undefined) return known;
      const n = 1 + Math.max(0, ...needs(t).map(length));
      lengths.set(t, n);
      return n;
    };
    for (const t of ts) longestChain = Math.max(longestChain, length(t));
  }
  return {
    tasks: ts.length,
    parts: ts.filter((t) => at(p.tasks, t).parent !== -1).length,
    depth: Math.max(0, ...ts.map((t) => lineage(p, t).size)),
    steps: ss.length,
    sharedKeys: sharedKeys(
      ss,
      ss.map((s) => s.agent)
    ),
    separateMerges: ts.filter((t) => mergesBy(p, t)).length,
    longestChain,
  };
}

/**
 * plan_form.qnt `shape`'s `sharedKeys`: the agents that hold steps of more than one task, where
 * `agents[i]` is the agent of `steps[i]`.
 */
export function sharedKeys(steps: Pick<StepDef, "task">[], agents: number[]): number {
  const tasksOfAgent = new Map<number, Set<number>>();
  steps.forEach((s, i) => {
    const agent = at(agents, i);
    tasksOfAgent.set(agent, (tasksOfAgent.get(agent) ?? new Set()).add(s.task));
  });
  return [...tasksOfAgent.values()].filter((tasks) => tasks.size > 1).length;
}

const GENERATED = "Generated by tests/models/plan-workflow/gen/plans.ts; do not edit.";

/** A plan's name in Quint: `INFRA-1232-normal` is `INFRA_1232_normal`. */
const alias = (name: string) => name.replaceAll("-", "_");

const integerMembers = (xs: number[]) => [...new Set(xs)].sort((a, b) => a - b).join(", ");
const set = (xs: number[]) => `Set(${integerMembers(xs)})`;

/** Map the generator's semantic roles to the constructors in plan_form.qnt. */
const ROLE_NAMES: Record<Role, string> = {
  Impl: "Impl",
  Test: "Tester",
  Review: "Review",
  Other: "Other",
};

/**
 * One `Plan` value of plan_form.qnt, as Quint lines from `{` to `}`, indented as the value of a
 * `pure val` of a module.
 */
export function renderPlanValue(p: Plan): string {
  const task = (d: TaskDef) =>
    `{ parent: ${d.parent}, sub: ${d.sub}, subAgent: ${d.subAgent}, needs: ${set(d.needs)}, ` +
    `merges: ${d.merges}, attests: ${set(d.attests)}, hasAttests: ${d.hasAttests}, added: ${d.added} }`;
  const step = (s: StepDef) =>
    `{ task: ${s.task}, role: ${ROLE_NAMES[s.role]}, agent: ${s.agent}, pos: ${s.pos} }`;
  const entries = <T>(xs: T[], render: (x: T) => string, note: (x: T) => string) =>
    xs.map(
      (x, i) =>
        `      ${i} -> ${render(x)}${i < xs.length - 1 ? "," : ""}${note(x) ? ` // ${note(x)}` : ""}`
    );
  return [
    "{",
    `    name: "${p.name}",`,
    "    tasks: Map(",
    ...entries(p.tasks, task, (d) =>
      d.added ? `added part of #${at(p.tasks, d.parent).id}` : `#${d.id}`
    ),
    "    ),",
    "    steps: Map(",
    ...entries(p.steps, step, (s) => `#${at(p.tasks, s.task).id} ${s.label}`),
    "    )",
    "  }",
  ].join("\n");
}

/**
 * A TLA+ module of plans as data, `module`: the definitions p0, p1, ... of `plans`, in their order, and `PlansData`,
 * the sequence of them, each a value of the type `Plan` of plan_form.qnt in the encoding that Quint's TLA+ compile
 * writes for it: a record for a plan, a task and a step, a map as Apalache's SetAsFun of its pairs, a set of integers
 * as a set, and a role as Apalache's Variant of its constructor's name and the unit record. The deep run's TLC parts
 * bind the constant FAMILY_PLANS of the compiled family_data.qnt to PlansData (README.md, "The deep run's parts"),
 * so the values must be the ones a compile of the same plans writes; gen/families.test.ts holds them to a compiled
 * module. `comment` holds the module's comment lines, each without its `\* `. A plan's name, a TLA+ string here, is
 * refused unless it is letters, digits, `_` and `-`, which need no escape.
 */
export function renderPlansData(module: string, comment: string[], plans: Plan[]): string {
  const bool = (b: boolean) => (b ? "TRUE" : "FALSE");
  const ints = (xs: number[]) => `{${integerMembers(xs)}}`;
  const task = (d: TaskDef) =>
    `[parent |-> ${d.parent}, sub |-> ${bool(d.sub)}, subAgent |-> ${d.subAgent}, needs |-> ${ints(d.needs)}, ` +
    `merges |-> ${bool(d.merges)}, attests |-> ${ints(d.attests)}, hasAttests |-> ${bool(d.hasAttests)}, ` +
    `added |-> ${bool(d.added)}]`;
  const step = (s: StepDef) =>
    `[task |-> ${s.task}, role |-> Variant("${ROLE_NAMES[s.role]}", [tag |-> "UNIT"]), agent |-> ${s.agent}, ` +
    `pos |-> ${s.pos}]`;
  const map = <T>(xs: T[], render: (x: T) => string) =>
    `SetAsFun({${xs.map((x, i) => `<<${i}, ${render(x)}>>`).join(",\n    ")}})`;
  for (const p of plans) {
    if (!/^[A-Za-z0-9_-]+$/.test(p.name)) {
      throw new Error(`plan name ${JSON.stringify(p.name)} is not letters, digits, _ and - alone`);
    }
  }
  return [
    `---- MODULE ${module} ----`,
    "EXTENDS Integers, Apalache, Variants",
    ...comment.map((line) => `\\* ${line}`),
    "",
    ...plans.map(
      (p, i) =>
        `p${i} == [name |-> "${p.name}",\n  tasks |-> ${map(p.tasks, task)},\n  steps |-> ${map(p.steps, step)}]\n`
    ),
    `PlansData == <<${plans.map((_, i) => `p${i}`).join(", ")}>>`,
    "====",
    "",
  ].join("\n");
}

/**
 * The Quint module of one plan: `pure val PLAN` of the type `Plan` of plan_form.qnt, and the test
 * `shapeTest` that its shape by plan_form.qnt `shape` is the script's, the Model column of the README.
 */
function renderPlan(p: Plan): string {
  const added = p.addedFor.map(({ task, reason }, k) => {
    const part = p.tasks.length - p.addedFor.length + k;
    return `  // Added part: task ${part} under task ${task} (#${at(p.tasks, task).id}), because ${reason}.`;
  });
  const s = shape(p);
  return [
    `// ${GENERATED}`,
    `// From corpus/${p.name}.md.`,
    `module corpus_${alias(p.name)} {`,
    ...["Plan", ...Object.values(ROLE_NAMES), "shape"].map(
      (name) => `  import plan_form.${name} from "../plan_form"`
    ),
    "",
    ...(added.length === 0
      ? []
      : [
          "  // The added parts of R24 (plan_form.qnt, `added`): one for each allowed failure, with fresh",
          "  // agents for `implementer tester`, and needs every part of its task that is not added. The",
          "  // model brings one in when its sub-owner gets a return (workflow.qnt, `resetTarget`).",
          ...added,
        ]),
    `  pure val PLAN: Plan = ${renderPlanValue(p)}`,
    "",
    "  // The plan's shape by plan_form.qnt `shape`: the Model column of corpus/README.md.",
    "  run shapeTest = assert(shape(PLAN) == {",
    `    tasks: ${s.tasks}, parts: ${s.parts}, depth: ${s.depth}, steps: ${s.steps}, sharedKeys: ${s.sharedKeys},`,
    `    separateMerges: ${s.separateMerges}, longestChain: ${s.longestChain}`,
    "  })",
    "}",
    "",
  ].join("\n");
}

/** corpus/all.qnt: `pure val CORPUS`, every plan in file order. */
function renderAll(names: string[]): string {
  return [
    `// ${GENERATED}`,
    "module corpus {",
    ...names.map((n) => `  import corpus_${alias(n)} as ${alias(n)} from "./${n}"`),
    "",
    "  pure val CORPUS = [",
    ...names.map((n, i) => `    ${alias(n)}::PLAN${i < names.length - 1 ? "," : ""}`),
    "  ]",
    "}",
    "",
  ].join("\n");
}

/** The plan file names of a corpus directory, without `.md`, in file order. */
export async function planNames(corpusDir: string): Promise<string[]> {
  return (await readdir(corpusDir))
    .filter((f) => /^INFRA-\d+-(normal|speed)\.md$/.test(f))
    .map((f) => f.slice(0, -".md".length))
    .sort();
}

export async function readPlans(corpusDir: string): Promise<Plan[]> {
  const names = await planNames(corpusDir);
  return Promise.all(
    names.map(async (n) => planOf(n, await readFile(join(corpusDir, `${n}.md`), "utf8")))
  );
}

/** Every Quint file that the script writes from a corpus directory, by file name. */
async function renderCorpus(corpusDir: string): Promise<Map<string, string>> {
  const plans = await readPlans(corpusDir);
  const files = new Map(plans.map((p) => [`${p.name}.qnt`, renderPlan(p)]));
  files.set("all.qnt", renderAll(plans.map((p) => p.name)));
  return files;
}

/** Writes each file of `files`, by its name, into `outDir`, which it makes; returns the names. */
export async function writeFiles(outDir: string, files: Map<string, string>): Promise<string[]> {
  await mkdir(outDir, { recursive: true });
  await Promise.all([...files].map(([f, text]) => writeFile(join(outDir, f), text)));
  return [...files.keys()];
}

export async function writeCorpus(corpusDir: string, outDir: string): Promise<string[]> {
  return writeFiles(outDir, await renderCorpus(corpusDir));
}

/** Where two texts first differ: the line number from 1 and each text's line there, if any. */
export function firstDifference(want: string, have: string) {
  const a = want.split("\n");
  const b = have.split("\n");
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    if (a[i] !== b[i]) return { line: i + 1, want: a[i], have: b[i] };
  }
  return undefined;
}

/**
 * `extract --check`: each difference between the plan files that `extract` would write from the
 * document and the committed plan files of a corpus directory, as one line each, and the number
 * of committed plan files that it compared with their section. Writes nothing.
 */
export async function checkPlans(
  doc: string,
  corpusDir: string
): Promise<{ compared: number; differences: string[] }> {
  const plans = extractPlans(doc);
  const committed = new Set(await planNames(corpusDir));
  const quote = (line: string | undefined) => JSON.stringify(line) ?? "(end of file)";
  const found = await Promise.all(
    [...plans].map(async ([name, text]) => {
      if (!committed.has(name)) return `corpus/${name}.md: no committed file`;
      const d = firstDifference(text, await readFile(join(corpusDir, `${name}.md`), "utf8"));
      return d === undefined
        ? undefined
        : `corpus/${name}.md:${d.line}: committed ${quote(d.have)}, extract writes ${quote(d.want)}`;
    })
  );
  const differences = found.filter((d) => d !== undefined);
  for (const name of committed) {
    if (!plans.has(name)) differences.push(`corpus/${name}.md: no section of the document`);
  }
  const compared = [...plans.keys()].filter((name) => committed.has(name)).length;
  return { compared, differences };
}

async function main(args: string[]) {
  const [command, first, second, ...more] = args;
  if (command === "extract" && first === "--check" && second !== undefined && more.length === 0) {
    const { compared, differences } = await checkPlans(await readFile(second, "utf8"), CORPUS_DIR);
    for (const d of differences) console.log(d);
    if (differences.length > 0) process.exit(1);
    console.log(`each of the ${compared} plan files matches ${second}`);
  } else if (
    command === "extract" &&
    first !== undefined &&
    first !== "--check" &&
    second === undefined
  ) {
    const plans = extractPlans(await readFile(first, "utf8"));
    await writeFiles(CORPUS_DIR, new Map([...plans].map(([name, text]) => [`${name}.md`, text])));
    console.log(`wrote ${plans.size} plan files to ${CORPUS_DIR}`);
  } else if (command === "write" && second === undefined) {
    const outDir = first ?? CORPUS_DIR;
    const written = await writeCorpus(CORPUS_DIR, outDir);
    console.log(`wrote ${written.length} Quint files to ${outDir}`);
  } else {
    console.error(
      "usage: plans.ts extract [--check] <path to plan-corpus.md> | plans.ts write [<out dir>]"
    );
    process.exit(2);
  }
}

if (import.meta.main) await main(process.argv.slice(2));
