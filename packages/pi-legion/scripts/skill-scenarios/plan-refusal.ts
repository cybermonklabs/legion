import { STEP_TASK_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import type { StoredText } from "./plan-tasks";
import type { PlanRefusalCause } from "./scored-runs-contracts";

const TASK_BLOCK = "plan_task";
const ROLE_BLOCK = "plan_role";

export interface PlanBlock {
  readonly id: string;
  readonly type: string;
  readonly steps?: string | null;
  readonly parent?: string | null;
}

export const STEP_WORD = /\P{White_Space}+/gu;
export const NAME_WORD = /^[a-z][a-z0-9-]*$/;
const PIN = /^v[1-9][0-9]*$/;

export interface PlanStep {
  readonly role: string;
  readonly key: string;
  readonly word: number;
}
export function parseSteps(words: readonly string[], joinedSteps: boolean): PlanStep[] | undefined {
  const steps: PlanStep[] = [];
  for (const [at, word] of words.entries()) {
    for (const part of joinedSteps ? word.split("+") : [word]) {
      const colon = part.indexOf(":");
      const role = colon < 0 ? part : part.slice(0, colon);
      const key = colon < 0 ? "" : part.slice(colon + 1);
      if (!NAME_WORD.test(role) || (colon >= 0 && !NAME_WORD.test(key))) return undefined;
      steps.push({ role, key, word: at });
    }
  }
  return steps;
}

function pathUnescape(encoded: string): string | undefined {
  const parts = encoded.split(/(%[0-9A-Fa-f]{2})/);
  if (parts.some((part, index) => index % 2 === 0 && part.includes("%"))) return undefined;
  return Buffer.concat(
    parts.map((part, index) =>
      index % 2 === 1
        ? Buffer.from([Number.parseInt(part.slice(1), 16)])
        : Buffer.from(part, "utf8")
    )
  ).toString("utf8");
}

function neededId(word: string): string {
  const at = word.lastIndexOf("#b-");
  if (at < 0) return word;
  let encoded = word.slice(at + "#b-".length);
  const pinned = encoded.indexOf("@");
  if (pinned >= 0) {
    if (!PIN.test(encoded.slice(pinned + 1))) return "";
    encoded = encoded.slice(0, pinned);
  }
  return pathUnescape(encoded) ?? "";
}

function parentOf(
  value: string,
  document: string | null,
  unknown: () => never
): string | undefined {
  const words = value.match(STEP_WORD) ?? [];
  const [word] = words;
  if (word === undefined) return "";
  if (words.length > 1 || !word.startsWith("dispatch://")) return undefined;
  if (document === null) unknown();
  if (!word.startsWith(`${document}#b-`)) return "";
  const id = neededId(word);
  return id === "" ? undefined : id;
}

function standInCycle(tasks: readonly string[], parents: ReadonlyMap<string, string>): boolean {
  const isTask = new Set(tasks);
  const settled = new Set<string>();
  for (const start of tasks) {
    const walk = new Set<string>();
    for (let id: string | undefined = start; id !== undefined && !settled.has(id); ) {
      if (walk.has(id)) return true;
      walk.add(id);
      const above = parents.get(id);
      id = above !== undefined && isTask.has(above) ? above : undefined;
    }
    for (const id of walk) settled.add(id);
  }
  return false;
}

function planRefusal(
  blocks: readonly PlanBlock[],
  document: string | null,
  named: string,
  joinedSteps: boolean
): PlanRefusalCause | undefined {
  const held = new Set<string>();
  const parents = new Map<string, string>();
  const tasks: string[] = [];
  for (const block of blocks) {
    if (block.type !== TASK_BLOCK && block.type !== ROLE_BLOCK) continue;
    if (block.id === "") return "no-id";
    if (held.has(block.id)) return "id-on-two-blocks";
    held.add(block.id);
    if (block.type === ROLE_BLOCK) continue;
    if (!STEP_TASK_PATTERN.test(block.id)) return "task-id-form";
    const parent = parentOf(block.parent ?? "", document, () => {
      throw new Error(
        `${named} names no reference of its document, so whether task ${block.id}'s parent ${JSON.stringify(block.parent)} names a block of it, as Legion's daemon reads a parent (plan.ParentOf), is unknown`
      );
    });
    if (parent === undefined) return "unreadable-parent";
    if (parent !== "") parents.set(block.id, parent);
    if (parseSteps((block.steps ?? "").match(STEP_WORD) ?? [], joinedSteps) === undefined)
      return "malformed-steps";
    tasks.push(block.id);
  }
  return standInCycle(tasks, parents) ? "parent-cycle" : undefined;
}

export function storedPlanRefusal(
  plan: StoredText,
  joinedSteps: boolean
): PlanRefusalCause | undefined {
  return planRefusal(
    plan.planTasks.map((task) => ({
      id: task.id,
      type: TASK_BLOCK,
      steps: task.steps,
      parent: task.parent,
    })),
    plan.reference,
    `${plan.issue}'s ${plan.name} (${plan.artifact})`,
    joinedSteps
  );
}

export function hasJoinedSteps(plan: StoredText): boolean {
  return plan.planTasks.some((task) => (task.steps ?? "").includes("+"));
}
