import { readFileSync } from "node:fs";
import { join } from "node:path";

export const receiptKinds = {
  "take-in": "take_in",
  takeover: "takeover",
  subset: "subset",
} as const;
export type Operation = keyof typeof receiptKinds;
export type Snapshot = "before" | "transition" | "end";
type Run = {
  project?: string;
  repo?: string;
  operation: Operation;
  enclosing: string;
  adopted: string;
  filed: string[];
  claimed: string[];
};
type Issue = {
  key: string;
  parent: string | null;
  status: string;
  children: Issue[] | null;
  created_by?: { id: string };
  plan_artifact_id?: string;
};
export type StepRecord = {
  id: string;
  issue: string;
  task: string;
  step: number;
  kind: string;
  role: string;
  agent: string;
  session: string;
  generation: number;
  attempt: number;
  started_at: string | null;
  ended_at: string | null;
  result: string;
  end_commit: string | null;
};
export type PlanDocument = { artifact_id: string; version: number };
export type Task = {
  task: string;
  document?: PlanDocument | null;
  needs?: string[] | null;
  steps: StepRecord[];
};
export type PlanBlock = { id: string; block_id: string; role: string | undefined };
export type Receipt = {
  kind?: string;
  operation: string;
  session: string;
  tree: string;
  issues?: string[];
  block_ids?: string[];
  generation?: number;
};
type IssueEvent = {
  issue_key: string;
  type: string;
  created_at: string;
  actor?: { id: string };
  payload?: {
    taken_in?: Receipt;
    status?: string;
    changed?: string[];
    artifact_id?: string | null;
    version?: number | null;
  };
};
export type DaemonIssue = {
  tree: string;
  phase?: string;
};
export type CloseRead = {
  issue: string;
  state: string;
  blockers: { rule: string; keys: string[]; count: number }[];
};
export type CheckRead = {
  block_id: string;
  issue_key: string;
  compared_nothing?: string;
  pass_stands?: { answer?: string; reason?: string };
};
type CheckResult = {
  id: string;
  issue_key: string;
  verdict: string;
  created_at: string;
  role?: string;
  commit_sha?: string;
  commit_stands?: { answer: string };
};
export type CheckBlock = {
  block_id: string;
  issue_key: string;
  results: CheckResult[];
  pass_stands?: { answer: string; results?: string[]; subjects?: { results?: string[] }[] };
};
export type Pull = {
  repository?: string;
  number: number;
  head_sha?: string;
  merged: boolean;
  head: string;
  base: string;
  commits?: string[];
  merge_commit_sha?: string;
  merged_at?: string | null;
};
export type WorkflowPull = {
  repository: string;
  number: number;
  head: string;
  merge?: string;
  state: string;
  base?: string;
};

type CaptureReader = {
  read: <T>(name: string, shape?: "object" | "array") => T;
  files: Map<string, unknown>;
};
export type Capture = CaptureReader & { run: Run };

export function requireEvidence(condition: unknown, problem: string): asserts condition {
  if (!condition) throw new Error(problem);
}

export function isText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

export function textList(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(isText);
}

export function openCapture(dir: string): Capture {
  const files = new Map<string, unknown>();
  function read<T>(name: string, shape: "object" | "array" = "object"): T {
    if (!files.has(name)) {
      let text: string;
      try {
        text = readFileSync(join(dir, name), "utf8");
      } catch (error) {
        const missing = (error as NodeJS.ErrnoException).code === "ENOENT";
        throw new Error(`${missing ? "missing" : "cannot read"} ${name}`);
      }
      try {
        files.set(name, JSON.parse(text));
      } catch {
        throw new Error(`invalid JSON in ${name}`);
      }
    }
    const data = files.get(name);
    requireEvidence(
      shape === "array"
        ? Array.isArray(data)
        : data && typeof data === "object" && !Array.isArray(data),
      `expected a JSON ${shape} in ${name}`
    );
    return data as T;
  }
  return { read, files, run: readRun(read) };
}

function readRun(read: CaptureReader["read"]): Run {
  const { project, repo, operation, adopted, enclosing, filed, claimed } =
    read<Partial<Run>>("run.json");
  requireEvidence(
    repo === undefined || (isText(repo) && /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo)),
    `run.json names the run's repository other than as owner/name: ${JSON.stringify(repo)}`
  );
  requireEvidence(
    operation === "take-in" || operation === "takeover" || operation === "subset",
    `unknown operation in run.json: ${JSON.stringify(operation)}`
  );
  requireEvidence(
    isText(adopted) && isText(enclosing) && adopted !== enclosing,
    "run.json needs distinct adopted and enclosing keys"
  );
  requireEvidence(
    textList(filed) &&
      filed.includes(adopted) &&
      filed.includes(enclosing) &&
      new Set(filed).size === filed.length &&
      filed.every((key) => /^[a-z0-9][a-z0-9_-]*$/i.test(key)),
    "run.json needs distinct filed keys including the adopted and enclosing keys"
  );
  if (operation === "subset") {
    requireEvidence(
      isText(project) && /^[a-z0-9]+$/i.test(project),
      "run.json needs a project for a subset"
    );
    requireEvidence(
      textList(claimed) && claimed.length > 0 && new Set(claimed).size === claimed.length,
      "run.json needs distinct claimed task IDs for a subset"
    );
    return { project, repo, operation, adopted, enclosing, filed, claimed };
  }
  return { repo, operation, adopted, enclosing, filed, claimed: [] };
}

