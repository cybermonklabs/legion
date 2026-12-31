import {
  type Capture,
  isText,
  planBlocks,
  type Receipt,
  records,
  requireEvidence,
  type StepRecord,
  servingTask,
  type Task,
  textList,
  timestamp,
  workflowRead,
} from "./workflow-production-capture";

export function subsetBindings(
  capture: Capture,
  receipt: Receipt,
  receiptTime: bigint,
  end: StepRecord[]
): string {
  const { adopted, claimed, enclosing } = capture.run;
  const { operation, block_ids: blocks, generation } = receipt;
  requireEvidence(
    isText(operation) && textList(blocks) && blocks.length > 0 && Number.isSafeInteger(generation),
    "invalid subset receipt"
  );
  const claimedTasks = new Set(claimed);
  requireEvidence(
    records(capture, "before").every((step) => !claimedTasks.has(step.task)),
    "a claimed task already had a step record before its claim"
  );
  const plan = planBlocks(capture, "end", adopted);
  const roles = new Map<string, string>();
  for (const block of blocks) {
    const task = plan.find((entry) => entry.block_id === block);
    requireEvidence(
      task && isText(task.role),
      `subset ${operation} claims block ${block}, which end/${adopted}/plan-blocks.json does not give a task and role`
    );
    requireEvidence(!roles.has(task.id), `subset ${operation} claims task ${task.id} twice`);
    roles.set(task.id, task.role);
  }
  requireEvidence(
    roles.size === claimedTasks.size && [...claimedTasks].every((task) => roles.has(task)),
    `subset ${operation} claims tasks [${[...roles.keys()]}], but the run claimed [${claimed}]`
  );
  const contributing = { agents: new Set<string>(), sessions: new Set<string>() };
  const remaining = { agents: new Set<string>(), sessions: new Set<string>() };
  const seen = new Set<string>();
  const taskOf = servingTask(capture, "end", adopted);
  // A step record's ID is its Dispatch attempt's; the attempt names the tree whose team runs it.
  const attempts = new Map(
    workflowRead(capture, "end", adopted).attempts.map((attempt) => [attempt.id, attempt])
  );
  for (const step of end) {
    requireEvidence(
      isText(step.agent) && isText(step.session),
      `step ${step.id} has no agent or session`
    );
    const task = taskOf(step.task);
    const role = roles.get(task);
    const side = role === undefined ? remaining : contributing;
    side.agents.add(step.agent);
    side.sessions.add(step.session);
    if (role === undefined || task !== step.task) continue;
    requireEvidence(
      step.kind === "step" &&
        step.role === role &&
        timestamp(step.started_at, `start of step ${step.id}`) > receiptTime,
      `step ${step.id} of claimed task ${step.task} is not a ${role} step that started after receipt ${operation}`
    );
    const attempt = attempts.get(step.id);
    requireEvidence(
      attempt?.task === step.task &&
        attempt.team_issue === enclosing &&
        attempt.launches.some(
          (launch) => launch.session === step.session && launch.agent_key === step.agent
        ),
      `step ${step.id} of claimed task ${step.task} did not run on a launch of an attempt of the claiming tree ${enclosing} in end/${adopted}/workflow.json`
    );
    seen.add(`${step.task}/1`);
  }
  requireEvidence(
    seen.size === roles.size,
    `subset ${operation} ran [${[...seen]}], not every claimed task of [${[...roles.keys()]}]`
  );
  for (const agent of contributing.agents) {
    requireEvidence(
      !remaining.agents.has(agent),
      `subset agent ${agent} also ran an unclaimed task`
    );
  }
  for (const session of contributing.sessions) {
    requireEvidence(
      !remaining.sessions.has(session),
      `session ${session} ran both claimed and unclaimed steps`
    );
  }
  return `${seen.size} claimed task(s) ran on ${contributing.sessions.size} claim session(s) that ran no unclaimed task`;
}

export function changeSubsetAttempt(capture: Capture, end: Task[]): void {
  const { claimed } = capture.run;
  const first = end.find((task) => claimed.includes(task.task) && task.steps.length > 0)?.steps[0];
  const other = end.find(
    (task) =>
      !claimed.includes(task.task) && !task.task.startsWith("generated/") && task.steps.length > 0
  )?.steps[0];
  requireEvidence(
    first && other,
    "cannot replace a claimed step without claimed and unclaimed records"
  );
  first.agent = other.agent;
  first.session = other.session;
}
