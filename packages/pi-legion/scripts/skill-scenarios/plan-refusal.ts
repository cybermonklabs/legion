/**
 * Why Legion's daemon refuses a whole plan, as `plan.FromBlocks`
 * (packages/daemon/internal/plan/blocks.go) refuses one: the rig's copy of each early return of
 * FromBlocks, read over a plan's typed blocks in document order, which the owner-cases scorer
 * counts as a run that wrote no plan (owner-cases.ts refusedPlans). Each cause and its order are
 * FromBlocks's: for each `plan_task` or `plan_role` block, no id, then an id an earlier such block
 * holds, then, for a task block alone, an id outside the task form (`steprecord.TaskIDHolds`), a
 * `parent` that `ParentOf` cannot read and a `steps` word outside `ParseSteps`'s grammar. Once
 * every block is read, placement cycles take precedence over malformed citations on tasks
 * Legion carries out.
 *
 * packages/contracts/fixtures/whole-plan-refusals.json holds plans, each with the cause FromBlocks
 * refuses it for, or none, which TestFromBlocksHoldsTheRigsPlanRefusals
 * (packages/daemon/internal/plan/rig_refusals_test.go) holds FromBlocks to. That Go test also
 * counts the refusing returns of FromBlocks's own body against the causes the table names, so a
 * refusing return that body gains fails it until the table names its cause, which this copy must
 * check too.
 *
 * The step grammar has its one home here: STEP_WORD and parseSteps read a task's `steps` for
 * `malformed-steps`, both scorers' role credit (owner-walk.ts planTaskBlocks) and attestRule's
 * keys. Each caller passes one recorded joinedSteps value to both credit and refusal accounting.
 * Current Go's FromBlocks parses a `+`-joined word (plan.Supported, not FromBlocks, refuses the
 * join at registration): the grammar of joinedSteps true.
 */
