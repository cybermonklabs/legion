import {
  type Capture,
  isText,
  type Receipt,
  records,
  requireEvidence,
  type StepRecord,
  type Task,
  textList,
  timestamp,
} from "./workflow-production-capture";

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

export function subsetBindings(
  capture: Capture,
  receipt: Receipt,
  receiptTime: bigint,
  end: StepRecord[]
): string {
  const { adopted, claimed, project, enclosing } = capture.run;
  const { operation, block_ids: blocks, generation } = receipt;
  requireEvidence(
    isText(operation) && textList(blocks) && Number.isSafeInteger(generation),
    "invalid subset receipt"
  );
  requireEvidence(isText(project), "the subset has no project");
  const claimedTasks = new Set(claimed);
  requireEvidence(
    records(capture, "before").every((step) => !claimedTasks.has(step.task)),
    "a claimed task already had a step record before its claim"
  );
  const positions = new Map<string, { token: string; role: string }>();
  const tokens = new Set<string>();
  for (const binding of capture.read<Binding[]>("end/subset-agent-bindings.json", "array")) {
    requireEvidence(
      binding?.operation === operation &&
        binding.issue === adopted &&
        binding.tree === enclosing &&
        blocks.includes(binding.block) &&
        binding.generation === generation &&
        claimedTasks.has(binding.task) &&
        Number.isSafeInteger(binding.step) &&
        binding.step > 0 &&
        isText(binding.agent) &&
        isText(binding.role) &&
        isText(binding.agent_key) &&
        binding.agent_key.startsWith(`claim/${operation}/${binding.role}/`),
      "a stored step binding does not belong to the exact subset receipt"
    );
    const position = `${binding.task}/${binding.step}`;
    requireEvidence(
      !positions.has(position),
      `subset ${operation} has duplicate bindings for ${position}`
    );
    // AgentToken (packages/daemon/internal/claim/token.go) defines this derivation for peers.
    const token = `legion-${project.toLowerCase()}-${adopted.toLowerCase()}-${binding.agent}`;
    positions.set(position, { token, role: binding.role });
    tokens.add(token);
  }
  requireEvidence(positions.size > 0, `subset ${operation} has no stored agent bindings`);
  const contributing = new Set<string>();
  const remaining = new Set<string>();
  const seen = new Set<string>();
  for (const step of end) {
    requireEvidence(
      isText(step.agent) && isText(step.session),
      `step ${step.id} has no agent or session`
    );
    if (!claimedTasks.has(step.task)) {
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
      `step ${step.id} did not run on ${position}'s bound subset agent after receipt ${operation}`
    );
    contributing.add(step.session);
    seen.add(position);
  }
  requireEvidence(
    seen.size === positions.size,
    `subset ${operation} did not run all of its bound steps`
  );
  for (const session of contributing) {
    requireEvidence(
      !remaining.has(session),
      `session ${session} ran both claimed and unclaimed steps`
    );
  }
  return `${seen.size} bound subset step(s) ran on ${contributing.size} claim session(s) that ran no unclaimed task`;
}

export function changeSubsetAttempt(capture: Capture, end: Task[]): void {
  const { claimed } = capture.run;
  const first = end.find((task) => claimed.includes(task.task) && task.steps.length > 0)?.steps[0];
  const other = end.find((task) => !claimed.includes(task.task) && task.steps.length > 0)?.steps[0];
  requireEvidence(
    first && other,
    "cannot replace a claimed step without claimed and unclaimed records"
  );
  first.agent = other.agent;
  first.session = other.session;
}
