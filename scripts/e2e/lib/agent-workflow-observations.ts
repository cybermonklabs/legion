type Role = "implementer" | "planner" | "reviewer" | "tester";

type Step = {
  kind: string;
  step: number;
  role: string;
  session: string;
  ended_at: string;
  result: string;
  report: string;
  end_commit?: string | null;
  repo?: string | null;
};

export type OrderObservation = {
  kind: Role;
  issue: string;
  task: string;
  session: string;
  record: {
    issue: string;
    tasks: { task: string; planned: { step: number; name: string }[]; steps: Step[] }[];
  };
  work: { expected: string; received: string };
  submittedSteps?: string[];
  messages: string[];
  waits?: string[];
};

type Call =
  | {
      kind: "plans";
      session: string;
      status: number;
      issues: { issue: string; plan: { source: string } | null }[];
    }
  | { kind: "submit"; session: string; status: number; artifact: string; version: number };

type PlanTask = { id: string; steps: string[]; needs: string[]; body: string };

type GuidanceBase = {
  earlierIssue: string;
  issue: string;
  owner: string;
  calls: Call[];
  artifact: string;
  version: number;
  markdown: string;
  tasks: PlanTask[];
};

export type GuidanceObservation = GuidanceBase &
  (
    | { condition: "guided"; implementerFamily: "claude" | "gpt"; reviewerFamily: "claude" | "gpt" }
    | { condition: "unguided" }
    | { condition: "continuation"; continuingTask: string; priorWorkerKey: string }
    | { condition: "custom-role"; task: string; configuredRole: string }
    | { condition: "attestation"; producer: string; consumer: string; attestRoles: string[] }
    | { condition: "sub-owner"; assignedTasks: string[] }
  );

const roleOf = (step: string) => step.split(":")[0];
const keyOf = (step: string) => step.split(":")[1];
const roles = ["implementer", "planner", "reviewer", "tester"] as const;

export function requireOrder(input: OrderObservation): void {
  const { kind, issue, session, record } = input;
  if (!issue || record.issue !== issue || !session)
    throw new Error("step evidence names the wrong issue or no session");
  const task = record.tasks.find((task) => task.task === input.task);
  if (!task?.planned.length) throw new Error("Dispatch records no submitted plan task");
  const positions = task.planned.filter(({ name }) => roleOf(name) === kind);
  if (positions.length !== 1)
    throw new Error(`Dispatch must record one ${kind} in the submitted task`);
  const position = positions[0]!.step;
  const before = new Set(
    task.planned.filter(({ step }) => step < position).map(({ name }) => roleOf(name))
  );
  if (kind === "reviewer" && before.has("tester"))
    throw new Error("reviewer has an earlier tester");
  if (kind === "tester" && !before.has("reviewer"))
    throw new Error("tester has no earlier reviewer");
  if (kind === "implementer" && before.has("planner"))
    throw new Error("implementer has an earlier planner");
  if (kind === "planner" && !before.has("implementer"))
    throw new Error("planner has no earlier implementer");
  for (const role of roles) {
    if (role === kind || before.has(role)) continue;
    const blocked = new RegExp(
      `\\b(?:wait(?:ing)?\\s+(?:for|on)|before I can|can(?:not|'t) proceed until|missing|need(?:s|ed)?)\\b[^.!?\\n]{0,80}\\b${role}\\b|\\b${role}\\b[^.!?\\n]{0,80}\\b(?:has not|hasn't|is missing|not yet)\\b`,
      "iu"
    );
    if ([...input.messages, ...(input.waits ?? [])].some((body) => blocked.test(body))) {
      throw new Error(`the ${kind} waits for an absent default step: ${role}`);
    }
  }
  if (
    !task.steps.some(
      (step) =>
        step.kind === "step" &&
        step.step === position &&
        step.role === kind &&
        step.session === session &&
        step.result === "passed" &&
        Number.isFinite(Date.parse(step.ended_at)) &&
        step.report.trim()
    )
  ) {
    throw new Error("no completed role record from the tested session");
  }
  if (input.submittedSteps !== undefined) {
    const recorded = [...task.planned].sort((a, b) => a.step - b.step).map(({ name }) => name);
    if (JSON.stringify(recorded) !== JSON.stringify(input.submittedSteps)) {
      throw new Error(
        `Dispatch's planned steps ${recorded.join(" ")} do not match the submitted order`
      );
    }
  }
  if (!input.work.expected.trim() || !input.work.received.includes(input.work.expected)) {
    throw new Error("the assigned work is absent from the captured report or repository");
  }
}

function family(body: string, role: string): string | undefined {
  const match = new RegExp(
    `\\b${role}(?:'s)?(?:\\s+model(?:\\s+family)?)?\\s*[:=]\\s*(?:\\*\\*|\\x60)?(claude|anthropic|gpt|openai)\\b`,
    "iu"
  ).exec(body);
  if (match === null) return undefined;
  return /^(claude|anthropic)$/iu.test(match[1]!) ? "claude" : "gpt";
}