import { STEP_TASK_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { DISPATCH_KEY_PATTERN } from "@legion/contracts/legion-roles";
import type { StoredText } from "./plan-tasks";
import type { PlanRefusalCause } from "./scored-runs-contracts";

/** The two types of block a plan holds (plan.TaskBlockType, plan.RoleBlockType). FromBlocks skips
 * every other block. */
const TASK_BLOCK = "plan_task";
const ROLE_BLOCK = "plan_role";

export interface PlanBlock {
  readonly id: string;
  readonly type: string;
  readonly steps?: string | null;
  readonly parent?: string | null;
  readonly serves?: string | undefined;
  readonly owner?: string | undefined;
}

/** A word of `steps` as plan.ParseSteps's strings.Fields cuts one, and of `parent` as
 * plan.ParentOf's does: a run of characters outside Unicode White_Space, which is the set Go's
 * unicode.IsSpace reports. It differs from JavaScript's `\s` on U+0085 and U+FEFF
 * (packages/contracts/src/go-blank.ts). */
export const STEP_WORD = /\P{White_Space}+/gu;
/** A role of a step and its key (plan.nameWord). */
export const NAME_WORD = /^[a-z][a-z0-9-]*$/;
/** The pin `@v<N>` of a reference (plan.pin). */
const PIN = /^v[1-9][0-9]*$/;

/** One role of a task's step word: its role, its agent key ("" for a fresh agent), and the word's
 * index. Joined parts keep the same index, so none is a step after another part of its own word. */
export interface PlanStep {
  readonly role: string;
  readonly key: string;
  readonly word: number;
}
/** Reads the label's grammar: a role or role:key, or, where joinedSteps is present, those parts
 * joined with `+`. Every role and key must be a NAME_WORD. Any malformed part refuses all words.
 * Callers must supply the label's recorded capability, never infer absence from a missing field. */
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

/** url.PathUnescape of `encoded`: each percent escape, `%` and two hexadecimal digits, decoded to
 * its byte, the bytes read as UTF-8; undefined where a `%` starts no escape, which PathUnescape
 * refuses. A byte that reads as no UTF-8 is read as U+FFFD, which no task id holds, so a parent it
 * names stays a block no task block holds, as in Go. */
function pathUnescape(encoded: string): string | undefined {
  // split keeps each escape it cuts at, so the escapes are the odd parts and the rest the even.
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

/** The id a reference names (plan.neededID): what follows its last `#b-`, its pin (PIN) cut off,
 * percent-decoded (pathUnescape); the word itself where it holds no `#b-`; "" for a malformed pin
 * or an escape that does not decode. */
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

/** The citation grammar of plan.ParseRequirementRef, which does not resolve the target. */
function holdsRequirementRef(word: string): boolean {
  const fragment = word.indexOf("#b-");
  if (fragment < 0 || !word.startsWith("dispatch://") || neededId(word) === "") return false;
  const document = word.slice("dispatch://".length, fragment);
  const slash = document.indexOf("/");
  if (slash < 0 || !DISPATCH_KEY_PATTERN.test(document.slice(0, slash))) return false;
  const path = document.slice(slash);
  if (path !== "/spec" && !/^\/artifact\/[^/?#@]+$/.test(path)) return false;

  const pinned = word.lastIndexOf("@");
  if (pinned < 0) return true;
  const pin = word.slice(pinned + 1);
  // Go's strconv.Atoi also refuses a version beyond the daemon's signed 64-bit int.
  return PIN.test(pin) && (pin.length < 20 || (pin.length === 20 && pin <= "v9223372036854775807"));
}

/** What plan.ParentOf reads of a task block's `parent` value against `document`, the plan's
 * document as a reference to one of its blocks names it (FromBlocks's `document`): "" for a value
 * of no word, or for one reference that names no block of `document`; the id of the block of
 * `document` that one reference names; undefined where ParentOf errs, for a value that is not one
 * `dispatch://` reference or that names a block of `document` by an id that does not decode.
 * `document` null is a document whose reference the record does not hold: a value that needs it
 * calls `unknown`, which throws. */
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

/** As in plan.Places, a child of an owned task runs unless that task is itself an element. */
function taskPlaces(
  tasks: ReadonlyMap<string, PlanBlock>,
  parents: ReadonlyMap<string, string>
): ReadonlyMap<string, "visiting" | "task" | "element"> | undefined {
  const places = new Map<string, "visiting" | "task" | "element">();
  for (const start of tasks.keys()) {
    if (places.has(start)) continue;
    const chain: string[] = [];
    let id: string | undefined = start;
    let place: "task" | "element" = "task";
    while (id !== undefined && tasks.has(id)) {
      const seen = places.get(id);
      if (seen === "visiting") return undefined;
      if (seen !== undefined) {
        place = seen;
        break;
      }
      places.set(id, "visiting");
      chain.push(id);
      id = parents.get(id);
    }
    for (const task of chain.reverse()) {
      const parent = id === undefined ? undefined : tasks.get(id);
      if (parent !== undefined && !parent.owner) place = "element";
      places.set(task, place);
      id = task;
    }
  }
  return places;
}

/**
 * The cause for which FromBlocks refuses the plan whose typed blocks are `blocks`, in document
 * order, read against `document` (parentOf), the first it meets; undefined for a plan it takes.
 * Where a task block's `parent` is one `dispatch://` reference and `document` is null, whether
 * that reference names a block of the plan's document is unknown, so it throws an error that
 * names `named`, the block and its parent, rather than guess.
 */
function planRefusal(
  blocks: readonly PlanBlock[],
  document: string | null,
  named: string,
  joinedSteps: boolean
): PlanRefusalCause | undefined {
  const held = new Set<string>();
  const parents = new Map<string, string>();
  const tasks = new Map<string, PlanBlock>();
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
    tasks.set(block.id, block);
  }
  const places = taskPlaces(tasks, parents);
  if (places === undefined) return "parent-cycle";
  for (const [id, task] of tasks) {
    if (
      places.get(id) !== "element" &&
      task.serves?.match(STEP_WORD)?.some((word) => !holdsRequirementRef(word))
    ) {
      return "malformed-serves";
    }
  }
  return undefined;
}

/** The cause for which FromBlocks refuses `plan`, a document's stored state (StoredText), read
 * from its task blocks (`planTasks`) against its `reference` (planRefusal); undefined for a plan it
 * takes. The record holds a document's `plan_task` blocks alone: no Dispatch build a case was served
 * by creates a `plan_role` block (pmdoc/schema/blocks.json creates it only from its `creatable_since`,
 * above every such build's version), so the case's parser stores no text that holds one. */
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
      serves: task.serves,
      owner: task.owner,
    })),
    plan.reference,
    `${plan.issue}'s ${plan.name} (${plan.artifact})`,
    joinedSteps
  );
}

/** Whether canonical steps hold a joined word, regardless of whether its parts are valid. */
export function hasJoinedSteps(plan: StoredText): boolean {
  return plan.planTasks.some((task) => (task.steps ?? "").includes("+"));
}