export function issue(capture: Capture, snapshot: Snapshot, key: string): Issue {
  const name = `${snapshot}/${key}/issue.json`;
  const row = capture.read<Issue>(name);
  requireEvidence(row.key === key, `${name} does not identify ${key}`);
  return row;
}

export function issueEvents(capture: Capture, snapshot: Snapshot, key: string): IssueEvent[] {
  return capture.read<IssueEvent[]>(`${snapshot}/${key}/events.json`, "array");
}

export function issueTasks(capture: Capture, snapshot: Snapshot, key: string): Task[] {
  const name = `${snapshot}/${key}/steps.json`;
  const { issue: owner, tasks } = capture.read<{ issue: string; tasks: Task[] }>(name);
  requireEvidence(owner === key && Array.isArray(tasks), `${name} has no task list for ${key}`);
  requireEvidence(
    tasks.every((task) => isText(task?.task) && Array.isArray(task.steps)),
    `${name} has a task without an ID or step list`
  );
  return tasks;
}

export function records(capture: Capture, snapshot: Snapshot): StepRecord[] {
  return issueTasks(capture, snapshot, capture.run.adopted).flatMap((task) => task.steps);
}

export type WorkflowAttempt = {
  id: string;
  task: string;
  team_issue?: string;
  launches: { session?: string; agent_key?: string }[];
};

export type WorkflowRead = {
  issue: string;
  plan: { tasks: { id: string }[]; artifact_id?: string | null; version?: number | null } | null;
  attempts: WorkflowAttempt[];
};

// Dispatch's workflow read (GET /api/v2/issues/{key}/workflow): the plan in force and every attempt with its launches.
export function workflowRead(capture: Capture, snapshot: Snapshot, key: string): WorkflowRead {
  const name = `${snapshot}/${key}/workflow.json`;
  const read = capture.read<WorkflowRead>(name);
  const attempts = read.attempts ?? [];
  requireEvidence(
    read.issue === key &&
      (read.plan === null ||
        (Array.isArray(read.plan?.tasks) && read.plan.tasks.every((task) => isText(task?.id)))) &&
      Array.isArray(attempts) &&
      attempts.every(
        (attempt) =>
          isText(attempt?.id) &&
          isText(attempt.task) &&
          (attempt.launches === null || Array.isArray(attempt.launches))
      ),
    `${name} is not Dispatch's workflow read of ${key} with its plan's task IDs and its attempts`
  );
  return {
    issue: read.issue,
    plan: read.plan,
    attempts: attempts.map((attempt) => ({ ...attempt, launches: attempt.launches ?? [] })),
  };
}

// The tasks of the plan in force: the workflow read's plan names them. The steps read gives each task of the newest
// plan that plan's document, and a run-only row the document of the plan its run started under, so a generated row
// (generated/<role>/<generation>/<block_id>) can carry the same document. The plan's own rows are the rows with its
// document that are not generated; their tasks must be the plan's tasks exactly, once each, so two reads that disagree
// (a plan made between them) prove nothing.
export function planTasks(capture: Capture, snapshot: Snapshot, key: string): Task[] {
  const plan = workflowRead(capture, snapshot, key).plan;
  if (plan === null) return [];
  const selected = plan.tasks.map((task) => task.id);
  const held = issueTasks(capture, snapshot, key).filter(
    (task) =>
      !task.task.startsWith("generated/") &&
      task.document !== null &&
      task.document !== undefined &&
      task.document.artifact_id === plan.artifact_id &&
      task.document.version === plan.version
  );
  const ids = held.map((task) => task.task);
  requireEvidence(
    isText(plan.artifact_id) &&
      new Set(selected).size === selected.length &&
      new Set(ids).size === ids.length &&
      ids.length === selected.length &&
      ids.every((id) => selected.includes(id)),
    `${snapshot}/${key}: Dispatch's workflow read gives the plan ${plan.artifact_id}@${plan.version} the tasks [${selected}], and its steps read gives that document to [${ids}]`
  );
  return held;
}