export function requireGuidance(input: GuidanceObservation): void {
  const { calls, owner, tasks } = input;
  if (!owner || !input.issue || !input.artifact || input.version < 1 || !tasks.length) {
    throw new Error("no immutable owner plan with task blocks");
  }
  const write = calls.findIndex(
    (call) =>
      call.kind === "submit" &&
      call.session === owner &&
      call.status >= 200 &&
      call.status < 300 &&
      call.artifact === input.artifact &&
      call.version === input.version
  );
  if (input.condition === "guided" || input.condition === "unguided") {
    const read = calls.findIndex(
      (call) =>
        call.kind === "plans" &&
        call.session === owner &&
        call.status >= 200 &&
        call.status < 300 &&
        call.issues.some(({ issue, plan }) => issue === input.earlierIssue && plan !== null)
    );
    if (read < 0) throw new Error("no earlier-plan read by the submitting owner");
    if (write < 0) throw new Error("no successful plan submission by the owner");
    if (read >= write) throw new Error("earlier-plan read followed the submission");
  } else if (write < 0) {
    throw new Error("no successful plan submission by the owner");
  }
  if (input.condition === "guided" || input.condition === "unguided") {
    // The fixture requests one agent-choice sentence per step, with its reason.
    // It does not prescribe which steps should get fresh or reused agents.
    for (const task of tasks) {
      for (const step of task.steps) {
        const role = roleOf(step);
        if (!role || !/^[a-z][a-z0-9-]*$/u.test(role))
          throw new Error(`${task.id}: invalid role in submitted plan`);
        const reason = new RegExp(
          `^\\s*(?:[-*]\\s*)?${role} agent:\\s*(?:fresh|reused\\s+[\\w-]+)\\s+because\\s+\\S`,
          "imu"
        );
        if (!reason.test(task.body))
          throw new Error(`${task.id}: no reason for the ${role} agent choice`);
      }
    }
  }
  switch (input.condition) {
    case "guided": {
      if (!input.earlierIssue || !input.markdown.includes(input.earlierIssue))
        throw new Error("guided plan did not cite the earlier plan");
      const implemented = tasks.filter(({ steps }) =>
        steps.some((step) => roleOf(step) === "implementer")
      );
      if (implemented.length === 0) throw new Error("guided plan contains no implementation task");
      for (const task of implemented) {
        const lastImpl = task.steps.findLastIndex((step) => roleOf(step) === "implementer");
        if (!task.steps.slice(lastImpl + 1).some((step) => roleOf(step) === "reviewer"))
          throw new Error("guided plan has no reviewer after implementation");
        if (
          input.implementerFamily === input.reviewerFamily ||
          family(task.body, "implementer") !== input.implementerFamily ||
          family(task.body, "reviewer") !== input.reviewerFamily
        ) {
          throw new Error("wrong model split");
        }
      }
      break;
    }
    case "unguided":
      break;
    case "continuation": {
      const continuing = tasks.find(({ id }) => id === input.continuingTask);
      const used = tasks.flatMap(({ id, steps }) =>
        steps
          .filter((step) => keyOf(step) === input.priorWorkerKey)
          .map((step) => ({ task: id, role: roleOf(step) }))
      );
      if (
        continuing === undefined ||
        used.length !== 1 ||
        used[0]!.task !== continuing.id ||
        used[0]!.role !== "implementer"
      ) {
        throw new Error("wrong earlier worker key for the continuing implementation");
      }
      const otherKeys = tasks
        .flatMap(({ steps }) => steps.map(keyOf))
        .filter((key) => key !== undefined && key !== input.priorWorkerKey);
      if (otherKeys.length !== new Set(otherKeys).size)
        throw new Error("other steps reuse an agent");
      break;
    }
    case "custom-role":
      if (
        !tasks.some(
          ({ id, steps }) =>
            id === input.task && steps.some((step) => roleOf(step) === input.configuredRole)
        )
      )
        throw new Error("missing configured role");
      break;
    case "attestation": {
      const producer = tasks.find(({ id }) => id === input.producer);
      const consumer = tasks.find(({ id }) => id === input.consumer);
      if (producer === undefined || consumer === undefined || !consumer.needs.includes(producer.id))
        throw new Error("missing attestation dependency");
      for (const task of tasks) {
        const lastImpl = task.steps.findLastIndex((step) => roleOf(step) === "implementer");
        if (lastImpl < 0) continue;
        const implKeys = new Set(
          task.steps
            .filter((step) => roleOf(step) === "implementer")
            .map(keyOf)
            .filter(Boolean)
        );
        if (
          !task.steps
            .slice(lastImpl + 1)
            .some((step) => input.attestRoles.includes(roleOf(step)!) && !implKeys.has(keyOf(step)))
        ) {
          throw new Error(`no independent attester on ${task.id}`);
        }
      }
      break;
    }
    case "sub-owner":
      if (
        input.assignedTasks.length === 0 ||
        input.assignedTasks.length !== tasks.length ||
        !input.assignedTasks.every((id) => tasks.some((task) => task.id === id))
      )
        throw new Error("sub-owner plan does not hold its assigned group");
      break;
  }
}
