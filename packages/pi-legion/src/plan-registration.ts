import type { ArtifactBlock } from "@legion/contracts";
import { ISSUE_KEY_PATTERN, parseCanonicalBlockReference } from "@legion/contracts/dispatch-block-ref";
import { STEP_TASK_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { LegionPlanRegisterRequest } from "@legion/contracts/legion-api";
import type { z } from "zod";

type PlanTask = NonNullable<z.input<typeof LegionPlanRegisterRequest>["tasks"]>[number];

type PlanTaskNames = {
  document: string;
  issue: string;
  runnable: ReadonlySet<string>;
  details: ReadonlySet<string>;
};

function taskReferences(
  value: string | undefined,
  field: "needs" | "attests",
  task: string,
  plan: PlanTaskNames
): string[] {
  if (value === undefined || value.trim() === "") return [];
  const local = new Set<string>();
  const outside = new Set<string>();
  for (const word of value.trim().split(/\s+/)) {
    const block = parseCanonicalBlockReference(word);
    const remote = /^dispatch:\/\/([^/#]+)(?:\/tasks\/default\/([^/#]+))?$/.exec(word);
    const issue = block?.issue ?? remote?.[1];
    const defaultTask = remote?.[2];
    if (
      field === "needs" &&
      issue !== undefined &&
      issue !== plan.issue &&
      ISSUE_KEY_PATTERN.test(issue) &&
      (defaultTask === undefined || STEP_TASK_PATTERN.test(defaultTask))
    ) {
      outside.add(word);
      continue;
    }
    const id = block?.issue === plan.issue && block.document === plan.document ? block.block : word;
    if (field === "needs" && plan.details.has(id)) continue;
    if (!plan.runnable.has(id)) {
      throw new Error(`task ${task} ${field} "${word}", which names no task of this plan`);
    }
    local.add(id);
  }
  return [...local, ...outside];
}

function taskDetails(
  tasks: ReadonlyMap<string, Record<string, string | undefined>>,
  parents: ReadonlyMap<string, string>
): Set<string> {
  const details = new Set<string>();
  const settled = new Set<string>();
  for (const id of tasks.keys()) {
    const chain = new Set<string>();
    for (
      let next: string | undefined = id;
      next !== undefined && !settled.has(next);
      next = parents.get(next)
    ) {
      if (chain.has(next)) throw new Error(`task ${next} has a parent cycle`);
      chain.add(next);
    }
    for (const child of [...chain].reverse()) {
      const parent = parents.get(child);
      if (parent !== undefined && (details.has(parent) || !tasks.get(parent)?.owner)) {
        details.add(child);
      }
      settled.add(child);
    }
  }
  return details;
}

export function authoredPlanTasks(
  blocks: readonly ArtifactBlock[] | undefined,
  issue: string,
  document: string
): PlanTask[] | undefined {
  if (!Array.isArray(blocks)) throw new Error("Dispatch returned the version without its typed blocks");
  const selected: readonly ArtifactBlock[] = blocks;
  const blockIds = new Set(selected.map(({ id }) => id));
  const tasks = new Map<string, Record<string, string | undefined>>();
  for (const { id, type, attributes } of selected) {
    if (type !== "plan_task") continue;
    if (tasks.has(id)) throw new Error(`task id ${id} appears more than once`);
    tasks.set(
      id,
      Object.fromEntries((attributes ?? []).map(({ name, value }) => [name, String(value)]))
    );
  }
  if ([...tasks.values()].every(({ role }) => role === undefined)) return undefined;

  const parents = new Map<string, string>();
  for (const [id, fields] of tasks) {
    const parent = fields.parent?.trim();
    if (!parent) continue;
    const reference = parseCanonicalBlockReference(parent);
    if (reference === undefined) throw new Error(`task ${id} needs one Dispatch block reference as parent`);
    if (reference.issue !== issue || reference.document !== document) continue;
    if (!blockIds.has(reference.block)) {
      throw new Error(`task ${id} names parent ${reference.block}, which is absent from the selected plan`);
    }
    if (tasks.has(reference.block)) parents.set(id, reference.block);
  }
  const details = taskDetails(tasks, parents);
  const runnable = new Set<string>();
  for (const [id, fields] of tasks) {
    const { role, steps, owner, merges, issue: childIssue } = fields;
    if (details.has(id)) {
      if (role !== undefined || steps?.trim() || owner || merges !== undefined || childIssue !== undefined) {
        throw new Error(`detail block ${id} cannot declare role, steps, owner, merges or issue`);
      }
    } else {
      if (!role?.trim() || steps?.trim() || owner) {
        throw new Error(`task ${id} needs one role without steps or owner`);
      }
      runnable.add(id);
    }
  }
  const plan = { issue, document, details, runnable };
  const workspaceSchema = LegionPlanRegisterRequest.shape.tasks.unwrap().element.shape.workspace;
  return [...tasks].flatMap(([id, fields]) => {
    const role = fields.role;
    if (details.has(id) || role === undefined) return [];
    const workspace = workspaceSchema.safeParse(fields.workspace);
    if (!workspace.success) {
      throw new Error(`task ${id} needs workspace to be issue, worktree or pod`);
    }
    const { agent, model, merges, needs, attests, pull_request: pullRequest, issue: childIssue } = fields;
    if (merges !== undefined && merges !== "true" && merges !== "false") {
      throw new Error(`task ${id} needs merges to be true or false`);
    }
    return [
      {
        id,
        role,
        needs: taskReferences(needs, "needs", id, plan),
        ...(agent ? { agent } : {}),
        ...(model ? { model } : {}),
        ...(attests === undefined ? {} : { attests: taskReferences(attests, "attests", id, plan) }),
        ...(workspace.data === undefined ? {} : { workspace: workspace.data }),
        ...(merges === undefined ? {} : { merges: merges === "true" }),
        ...(pullRequest ? { pullRequest } : {}),
        ...(childIssue === undefined ? {} : { issue: childIssue }),
      },
    ];
  });
}