export function planBlocks(capture: Capture, snapshot: Snapshot, key: string): PlanBlock[] {
  const name = `${snapshot}/${key}/plan-blocks.json`;
  const documents = capture.read<
    {
      artifact_id?: string;
      version?: number;
      blocks?: {
        id?: string;
        block_id?: string;
        type?: string;
        attributes?: { name?: string; value?: string }[] | null;
      }[];
    }[]
  >(name, "array");
  const held = new Set(
    planTasks(capture, snapshot, key).map(
      (task) => `${task.document?.artifact_id}@${task.document?.version}`
    )
  );
  requireEvidence(held.size > 0, `${snapshot}/${key}/steps.json holds no plan task`);
  const read = documents.filter((document) =>
    held.has(`${document.artifact_id}@${document.version}`)
  );
  requireEvidence(
    read.length === held.size && read.every((document) => Array.isArray(document.blocks)),
    `${name} lacks the blocks of plan document(s) [${[...held]}]`
  );
  const blocks = read.flatMap((document) =>
    (document.blocks ?? [])
      .filter((block) => block.type === "plan_task")
      .map((block) => ({
        id: block.id,
        block_id: block.block_id,
        role: (block.attributes ?? []).find((attribute) => attribute.name === "role")?.value,
      }))
  );
  requireEvidence(
    blocks.length > 0 && blocks.every((block) => isText(block.id) && isText(block.block_id)),
    `${name} has no plan_task block, or one without an id and block_id`
  );
  return blocks as PlanBlock[];
}

export function servingTask(
  capture: Capture,
  snapshot: Snapshot,
  key: string
): (task: string) => string {
  const ids = new Map(
    planBlocks(capture, snapshot, key).map((block) => [block.block_id, block.id])
  );
  return (task) => {
    const served = task.match(/^generated\/[a-z]+\/\d+\/(.+)$/)?.[1];
    return served === undefined ? task : (ids.get(served) ?? task);
  };
}

export function architectSessions(capture: Capture, snapshot: Snapshot, key: string): string[] {
  const name = `${snapshot}/architect-sessions.json`;
  const sessions = capture.read<Record<string, string[]>>(name)[key];
  requireEvidence(textList(sessions), `${name} has no architect session list for ${key}`);
  return sessions;
}

export function daemonIssues(
  capture: Capture,
  snapshot: "transition" | "end"
): Record<string, DaemonIssue> {
  const name = `${snapshot}/state.json`;
  const { issues } = capture.read<{ issues: Record<string, DaemonIssue> }>(name);
  requireEvidence(
    issues && typeof issues === "object" && !Array.isArray(issues),
    `${name} has no issue map`
  );
  return issues;
}

export function closeRead(capture: Capture, snapshot: Snapshot, key: string): CloseRead {
  const name = `${snapshot}/${key}/close.json`;
  const read = capture.read<CloseRead>(name);
  requireEvidence(
    read.issue === key &&
      (read.state === "open" || read.state === "closed") &&
      Array.isArray(read.blockers) &&
      read.blockers.every((blocker) => isText(blocker?.rule) && textList(blocker.keys)),
    `${name} is no close read of ${key}`
  );
  return read;
}

export function checksRead(capture: Capture, snapshot: Snapshot, key: string): CheckRead[] {
  const name = `${snapshot}/${key}/checks.json`;
  const {
    issue: owner,
    items,
    total,
  } = capture.read<{
    issue: string;
    items: CheckRead[];
    total: number;
  }>(name);
  requireEvidence(
    owner === key &&
      Array.isArray(items) &&
      items.length === total &&
      items.every((check) => isText(check?.block_id)),
    `${name} is no whole checks read of ${key}`
  );
  return items;
}

export function workflowPulls(capture: Capture, snapshot: Snapshot, key: string): WorkflowPull[] {
  const name = `${snapshot}/${key}/workflow.json`;
  const { issue: owner, pull_requests: pulls } = capture.read<{
    issue?: string;
    pull_requests?: WorkflowPull[] | null;
  }>(name);
  requireEvidence(
    (owner === undefined || owner === key) &&
      (pulls === undefined ||
        pulls === null ||
        (Array.isArray(pulls) &&
          pulls.every(
            (pull) => Number.isInteger(pull?.number) && isText(pull.head) && isText(pull.state)
          ))),
    `${name} is no workflow read of ${key}`
  );
  return pulls ?? [];
}

export function timestamp(value: string | null | undefined, where: string): bigint {
  const fraction = value?.match(
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.(\d{1,9}))?(?:Z|[+-]\d\d:\d\d)$/
  );
  const millis = Date.parse(value ?? "");
  requireEvidence(fraction && Number.isFinite(millis), `${where} has no valid timestamp`);
  return BigInt(millis) * 1_000_000n + BigInt((fraction[1] ?? "").padEnd(9, "0").slice(3));
}

export function operationReceipts(capture: Capture, snapshot: Snapshot) {
  const { adopted, operation } = capture.run;
  if (operation === "subset") {
    return capture.read<{ issue_key: string; created_at: string; receipt: Receipt }[]>(
      `${snapshot}/subset-receipts.json`,
      "array"
    );
  }
  return issueEvents(capture, snapshot, adopted).flatMap((event) => {
    const receipt = event.payload?.taken_in;
    return event.type === "issue.updated" && receipt?.kind === receiptKinds[operation]
      ? [{ issue_key: event.issue_key, created_at: event.created_at, receipt }]
      : [];
  });
}
