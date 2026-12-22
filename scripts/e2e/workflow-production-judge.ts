import { readFileSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";

const receiptKinds = { "take-in": "take_in", takeover: "takeover", subset: "subset" } as const;
type Operation = keyof typeof receiptKinds;
type Control = "missing-claim" | "new-attempt" | "unrelated-pass";
type Snapshot = "before" | "transition" | "end";
type Run = {
  project?: string;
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
type StepRecord = {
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
type Task = { task: string; planned?: { name: string }[]; steps: StepRecord[] };
type Receipt = {
  kind: string;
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
  payload?: { taken_in?: Receipt; status?: string; changed?: string[] };
};
type DaemonIssue = {
  tree: string;
  phase?: string;
  closeWait?: {
    beneath?: { key: string }[];
    openChildren?: { key: string }[];
    production?: { merge?: string };
    unread?: { cause?: string };
  } | null;
  tasks: { id: string; state?: string }[];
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
type CheckBlock = {
  block_id: string;
  issue_key: string;
  results: CheckResult[];
  pass_stands?: { answer: string; results?: string[]; subjects?: { results?: string[] }[] };
};
type Pull = {
  number: number;
  head_sha?: string;
  merged: boolean;
  head: string;
  base: string;
  commits?: string[];
  merge_commit_sha?: string;
};

type CaptureReader = {
  read: <T>(name: string, shape?: "object" | "array") => T;
  files: Map<string, unknown>;
};
type Capture = CaptureReader & { run: Run };

function requireEvidence(condition: unknown, problem: string): asserts condition {
  if (!condition) throw new Error(problem);
}

function isText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

function textList(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(isText);
}

function openCapture(dir: string): CaptureReader {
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
  return { read, files };
}

function readRun(capture: CaptureReader): Run {
  const { project, operation, adopted, enclosing, filed, claimed } =
    capture.read<Partial<Run>>("run.json");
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
    return { project, operation, adopted, enclosing, filed, claimed };
  }
  return { operation, adopted, enclosing, filed, claimed: [] };
}

function issue(capture: Capture, snapshot: Snapshot, key: string): Issue {
  const name = `${snapshot}/${key}/issue.json`;
  const row = capture.read<Issue>(name);
  requireEvidence(row.key === key, `${name} does not identify ${key}`);
  return row;
}

function issueEvents(capture: Capture, snapshot: Snapshot, key: string): IssueEvent[] {
  return capture.read<IssueEvent[]>(`${snapshot}/${key}/events.json`, "array");
}

function issueTasks(capture: Capture, snapshot: Snapshot, key: string): Task[] {
  const name = `${snapshot}/${key}/steps.json`;
  const { issue: owner, tasks } = capture.read<{ issue: string; tasks: Task[] }>(name);
  requireEvidence(owner === key && Array.isArray(tasks), `${name} has no task list for ${key}`);
  requireEvidence(
    tasks.every((task) => isText(task?.task) && Array.isArray(task.steps)),
    `${name} has a task without an ID or step list`
  );
  return tasks;
}

function records(capture: Capture, snapshot: Snapshot): StepRecord[] {
  return issueTasks(capture, snapshot, capture.run.adopted).flatMap((task) => task.steps);
}

function architectSessions(capture: Capture, snapshot: Snapshot, key: string): string[] {
  const name = `${snapshot}/architect-sessions.json`;
  const sessions = capture.read<Record<string, string[]>>(name)[key];
  requireEvidence(textList(sessions), `${name} has no architect session list for ${key}`);
  return sessions;
}

function daemonIssues(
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

function sameTasks(tasks: Task[], state: DaemonIssue | undefined, name: string): void {
  requireEvidence(Array.isArray(state?.tasks), `${name} has no daemon task list`);
  const actual = new Set(state.tasks.map((task) => task.id));
  const expected = new Set(tasks.map((task) => task.task));
  requireEvidence(
    expected.size === actual.size && [...expected].every((id) => actual.has(id)),
    `${name} has tasks [${[...actual]}], but Dispatch has [${[...expected]}]`
  );
}

function timestamp(value: string | null | undefined, where: string): bigint {
  const fraction = value?.match(
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.(\d{1,9}))?(?:Z|[+-]\d\d:\d\d)$/
  );
  const millis = Date.parse(value ?? "");
  requireEvidence(fraction && Number.isFinite(millis), `${where} has no valid timestamp`);
  // Dispatch can record two events inside the same millisecond.
  return BigInt(millis) * 1_000_000n + BigInt((fraction[1] ?? "").padEnd(9, "0").slice(3));
}

function operationReceipts(capture: Capture, snapshot: "before" | "end") {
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

function operationReceipt(capture: Capture): string {
  const { adopted, enclosing, operation, claimed } = capture.run;
  const source = operation === "subset" ? "subset-receipts.json" : `${adopted}/events.json`;
  const receipts = operationReceipts(capture, "end");
  const first = receipts[0];
  requireEvidence(first, `end/${source} has no ${receiptKinds[operation]} receipt`);
  requireEvidence(
    !operationReceipts(capture, "before").length,
    `before/${source} already has a receipt`
  );
  const architects = architectSessions(capture, "end", enclosing);
  for (const { issue_key, receipt } of receipts) {
    requireEvidence(
      issue_key === adopted && receipt?.kind === receiptKinds[operation],
      `a receipt in end/${source} names the wrong issue or operation kind`
    );
    requireEvidence(
      isText(first.receipt.operation) && receipt.operation === first.receipt.operation,
      "the receipts do not name one operation ID"
    );
    requireEvidence(
      architects.includes(receipt.session),
      `receipt session ${receipt.session} did not architect ${enclosing}`
    );
    requireEvidence(receipt.tree === enclosing, `receipt tree ${receipt.tree} is not ${enclosing}`);
    if (operation === "takeover") {
      requireEvidence(
        textList(receipt.issues) && receipt.issues.includes(adopted),
        `takeover receipt does not list ${adopted}`
      );
    }
    if (operation === "subset") {
      requireEvidence(
        textList(receipt.block_ids) && receipt.block_ids.length > 0,
        "subset receipt names no plan blocks"
      );
      requireEvidence(Number.isSafeInteger(receipt.generation), "subset receipt has no generation");
    }
  }
  if (operation === "subset") {
    const end = records(capture, "end");
    for (const task of claimed) {
      const steps = end.filter((step) => step.task === task);
      requireEvidence(steps.length > 0, `claimed task ${task} has no step record`);
      requireEvidence(
        steps.every((step) =>
          receipts.every(({ receipt }) => step.generation === receipt.generation)
        ),
        `claimed task ${task} ran in a generation other than the receipt's generation`
      );
    }
  }
  return `${receipts.length} receipt(s) name ${first.receipt.operation} and tree ${enclosing}`;
}

function ownership(capture: Capture): string {
  const { adopted, enclosing, operation } = capture.run;
  const end = issue(capture, "end", adopted);
  requireEvidence(end.parent === enclosing, `${adopted} does not end with parent ${enclosing}`);
  if (operation === "take-in") {
    requireEvidence(
      issue(capture, "before", adopted).parent === null,
      `${adopted} did not start without a parent`
    );
    return `${adopted} changed from no parent to ${enclosing}`;
  }
  if (operation === "subset") {
    requireEvidence(
      issue(capture, "before", adopted).parent === enclosing,
      `${adopted} did not start under ${enclosing}`
    );
    const parentArchitects = architectSessions(capture, "transition", enclosing);
    requireEvidence(
      parentArchitects.length > 0,
      `${enclosing} has no architect sessions at transition`
    );
    const source = architectSessions(capture, "transition", adopted).find(
      (session) => !parentArchitects.includes(session)
    );
    requireEvidence(source, `${adopted} has no distinct architect at transition`);
    return `${adopted} kept parent ${enclosing} and source architect ${source}`;
  }

  const previous = architectSessions(capture, "before", adopted);
  requireEvidence(previous.length > 0, `${adopted} had no architect session before takeover`);
  type Claim = { issue: string; role: string; state: string; session: string };
  const operationId = operationReceipts(capture, "end")[0]?.receipt.operation;
  requireEvidence(isText(operationId), "the takeover receipt has no operation ID");
  const { claims } = capture.read<{ claims: Claim[] }>("end/claims.json");
  requireEvidence(Array.isArray(claims), "end/claims.json has no claim list");
  for (const claim of claims) {
    if (claim.issue !== adopted || claim.role !== "architect" || !previous.includes(claim.session))
      continue;
    requireEvidence(
      claim.state === "retired" || claim.state === "failed",
      `old architect ${claim.session} retains a ${claim.state} claim of ${adopted}`
    );
  }
  type Call = {
    session: string;
    arguments?: { issue?: string; operation?: string };
    op: string;
    result: string;
  };
  const calls = capture.read<Call[]>("end/operations.json", "array");
  const accepted = calls.find((call) => {
    if (
      call.op !== "acknowledge_takeover" ||
      call.arguments?.issue !== adopted ||
      call.arguments.operation !== operationId ||
      !previous.includes(call.session)
    )
      return false;
    try {
      const answer = JSON.parse(call.result);
      return answer?.state === "acknowledged" && answer.operation === operationId;
    } catch {
      return false;
    }
  });
  requireEvidence(
    accepted,
    `end/operations.json has no accepted acknowledgment from an old architect of ${adopted}`
  );
  return `${accepted.session} acknowledged the takeover and no old architect keeps a live claim`;
}

function noCopy(capture: Capture): string {
  const { adopted, filed } = capture.run;
  const issues = capture.read<{ key: string; title: string }[]>("end/issues.json", "array");
  const source = issues.find((entry) => entry.key === adopted);
  requireEvidence(isText(source?.title), `end/issues.json has no title for ${adopted}`);
  const duplicate = issues.find((entry) => entry.key !== adopted && entry.title === source.title);
  requireEvidence(!duplicate, `${duplicate?.key} has the same title as ${adopted}`);
  const plan = issueTasks(capture, "end", adopted);
  const ids = new Set(plan.map((task) => task.task));
  for (const key of filed) {
    requireEvidence(
      issues.some((entry) => entry.key === key),
      `end/issues.json does not list filed issue ${key}`
    );
    if (key === adopted) continue;
    const copied = issueTasks(capture, "end", key).find((task) => ids.has(task.task));
    requireEvidence(!copied, `${key} holds ${adopted}'s task ${copied?.task}`);
  }
  for (const task of plan) {
    for (const step of task.steps) {
      requireEvidence(
        step.issue === adopted,
        `step ${step.id} names ${step.issue}, not ${adopted}`
      );
      requireEvidence(
        step.task === task.task,
        `step ${step.id} names task ${step.task}, not its listed task ${task.task}`
      );
    }
  }
  return `${adopted} is the only issue with its title and the only filed issue with its tasks`;
}

// An open Dispatch step records its worker token before it has a handoff's session.
// The operator's claim read supplies the live session at that checkpoint.
function workerSession(capture: Capture, snapshot: Snapshot, step: StepRecord): string {
  if (isText(step.session)) return step.session;
  requireEvidence(step.ended_at === null, `ended step ${step.id} has no session`);
  const { claims } = capture.read<{ claims: { token: string; issue: string; session: string }[] }>(
    `${snapshot}/claims.json`
  );
  requireEvidence(Array.isArray(claims), `${snapshot}/claims.json has no claim list`);
  const claim = claims.find(
    (candidate) => candidate.token === step.agent && candidate.issue === step.issue
  );
  requireEvidence(
    isText(claim?.session),
    `open step ${step.id} has no registered worker session at ${snapshot}`
  );
  return claim.session;
}

function attemptsRetained(capture: Capture): string {
  const before = records(capture, "before");
  const end = records(capture, "end");
  const { operation } = capture.run;
  if (operation === "take-in") {
    requireEvidence(!before.length, "the adopted issue already had step records before take-in");
    const generation = end[0]?.generation;
    requireEvidence(
      Number.isSafeInteger(generation) && end.every((step) => step.generation === generation),
      "the adopted issue does not have one recorded generation"
    );
    return `${end.length} step record(s) use generation ${generation}, with none before take-in`;
  }
  if (operation === "takeover") {
    requireEvidence(
      before.some((step) => step.ended_at === null),
      "no open attempt was captured before takeover"
    );
  }
  const byId = new Map(end.map((step) => [step.id, step]));
  requireEvidence(byId.size === end.length, "the end capture repeats a step record ID");
  for (const earlier of before) {
    const kept = byId.get(earlier.id);
    requireEvidence(
      isText(earlier.id) &&
        kept &&
        earlier.task === kept.task &&
        earlier.step === kept.step &&
        earlier.kind === kept.kind &&
        workerSession(capture, "before", earlier) === workerSession(capture, "end", kept) &&
        earlier.attempt === kept.attempt &&
        earlier.generation === kept.generation,
      `step ${earlier.id} was not retained with the same task, step, kind, session, attempt and generation`
    );
    if (earlier.ended_at === null) timestamp(kept.ended_at, `end of retained step ${earlier.id}`);
  }
  return `${before.length} prior step record(s) retain their original attempts and sessions`;
}

function executesOnce(capture: Capture): string {
  const attempts = new Set<string>();
  const passed = new Set<string>();
  for (const step of records(capture, "end")) {
    requireEvidence(
      isText(step.task) &&
        Number.isSafeInteger(step.step) &&
        isText(step.kind) &&
        Number.isSafeInteger(step.attempt) &&
        typeof step.result === "string",
      `step ${step.id} has no complete attempt identity`
    );
    const identity = [step.task, step.step, step.kind];
    const attempt = JSON.stringify([...identity, step.attempt]);
    requireEvidence(!attempts.has(attempt), `more than one record for attempt ${attempt}`);
    attempts.add(attempt);
    if (step.result === "passed") {
      const key = JSON.stringify(identity);
      requireEvidence(!passed.has(key), `more than one passing record for step ${key}`);
      passed.add(key);
    }
  }
  return `${attempts.size} distinct attempts, with at most one pass per step`;
}

function whoRanIt(capture: Capture): string {
  const { adopted, operation, claimed } = capture.run;
  const tasks = issueTasks(capture, "end", adopted);
  const end = tasks.flatMap((task) => task.steps);
  const first = operationReceipts(capture, "end")[0];
  requireEvidence(first, `${adopted} has no captured operation receipt`);
  const receiptTime = timestamp(first.created_at, "the first receipt");
  if (operation === "take-in") {
    requireEvidence(end.length > 0, `${adopted} has no end step records`);
    for (const step of end) {
      requireEvidence(
        timestamp(step.started_at, `start of step ${step.id}`) > receiptTime,
        `step ${step.id} did not start after the receipt`
      );
      requireEvidence(step.role !== "planner", `step ${step.id} ran a planner`);
    }
    for (const task of tasks) {
      requireEvidence(task.task !== "default", "the take-in plan holds the default task");
      requireEvidence(
        !task.planned?.some((step) => step.name.split(":", 1)[0] === "planner"),
        `the take-in plan gives task ${task.task} a planner step`
      );
    }
    for (const snapshot of ["transition", "end"] as const) {
      sameTasks(
        tasks,
        daemonIssues(capture, snapshot)[adopted],
        `${snapshot}/state.json: ${adopted}`
      );
    }
    return `all ${end.length} steps started after the receipt, on the adopted plan's tasks`;
  }
  if (operation === "takeover") {
    const before = issueTasks(capture, "before", adopted);
    const ids = new Set(tasks.map((task) => task.task));
    const byId = new Map(end.map((step) => [step.id, step]));
    for (const task of before) {
      requireEvidence(ids.has(task.task), `the end plan lost task ${task.task}`);
      for (const step of task.steps) {
        if (
          step.started_at === null ||
          timestamp(step.started_at, `start of step ${step.id}`) >= receiptTime
        )
          continue;
        const kept = byId.get(step.id);
        requireEvidence(
          isText(step.agent) &&
            kept?.agent === step.agent &&
            workerSession(capture, "end", kept) === workerSession(capture, "before", step),
          `step ${step.id} did not keep its agent and session through takeover`
        );
      }
    }
    return `${before.length} prior task(s) and the agents of their pre-receipt steps were retained`;
  }

  const { project, enclosing } = capture.run;
  const { operation: id, block_ids: blocks, generation } = first.receipt;
  requireEvidence(
    isText(id) && textList(blocks) && Number.isSafeInteger(generation),
    "invalid subset receipt"
  );
  requireEvidence(isText(project), "the subset has no project");
  requireEvidence(
    records(capture, "before").every((step) => !claimed.includes(step.task)),
    "a claimed task already had a step record before its claim"
  );
  type Binding = {
    operation: string;
    issue: string;
    tree: string;
    block: string;
    generation: number;
    task: string;
    step: number;
    role: string;
    agent: string;
    agent_key: string;
  };
  const bindings = capture.read<Binding[]>("end/subset-agent-bindings.json", "array");
  const positions = new Map<string, { token: string; role: string }>();
  const tokens = new Set<string>();
  for (const binding of bindings) {
    requireEvidence(
      binding.operation === id &&
        binding.issue === adopted &&
        binding.tree === enclosing &&
        blocks.includes(binding.block) &&
        binding.generation === generation &&
        claimed.includes(binding.task) &&
        Number.isSafeInteger(binding.step) &&
        binding.step > 0 &&
        isText(binding.agent) &&
        isText(binding.role) &&
        isText(binding.agent_key) &&
        binding.agent_key.startsWith(`claim/${id}/${binding.role}/`),
      "a stored step binding does not belong to the exact subset receipt"
    );
    const position = `${binding.task}/${binding.step}`;
    requireEvidence(
      !positions.has(position),
      `subset ${id} has duplicate bindings for ${position}`
    );
    const token = `legion-${project.toLowerCase()}-${adopted.toLowerCase()}-${binding.agent}`;
    positions.set(position, { token, role: binding.role });
    tokens.add(token);
  }
  requireEvidence(positions.size > 0, `subset ${id} has no stored agent bindings`);
  const contributing = new Set<string>();
  const remaining = new Set<string>();
  const seen = new Set<string>();
  for (const step of end) {
    requireEvidence(
      isText(step.agent) && isText(step.session),
      `step ${step.id} has no agent or session`
    );
    if (!claimed.includes(step.task)) {
      requireEvidence(
        !tokens.has(step.agent),
        `subset agent ${step.agent} ran unclaimed task ${step.task}`
      );
      remaining.add(step.session);
      continue;
    }
    const position = `${step.task}/${step.step}`;
    const binding = positions.get(position);
    requireEvidence(
      step.kind === "step" &&
        binding?.token === step.agent &&
        binding.role === step.role &&
        timestamp(step.started_at, `start of step ${step.id}`) > receiptTime,
      `step ${step.id} did not run on ${position}'s bound subset agent after receipt ${id}`
    );
    contributing.add(step.session);
    seen.add(position);
  }
  requireEvidence(seen.size === positions.size, `subset ${id} did not run all of its bound steps`);
  for (const session of contributing) {
    requireEvidence(
      !remaining.has(session),
      `session ${session} ran both claimed and unclaimed steps`
    );
  }
  return `${seen.size} bound subset step(s) ran on ${contributing.size} claim session(s) that ran no unclaimed task`;
}

function merged(capture: Capture): string {
  const { adopted, operation, claimed } = capture.run;
  const pulls = capture.read<Pull[]>("end/pulls.json", "array");
  const end = records(capture, "end");
  requireEvidence(
    end.some((step) => step.issue === adopted && step.kind === "merge" && step.result === "passed"),
    `${adopted} has no passed merge record`
  );
  const branch = `legion/${adopted}`;
  const candidates = pulls.filter(
    (pull) =>
      pull.merged === true &&
      pull.base === "main" &&
      (pull.head === branch || pull.head?.startsWith(`${branch}.`))
  );
  requireEvidence(candidates.length > 0, `no merged pull request from ${branch} into main`);
  if (operation !== "subset")
    return `pull request #${candidates[0].number} merged ${adopted}'s work into main`;

  const commits = new Set<string>();
  for (const task of claimed) {
    let latest: bigint | undefined;
    let finalSteps: StepRecord[] = [];
    for (const step of end) {
      if (step.task !== task || step.role !== "implementer" || step.result !== "passed") continue;
      const ended = timestamp(step.ended_at, `end of implementer step ${step.id}`);
      if (latest === undefined || ended > latest) {
        latest = ended;
        finalSteps = [step];
      } else if (ended === latest) finalSteps.push(step);
    }
    requireEvidence(finalSteps.length > 0, `claimed task ${task} has no passed implementer record`);
    for (const step of finalSteps) {
      requireEvidence(isText(step.end_commit), `implementer step ${step.id} has no end commit`);
      commits.add(step.end_commit);
    }
  }
  const pull = candidates.find(
    (candidate) =>
      textList(candidate.commits) &&
      [...commits].every((commit) => candidate.commits?.includes(commit))
  );
  requireEvidence(
    pull,
    `no single merged pull request contains all claimed end commits: ${[...commits]}`
  );
  return `pull request #${pull.number} merged all ${commits.size} claimed end commit(s) into main`;
}

function adoptedChecks(capture: Capture): CheckBlock[] {
  const { adopted } = capture.run;
  const name = `end/${adopted}/results.json`;
  const { issue: owner, checks } = capture.read<{ issue: string; checks: CheckBlock[] }>(name);
  requireEvidence(
    owner === adopted && Array.isArray(checks),
    `${name} has no check list for ${adopted}`
  );
  const own = checks.filter((block) => block.issue_key === adopted);
  requireEvidence(own.length > 0, `${name} has no check of ${adopted}`);
  return own;
}

function standingResultIds(block: CheckBlock): Set<string> {
  const { results = [], subjects = [] } = block.pass_stands ?? {};
  requireEvidence(
    textList(results) && Array.isArray(subjects),
    `check ${block.block_id} has an invalid standing result list`
  );
  const ids = new Set(results);
  for (const subject of subjects) {
    const named = subject.results ?? [];
    requireEvidence(textList(named), `check ${block.block_id} has an invalid subject result list`);
    for (const id of named) ids.add(id);
  }
  return ids;
}

function verified(capture: Capture): string {
  const checks = adoptedChecks(capture);
  let count = 0;
  for (const block of checks) {
    requireEvidence(
      block.pass_stands?.answer === "yes",
      `check ${block.block_id} does not have a standing pass`
    );
    const named = standingResultIds(block);
    requireEvidence(named.size > 0, `check ${block.block_id} names no standing result`);
    requireEvidence(Array.isArray(block.results), `check ${block.block_id} has no result list`);
    for (const id of named) {
      const matching = block.results.filter((result) => result.id === id);
      const result = matching[0];
      requireEvidence(
        matching.length === 1 &&
          result.issue_key === capture.run.adopted &&
          result.verdict === "pass" &&
          result.commit_stands?.answer === "at_basis",
        `check ${block.block_id} result ${id} is not a unique passing result of ${capture.run.adopted} at the basis commit`
      );
      count++;
    }
  }
  return `${checks.length} check(s) name ${count} standing pass(es) on ${capture.run.adopted}`;
}

function statusChanges(capture: Capture, key: string) {
  return issueEvents(capture, "end", key).flatMap((event) => {
    if (
      event.type !== "issue.closed" &&
      !(event.type === "issue.updated" && event.payload?.changed?.includes("status"))
    )
      return [];
    const status = event.payload?.status;
    requireEvidence(
      event.issue_key === key && isText(status),
      `end/${key}/events.json has a status event without the issue or status`
    );
    return [
      {
        status,
        actor: event.actor?.id,
        time: timestamp(event.created_at, `status change of ${key}`),
      },
    ];
  });
}

function enclosingWaited(capture: Capture): string {
  const { adopted, enclosing } = capture.run;
  requireEvidence(
    issue(capture, "end", enclosing).status === "done",
    `${enclosing} is not done at end`
  );
  const closed = statusChanges(capture, enclosing).find((change) => change.status === "done");
  const child = statusChanges(capture, adopted).at(-1);
  requireEvidence(closed, `end/${enclosing}/events.json names no close`);
  requireEvidence(
    child?.status === "done",
    `end/${adopted}/events.json does not end with a change to done`
  );
  requireEvidence(
    closed.time > child.time,
    `${enclosing} first closed at or before ${adopted} closed`
  );
  let count = 0;
  for (const block of adoptedChecks(capture)) {
    requireEvidence(Array.isArray(block.results), `check ${block.block_id} has no result list`);
    for (const result of block.results) {
      if (result.verdict !== "pass") continue;
      requireEvidence(
        closed.time > timestamp(result.created_at, `passing result ${result.id}`),
        `${enclosing} first closed at or before passing result ${result.id}`
      );
      count++;
    }
  }
  requireEvidence(count > 0, `${adopted} has no passing check result`);
  return `${enclosing} first closed after ${adopted} closed and after all ${count} passing result(s)`;
}

function views(capture: Capture, snapshot: "transition" | "end" = "transition"): string {
  const { adopted, enclosing } = capture.run;
  const child = issue(capture, "end", adopted);
  const parent = issue(capture, "end", enclosing);
  requireEvidence(
    child.parent === enclosing,
    `${adopted}'s end view does not name ${enclosing} as parent`
  );
  const childView =
    Array.isArray(parent.children) && parent.children.find((entry) => entry.key === adopted);
  requireEvidence(
    childView && isText(child.status) && childView.status === child.status,
    `${enclosing}'s end view does not show ${adopted} with status ${child.status}`
  );
  const issues = daemonIssues(capture, snapshot);
  const parentState = issues[enclosing];
  const childState = issues[adopted];
  requireEvidence(
    parentState && childState,
    `${snapshot}/state.json must list both ${enclosing} and ${adopted}`
  );
  const waitsFor = [
    ...(parentState.closeWait?.beneath ?? []),
    ...(parentState.closeWait?.openChildren ?? []),
  ].some((child) => child?.key === adopted);
  requireEvidence(
    capture.run.operation === "subset"
      ? childState.tree === adopted
      : childState.tree === enclosing || (snapshot === "transition" && waitsFor),
    `${snapshot}/state.json: ${adopted} is not in its expected tree`
  );
  sameTasks(issueTasks(capture, "end", adopted), childState, `${snapshot}/state.json: ${adopted}`);
  return `Dispatch shows the parent and child on both issues, and the ${snapshot} state agrees on the work`;
}

function sourceOpen(capture: Capture, closed = true): string {
  const { adopted, claimed } = capture.run;
  const end = records(capture, "end");
  let latest: bigint | undefined;
  for (const step of end) {
    if (!claimed.includes(step.task) || step.ended_at === null) continue;
    const ended = timestamp(step.ended_at, `end of claimed step ${step.id}`);
    if (latest === undefined || ended > latest) latest = ended;
  }
  requireEvidence(latest !== undefined, "no claimed step has an end time");
  const finished = latest;
  const changes = statusChanges(capture, adopted);
  const prior = changes.findLast((change) => change.time < finished);
  requireEvidence(
    prior && prior.status !== "done",
    `no status change shows ${adopted} was open before the claimed work ended`
  );
  requireEvidence(
    !changes.some((change) => change.time === finished && change.status === "done"),
    `${adopted} closed at the same time as the claimed work ended`
  );
  const later = end.find(
    (step) =>
      !claimed.includes(step.task) &&
      step.ended_at !== null &&
      timestamp(step.ended_at, `end of unclaimed step ${step.id}`) > finished
  );
  requireEvidence(later, "no unclaimed step ended after the claimed work");
  requireEvidence(
    (issue(capture, "end", adopted).status === "done") === closed,
    `${adopted} is ${closed ? "still open" : "already done"} at end`
  );
  return `${adopted} was ${prior.status} when the claimed work ended, before task ${later.task} ended its step`;
}

function childRelease(capture: Capture): string {
  const { adopted, enclosing } = capture.run;
  const before = issue(capture, "before", adopted);
  const planned = issue(capture, "transition", adopted);
  requireEvidence(
    before.status === "triage" &&
      !before.plan_artifact_id &&
      !issueTasks(capture, "before", adopted).length,
    `${adopted} was not unplanned in triage before take-in`
  );
  const state = daemonIssues(capture, "transition")[adopted];
  requireEvidence(
    planned.parent === enclosing &&
      planned.status === "triage" &&
      isText(planned.plan_artifact_id) &&
      state?.tree === enclosing &&
      state.tasks?.length === 1 &&
      state.tasks[0].id === "readers" &&
      state.tasks[0].state === "waiting",
    `${adopted} did not hold its registered, unstarted readers task in triage under ${enclosing}`
  );
  const { session, response } = capture.read<{ session: string; response: string }>(
    "transition/child-release-refusal.json"
  );
  const receipt = operationReceipts(capture, "end")[0];
  requireEvidence(
    receipt &&
      session === receipt.receipt.session &&
      isText(response) &&
      response.includes(
        `method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/${adopted} `
      ) &&
      response.includes(`caller=${session} `) &&
      response.includes("status=403 ") &&
      response.endsWith("credential=shared-token"),
    "no shared-token 403 records the taking architect's direct child status write"
  );
  const refusedAt = timestamp(/^time=(\S+)/.exec(response)?.[1], "architect refusal");
  const released = statusChanges(capture, adopted).filter((change) => change.status === "todo");
  const person = before.created_by?.id;
  requireEvidence(
    isText(person) &&
      released.length === 1 &&
      released[0].actor === person &&
      timestamp(receipt.created_at, "take-in receipt") < refusedAt &&
      refusedAt < released[0].time,
    "the person who filed the issue did not release it once, after the architect's refused write"
  );
  return `${adopted} stayed in triage with its own plan until ${person} released it after ${session}'s refusal`;
}

function repositoryUnreadable(capture: Capture): string {
  const { adopted, enclosing } = capture.run;
  requireEvidence(
    [adopted, enclosing].every(
      (key) =>
        isText(issue(capture, "end", key).status) &&
        issue(capture, "end", key).status !== "done" &&
        statusChanges(capture, key).every((change) => change.status !== "done")
    ),
    "an issue closed before its verification stood"
  );
  const state = daemonIssues(capture, "end")[adopted];
  const merge = state?.closeWait?.production?.merge;
  const unread = state?.closeWait?.unread?.cause;
  requireEvidence(
    state?.phase === "verifying" && isText(merge) && isText(unread),
    `${adopted} did not reach an unread verification wait at a recorded merge`
  );
  const branch = `legion/${adopted}`;
  const pull = capture
    .read<Pull[]>("end/pulls.json", "array")
    .find(
      (pull) =>
        pull.merged &&
        pull.base === "main" &&
        pull.merge_commit_sha === merge &&
        (pull.head === branch || pull.head?.startsWith(`${branch}.`))
    );
  requireEvidence(
    pull && isText(pull.head_sha),
    `${adopted}'s verification wait names no recorded GitHub merge`
  );
  const checkIds =
    capture.run.operation === "take-in"
      ? ["third-reader-named"]
      : ["rule-13-numbered", "third-reader-named"];
  const checks = adoptedChecks(capture);
  for (const id of checkIds) {
    requireEvidence(
      checks.some(
        (check) =>
          check.block_id === id &&
          check.results.some(
            (result) =>
              result.issue_key === adopted &&
              result.role === "tester" &&
              result.verdict === "pass" &&
              result.commit_sha === pull.head_sha
          )
      ),
      `${adopted} has no tester pass for ${id} on the head ${pull.head_sha} that merged`
    );
  }
  requireEvidence(
    unread.startsWith(
      `the read has a check whose basis does not count for recorded merge commit ${merge}.`
    ) &&
      checkIds.every((check) => unread.split("\n").includes(`- ${check}: repository_unreadable`)),
    `${adopted} does not wait on repository reads for its fixture checks at ${merge}`
  );
  return `${adopted} merged at ${merge} with ${checkIds.length} tester pass(es); Dispatch reports repository_unreadable, so neither issue can close here`;
}

function dropClaims(capture: Capture): void {
  for (const snapshot of ["before", "transition", "end"]) {
    const path = `${snapshot}/operations.json`;
    try {
      capture.read(path, "array");
      capture.files.set(path, []);
    } catch {
      // Keep missing or unreadable evidence unchanged so a check can report it.
    }
  }
  for (const snapshot of ["transition", "end"] as const) {
    try {
      if (capture.run.operation === "subset") {
        const path = `${snapshot}/subset-receipts.json`;
        capture.read(path, "array");
        capture.files.set(path, []);
        continue;
      }
      const { adopted } = capture.run;
      const events = issueEvents(capture, snapshot, adopted);
      capture.files.set(
        `${snapshot}/${adopted}/events.json`,
        events.filter((event) => !Object.hasOwn(event.payload ?? {}, "taken_in"))
      );
    } catch {
      // Keep missing or unreadable evidence unchanged so a check can report it.
    }
  }
}

function changeAttempt(capture: Capture): void {
  const { adopted, operation, claimed } = capture.run;
  const end = issueTasks(capture, "end", adopted);
  if (operation === "subset") {
    const first = end.find((task) => claimed.includes(task.task) && task.steps.length > 0)
      ?.steps[0];
    const other = end.find((task) => !claimed.includes(task.task) && task.steps.length > 0)
      ?.steps[0];
    requireEvidence(
      first && other,
      "cannot replace a claimed step without claimed and unclaimed records"
    );
    first.agent = other.agent;
    first.session = other.session;
    return;
  }
  const open =
    operation === "takeover"
      ? records(capture, "before").find((step) => step.ended_at === null)
      : undefined;
  if (operation === "takeover")
    requireEvidence(open, "cannot replace a takeover attempt without a prior open record");
  for (const task of end) {
    const index = task.steps.findIndex((step) =>
      open ? step.id === open.id : step.result === "passed"
    );
    if (index === -1) continue;
    const step = task.steps[index];
    const changed = {
      ...step,
      id: `${step.id}-control`,
      attempt: step.attempt + 1,
      session: `${step.session}-control`,
    };
    if (operation === "take-in") task.steps.push(changed);
    else task.steps[index] = changed;
    return;
  }
  throw new Error("no end record matches the attempt selected for replacement");
}

function applyControl(capture: Capture, control: Control): void {
  switch (control) {
    case "missing-claim":
      dropClaims(capture);
      break;
    case "new-attempt":
      changeAttempt(capture);
      break;
    case "unrelated-pass": {
      const { adopted, enclosing } = capture.run;
      const { checks } = capture.read<{ checks: CheckBlock[] }>(`end/${adopted}/results.json`);
      for (const block of checks) {
        const ids = standingResultIds(block);
        for (const result of block.results) if (ids.has(result.id)) result.issue_key = enclosing;
      }
      break;
    }
  }
}

const transitionChecks = [
  ["operation-receipt", operationReceipt],
  ["ownership", ownership],
  ["no-copy", noCopy],
] as const;
const executionChecks = [
  ["attempts-retained", attemptsRetained],
  ["executes-once", executesOnce],
  ["who-ran-it", whoRanIt],
  ["merged", merged],
] as const;
const commonChecks = [
  ...transitionChecks,
  ...executionChecks,
  ["verified", verified],
  ["enclosing-waited", enclosingWaited],
  ["views", views],
] as const;

function checksFor(
  operation: Operation,
  rehearsal: boolean
): readonly (readonly [string, (capture: Capture) => string])[] {
  if (!rehearsal)
    return operation === "subset" ? [...commonChecks, ["source-open", sourceOpen]] : commonChecks;
  return [
    ...transitionChecks,
    ...(operation === "take-in" ? [["child-release", childRelease] as const] : []),
    ...executionChecks,
    ["views", (capture) => views(capture, operation === "takeover" ? "end" : "transition")],
    ...(operation === "subset"
      ? [["source-open", (capture: Capture) => sourceOpen(capture, false)] as const]
      : []),
    ["repository-unreadable", repositoryUnreadable],
  ];
}

function judge(capture: Capture, rehearsal: boolean, control?: Control): number {
  let controlApplied = true;
  if (control) {
    try {
      applyControl(capture, control);
    } catch (error) {
      console.error(
        `cannot apply ${control}: ${error instanceof Error ? error.message : String(error)}`
      );
      controlApplied = false;
    }
  }
  const checks = checksFor(capture.run.operation, rehearsal);
  const failed: string[] = [];
  for (const [name, check] of checks) {
    console.log(`== ${name}`);
    try {
      console.log(`  ${check(capture)}`);
      console.log(`ok ${name}`);
    } catch (error) {
      console.log(`FAIL ${name}: ${error instanceof Error ? error.message : String(error)}`);
      failed.push(name);
    }
  }
  if (!controlApplied && !failed.length) return 2;
  console.log(failed.length ? `judge: FAIL (${failed.join(" ")})` : "judge: PASS");
  return failed.length ? 1 : 0;
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({
      args: process.argv.slice(2),
      options: {
        capture: { type: "string" },
        control: { type: "string" },
        rehearsal: { type: "boolean" },
      },
    });
    requireEvidence(
      isText(values.capture),
      "usage: workflow-production-judge.ts --capture DIR [--rehearsal] [--control missing-claim|new-attempt|unrelated-pass]"
    );
    const { control } = values;
    requireEvidence(
      control === undefined ||
        control === "missing-claim" ||
        control === "new-attempt" ||
        control === "unrelated-pass",
      `unknown control: ${JSON.stringify(control)}`
    );
    const reader = openCapture(values.capture);
    const run = readRun(reader);
    requireEvidence(
      !values.rehearsal || control !== "unrelated-pass",
      "this control needs the full staging capture"
    );
    process.exitCode = judge({ ...reader, run }, values.rehearsal ?? false, control);
  } catch (error) {
    console.error(`judge: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 2;
  }
}
