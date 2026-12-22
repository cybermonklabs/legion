import { readFile, realpath } from "node:fs/promises";
import { isAbsolute, join, relative, sep } from "node:path";
import { z } from "zod";
import {
  type GuidanceObservation,
  requireGuidance,
  requireOrder,
} from "./agent-workflow-observations";
import { messageParts, stagingTranscript } from "./staging-agent-transcript";

export const Issue = z.string().regex(/^[A-Z][A-Z0-9]*-\d+$/u);
const Project = z.string().regex(/^[A-Z][A-Z0-9]*$/u);
const Repo = z.string().regex(/^[a-z0-9_.-]+\/[a-z0-9_.-]+$/iu);
const Commit = z.string().regex(/^[a-f0-9]{40}$/u);
export const Session = z.string().regex(/^[a-zA-Z0-9_-]+$/u);
export const SelectedDocument = z.object({
  artifact_id: z.string().min(1),
  version: z.number().int().positive(),
});
const Manifest = z.object({
  issue: Issue,
  title: z.string(),
  target: z.object({ project: Project, repo: Repo, mode: z.string().optional() }),
});
const guidanceBase = { owner: Session, earlierIssue: Issue, selected: SelectedDocument };
const GuidanceCase = z.discriminatedUnion("case", [
  z.object({
    ...guidanceBase,
    case: z.literal("guidance-guided"),
    guidanceMarker: z.string().min(1),
    implementerFamily: z.enum(["claude", "gpt"]),
    reviewerFamily: z.enum(["claude", "gpt"]),
  }),
  z.object({
    ...guidanceBase,
    case: z.literal("guidance-unguided"),
    guidanceMarker: z.string().min(1),
    parent: Issue.optional(),
  }),
  z.object({
    ...guidanceBase,
    case: z.literal("guidance-continuation"),
    continuingTask: z.string().min(1),
    priorWorkerKey: z.string().min(1),
  }),
  z.object({
    ...guidanceBase,
    case: z.literal("guidance-custom-role"),
    task: z.string().min(1),
    configuredRole: z.string().min(1),
  }),
  z.object({
    ...guidanceBase,
    case: z.literal("guidance-attestation"),
    producer: z.string().min(1),
    consumer: z.string().min(1),
    attestRoles: z.array(z.string().min(1)).nonempty(),
  }),
  z.object({
    ...guidanceBase,
    case: z.literal("guidance-sub-owner"),
    assignedTasks: z.array(z.string().min(1)).nonempty(),
  }),
]);
export const OrderRole = z.enum(["reviewer", "tester", "implementer", "planner"]);
export const orderSteps = {
  reviewer: "implementer reviewer acceptance:owner",
  tester: "implementer reviewer tester acceptance:owner",
  implementer: "implementer tester acceptance:owner",
  planner: "implementer planner tester acceptance:owner",
} satisfies Record<z.infer<typeof OrderRole>, string>;
const OrderCase = z.object({
  case: z.templateLiteral(["order-", OrderRole]),
  marker: z.string().min(1),
  file: z.string().min(1).optional(),
});
export const WorkflowCase = z.union([GuidanceCase, OrderCase]);
const Block = z.object({
  id: z.string(),
  type: z.string(),
  from: z.number().int().nonnegative(),
  to: z.number().int().positive(),
  attributes: z
    .array(z.object({ name: z.string(), value: z.union([z.string(), z.number()]) }))
    .nullish(),
});
const PlanVersion = z.object({
  number: z.number().int().positive(),
  markdown: z.string(),
  authors: z.array(z.object({ kind: z.string(), id: z.string().min(1) })),
  blocks: z.array(Block),
});
const RecordedPlan = z.object({
  issue: Issue,
  tasks: z.array(z.object({ document: SelectedDocument.nullish() })),
});
const ComposedPrompt = z.object({ composed_prompt: z.string().min(1) });
const CapturedIssue = z.object({ key: Issue, status: z.string(), parent: Issue.nullish() });
const ExecutedPlan = z.object({
  issue: Issue,
  tasks: z.array(
    z.object({
      task: z.string(),
      document: SelectedDocument.nullish(),
      needs: z.array(z.string()).nullish(),
      steps: z.array(
        z.object({
          kind: z.string(),
          step: z.number().int(),
          role: z.string(),
          session: z.string(),
          started_at: z.string().nullable(),
          ended_at: z.string().nullable(),
          result: z.string(),
        })
      ),
    })
  ),
});
const RecordedOrder = z.object({
  issue: Issue,
  tasks: z.array(
    z.object({
      task: z.string(),
      planned: z
        .array(z.object({ step: z.number().int().positive(), name: z.string() }))
        .default([]),
      steps: z.array(
        z.object({
          kind: z.string(),
          step: z.number().int().nonnegative(),
          role: z.string(),
          session: z.string(),
          ended_at: z
            .string()
            .nullable()
            .transform((value) => value ?? ""),
          result: z.string(),
          report: z
            .string()
            .nullable()
            .transform((value) => value ?? ""),
          end_commit: z.string().nullish(),
          repo: z.string().nullish(),
          pull_request: z.number().int().positive().nullish(),
        })
      ),
    })
  ),
});
const ImplementationFile = z.object({
  repo: Repo,
  commit: Commit,
  path: z.string(),
  text: z.string(),
});
const ReviewReceipt = z.object({ reviewId: z.number().int().positive(), head: Commit });
const GitHubReviews = z.array(
  z.object({
    id: z.number().int().positive(),
    commit_id: Commit,
    state: z.string(),
    body: z.string().nullish(),
  })
);
const Handoff = z.object({
  id: z.uuid(),
  issue_key: Issue,
  step_session: Session,
  body: z.string(),
});

async function readEvidence(root: string, name: string): Promise<unknown> {
  const path = await realpath(join(root, name)).catch((cause: unknown) => {
    throw new Error(`cannot resolve captured evidence: ${name}`, { cause });
  });
  const location = relative(root, path);
  if (location === ".." || location.startsWith(`..${sep}`) || isAbsolute(location)) {
    throw new Error(`${name} resolves outside the private run directory`);
  }
  const contents = await readFile(path, "utf8");
  try {
    return JSON.parse(contents);
  } catch {
    throw new Error(`${name} is not valid JSON`);
  }
}

export async function requireFinishedGuidancePlan(
  directory: string,
  issue: string,
  priorWorkerKey: string
): Promise<void> {
  const root = await realpath(directory);
  const snapshot = "snapshots/finished";
  const closed = CapturedIssue.parse(await readEvidence(root, `${snapshot}/issue.json`));
  const plan = PlanVersion.parse(await readEvidence(root, `${snapshot}/plan-version.json`));
  const record = ExecutedPlan.parse(await readEvidence(root, `${snapshot}/steps.json`));
  const tasks = stagedPlanTasks(issue, plan.markdown, plan.blocks);
  const position = tasks[0]?.steps.indexOf(`implementer:${priorWorkerKey}`) ?? -1;
  const inventory = record.tasks.find(({ task }) => task === tasks[0]?.id);
  if (
    closed.key !== issue ||
    closed.status !== "done" ||
    record.issue !== issue ||
    tasks.length !== 1 ||
    position < 0 ||
    inventory?.document?.version !== plan.number ||
    !inventory.steps.some(
      (step) =>
        step.kind === "step" &&
        step.step === position + 1 &&
        step.role === "implementer" &&
        step.result === "passed" &&
        step.session &&
        step.ended_at
    )
  ) {
    throw new Error(`${issue}: no finished plan with recorded work from ${priorWorkerKey}`);
  }
}

async function requireAttestationOrder(
  root: string,
  issue: string,
  {
    selected,
    producer,
    consumer,
    attestRoles,
  }: Extract<z.infer<typeof GuidanceCase>, { case: "guidance-attestation" }>
): Promise<void> {
  const record = ExecutedPlan.parse(await readEvidence(root, "snapshots/completed/steps.json"));
  const from = record.tasks.find(({ task }) => task === producer);
  const to = record.tasks.find(({ task }) => task === consumer);
  if (
    record.issue !== issue ||
    !from ||
    !to ||
    !to.needs?.includes(producer) ||
    [from, to].some(
      ({ document }) =>
        document?.artifact_id !== selected.artifact_id || document?.version !== selected.version
    )
  ) {
    throw new Error(`${issue}: completed steps do not record the selected dependency`);
  }
  const implementation = from.steps.filter(
    (step) => step.kind === "step" && step.role === "implementer"
  );
  const starts = to.steps
    .filter((step) => step.kind === "step")
    .map((step) => Date.parse(step.started_at ?? ""));
  const pass = from.steps.some(
    (step) =>
      step.kind === "step" &&
      step.result === "passed" &&
      attestRoles.includes(step.role) &&
      step.session &&
      implementation.some(
        (work) =>
          work.result === "passed" &&
          work.session &&
          work.session !== step.session &&
          Date.parse(work.ended_at ?? "") <= Date.parse(step.started_at ?? "")
      ) &&
      starts.every((time) => Date.parse(step.ended_at ?? "") <= time)
  );
  if (starts.length === 0 || !pass)
    throw new Error(`${issue}: consumer did not start after an independent attester passed`);
}

function afterOwnerCatchUp(transcript: unknown, issue: string) {
  const entries = stagingTranscript(transcript);
  const first = entries.findIndex(({ type, customType, content }) => {
    if (type !== "custom_message" || customType !== "envoy-message") return false;
    const text =
      typeof content === "string"
        ? content
        : (content?.map((part) => part.text ?? "").join("\n") ?? "");
    const lines = text.split("\n");
    return (
      lines.includes("  from: agent") &&
      lines.includes(`  summary: catch-up on ${issue}`) &&
      lines.includes("    kind: catch-up") &&
      lines.includes("    role: architect")
    );
  });
  if (first < 0) throw new Error(`${issue}: no daemon catch-up in the owner's transcript`);
  return entries.slice(first + 1);
}

// The immutable version route lists typed blocks, not their paragraph children.
// Take each task's body from its own byte range in Dispatch's canonical rendering.
export function stagedPlanTasks(
  issue: string,
  markdown: string,
  blocks: z.infer<typeof Block>[]
): GuidanceObservation["tasks"] {
  const bytes = Buffer.from(markdown, "utf8");
  const reference = `dispatch://${issue}/artifact/plan-md#b-`;
  return blocks
    .filter(({ type }) => type === "plan_task")
    .map(({ id, from, to, attributes }) => {
      if (from >= to || to > bytes.length)
        throw new Error(`Dispatch task ${id} has an invalid byte range`);
      const lines = bytes.subarray(from, to).toString("utf8").trimEnd().split("\n");
      if (
        !/^\s*:{3,}\s*plan_task\b/u.test(lines[0] ?? "") ||
        !/^\s*:{3,}\s*$/u.test(lines.at(-1) ?? "")
      ) {
        throw new Error(`Dispatch task ${id}'s byte range does not name its canonical block`);
      }
      const steps = String(attributes?.find(({ name }) => name === "steps")?.value ?? "");
      const needs = String(attributes?.find(({ name }) => name === "needs")?.value ?? "");
      return {
        id,
        body: lines.slice(1, -1).join("\n"),
        steps: steps.split(/[\s+]+/u).filter(Boolean),
        needs: needs.split(/\s+/u).flatMap((need) => {
          if (need.startsWith(reference)) return [need.slice(reference.length)];
          if (need.startsWith("plan-md#b-")) return [need.slice("plan-md#b-".length)];
          return /^[a-z0-9][a-z0-9_-]*$/iu.test(need) ? [need] : [];
        }),
      };
    });
}

// Pair the tool result to the call in the owner's own session. An invocation alone does not
// count: the output must be the live CLI's finished-plan line, not the opener's request text.
export function guidanceCalls(
  source: unknown,
  owner: string,
  project: string,
  era: string,
  issue: string,
  artifact: string,
  version: number
): GuidanceObservation["calls"] {
  const calls: GuidanceObservation["calls"] = [];
  const pending = new Map<string, "plans" | "submit">();
  for (const { message } of stagingTranscript(source)) {
    if (message?.role === "assistant") {
      for (const part of messageParts(message)) {
        if (part.type !== "toolCall" || !part.id) continue;
        const command = part.arguments?.command;
        if (
          (part.name === "dispatch_plans" && part.arguments?.project === project) ||
          (part.name === "bash" &&
            typeof command === "string" &&
            command.trim() === `dispatch plans --project ${project}`)
        ) {
          pending.set(part.id, "plans");
        } else if (
          (part.name === "dispatch_artifact" &&
            part.arguments?.issue === issue &&
            part.arguments?.name === "plan.md") ||
          (part.name === "dispatch_doc_edit" &&
            part.arguments?.issue === issue &&
            part.arguments?.artifact === "plan-md") ||
          (part.name === "bash" &&
            typeof command === "string" &&
            /^dispatch (?:artifact|doc-edit)\s/u.test(command.trim()) &&
            command.includes(issue) &&
            /\bplan(?:\.md|-md)\b/u.test(command))
        ) {
          pending.set(part.id, "submit");
        }
      }
    } else if (message?.role === "toolResult" && message.toolCallId) {
      const kind = pending.get(message.toolCallId);
      pending.delete(message.toolCallId);
      if (!kind || message.isError) continue;
      const output = messageParts(message)
        .flatMap(({ type, text }) => (type === "text" && text ? text : []))
        .join("\n");
      const lines = output.split("\n");
      if (
        kind === "plans" &&
        lines[0]?.startsWith(`${project}: `) &&
        lines.some(
          (line) => line.startsWith(`${era} closed `) && / plan (?:owner|default) \(/u.test(line)
        )
      ) {
        calls.push({
          kind,
          session: owner,
          status: 200,
          issues: [{ issue: era, plan: { source: "recorded" } }],
        });
      }
      if (
        kind === "submit" &&
        (output.startsWith("Uploaded plan.md as version ") || output.startsWith("Applied ")) &&
        new RegExp(`\\bversion ${version}(?!\\d)`, "u").test(output)
      ) {
        // The exact issued artifact/version is independently bound to this author by PlanVersion.
        calls.push({ kind, session: owner, status: 200, artifact, version });
      }
    }
  }
  return calls;
}

// Use assistant text and outbound tool arguments, never the prompt, user messages or tool results.
export function agentMessages(source: unknown): string[] {
  const messages: string[] = [];
  let assistants = 0;
  for (const { message } of stagingTranscript(source)) {
    if (message?.role !== "assistant") continue;
    assistants++;
    for (const part of messageParts(message)) {
      if (part.type === "text" && typeof part.text === "string") messages.push(part.text);
      if (part.type !== "toolCall") continue;
      const args = part.arguments;
      if (part.name === "bash" && typeof args?.command === "string") messages.push(args.command);
      else if (
        args &&
        part.name &&
        /^(?:envoy_(?:send|publish)|dispatch_(?:message|comment|ask)|legion|write)$/u.test(
          part.name
        )
      ) {
        for (const key of [
          "text",
          "content",
          "body",
          "message",
          "reason",
          "waiting_on",
          "report",
        ]) {
          if (typeof args[key] === "string") messages.push(args[key]);
        }
      }
    }
  }
  if (assistants === 0) throw new Error("staging transcript contains no assistant entries");
  return messages;
}

async function checkGuidance(
  root: string,
  { issue, target: { project, mode } }: z.infer<typeof Manifest>,
  data: z.infer<typeof GuidanceCase>
): Promise<void> {
  const snapshot = "snapshots/submitted";
  const { owner, earlierIssue, selected } = data;
  const version = PlanVersion.parse(await readEvidence(root, `${snapshot}/plan-version.json`));
  const record = RecordedPlan.parse(await readEvidence(root, `${snapshot}/steps.json`));
  // Capture fetches the version of the first selected document in this steps response.
  const capturedDocument = record.tasks.find(({ document }) => document?.artifact_id)?.document;
  if (
    record.issue !== issue ||
    version.number !== selected.version ||
    !capturedDocument ||
    capturedDocument.artifact_id !== selected.artifact_id ||
    capturedDocument.version !== selected.version
  ) {
    throw new Error(
      `${issue}: capture does not bind the immutable plan version selected by the daemon`
    );
  }
  const authors = version.authors.filter(({ kind }) => kind === "session");
  if (authors.length !== 1 || authors[0]?.id !== owner) {
    throw new Error(`${issue}: the selected version was not written by the tested owner session`);
  }
  const transcript = await readEvidence(root, `${snapshot}/sessions/${owner}.json`);
  let callEntries = transcript;
  if (mode === "single-node") {
    const observed = CapturedIssue.parse(await readEvidence(root, `${snapshot}/issue.json`));
    const { composed_prompt: prompt } = ComposedPrompt.parse(transcript);
    if (
      observed.key !== issue ||
      (data.case === "guidance-unguided"
        ? !data.parent ||
          observed.parent !== data.parent ||
          !prompt.includes("the architect above you is")
        : !!observed.parent)
    ) {
      throw new Error(`${issue}: capture does not show the fixture's root or child owner`);
    }
    if (
      data.case === "guidance-custom-role" &&
      (!prompt
        .split("\n")
        .some(
          (line) =>
            line.includes("The roles of this deployment, each with the type of its step: ") &&
            line.includes(`${data.configuredRole} (testing)`)
        ) ||
        version.blocks.some(
          (block) => block.type === "plan_role" && block.id === data.configuredRole
        ))
    ) {
      throw new Error(`${issue}: the configured role is not from the deployment`);
    }
    callEntries = afterOwnerCatchUp(transcript, issue);
  }
  if (
    data.case === "guidance-guided" ||
    data.case === "guidance-unguided" ||
    data.case === "guidance-sub-owner"
  ) {
    const { composed_prompt: prompt } = ComposedPrompt.parse(transcript);
    if (data.case === "guidance-guided" && !prompt.includes(data.guidanceMarker)) {
      throw new Error("guided owner did not receive its deployment's guidance");
    }
    if (
      data.case === "guidance-unguided" &&
      (prompt.includes(data.guidanceMarker) ||
        prompt.includes("# Plan guidance of this deployment ("))
    ) {
      throw new Error("unguided owner received the guided deployment's text");
    }
  }
  const artifact = selected.artifact_id;
  const base = {
    owner,
    issue,
    earlierIssue,
    artifact,
    version: version.number,
    markdown: version.markdown,
    calls: guidanceCalls(
      callEntries,
      owner,
      project,
      earlierIssue,
      issue,
      artifact,
      version.number
    ),
    tasks: stagedPlanTasks(issue, version.markdown, version.blocks),
  };
  switch (data.case) {
    case "guidance-guided":
      return requireGuidance({ ...data, ...base, condition: "guided" });
    case "guidance-unguided":
      return requireGuidance({ ...base, condition: "unguided" });
    case "guidance-continuation":
      return requireGuidance({ ...data, ...base, condition: "continuation" });
    case "guidance-custom-role":
      return requireGuidance({ ...data, ...base, condition: "custom-role" });
    case "guidance-attestation":
      requireGuidance({ ...data, ...base, condition: "attestation" });
      if (mode === "single-node") await requireAttestationOrder(root, issue, data);
      break;
    case "guidance-sub-owner":
      return requireGuidance({ ...data, ...base, condition: "sub-owner" });
  }
}

export async function readOrderCompletion(
  root: string,
  issue: string,
  role: z.infer<typeof OrderRole>
) {
  const record = RecordedOrder.parse(await readEvidence(root, "snapshots/completed/steps.json"));
  if (record.issue !== issue) throw new Error("step evidence names the wrong issue");
  const task = record.tasks.find(({ task: id }) => id === "inventory");
  const completed = task?.steps.filter(
    (step) =>
      step.kind === "step" && step.role === role && step.ended_at && step.result === "passed"
  );
  const report = completed?.[0];
  if (completed?.length !== 1 || !report?.session) {
    throw new Error(`${issue}: captured no unique completed ${role} session`);
  }
  if (!Session.safeParse(report.session).success)
    throw new Error("unsafe staging session identity");
  return { record, report };
}

async function orderReviewBody(
  root: string,
  snapshot: string,
  pull: number,
  head: string,
  transcript: unknown
) {
  const pending = new Set<string>();
  const approved = new Set<number>();
  for (const { message } of stagingTranscript(transcript)) {
    if (message?.role === "assistant") {
      for (const { type, id, name, arguments: args } of messageParts(message)) {
        if (type === "toolCall" && id && name === "legion" && args?.op === "submit_review") {
          pending.add(id);
        }
      }
    } else if (
      message?.role === "toolResult" &&
      message.toolCallId &&
      pending.delete(message.toolCallId) &&
      !message.isError
    ) {
      const text = messageParts(message)
        .map((part) => part.text ?? "")
        .join("");
      let value: unknown;
      try {
        value = JSON.parse(text);
      } catch {
        continue;
      }
      const receipt = ReviewReceipt.safeParse(value);
      if (receipt.success && receipt.data.head === head) approved.add(receipt.data.reviewId);
    }
  }
  const reviews = GitHubReviews.parse(
    await readEvidence(root, `${snapshot}/pr-${pull}-reviews.json`)
  );
  const matches = reviews.filter(
    (review) => review.commit_id === head && review.state === "APPROVED" && approved.has(review.id)
  );
  if (matches.length !== 1 || !matches[0]?.body?.trim()) {
    throw new Error(
      "no review record from the tested session on the recorded pull request and head"
    );
  }
  return matches[0].body;
}

async function checkOrder(
  root: string,
  { issue, target: { repo, mode } }: z.infer<typeof Manifest>,
  data: z.infer<typeof OrderCase>
): Promise<void> {
  const role = OrderRole.parse(data.case.slice("order-".length));
  const { record, report } = await readOrderCompletion(root, issue, role);
  const snapshot = "snapshots/completed";
  const transcript = await readEvidence(root, `${snapshot}/sessions/${report.session}.json`);
  let received = report.report;
  if (role === "implementer") {
    if (!data.file || report.repo !== repo || !Commit.safeParse(report.end_commit).success) {
      throw new Error(
        "the implementation record has no commit and assigned file in the run's staging repository"
      );
    }
    const file = ImplementationFile.parse(
      await readEvidence(root, `${snapshot}/implementation-file.json`)
    );
    if (file.repo !== repo || file.commit !== report.end_commit || file.path !== data.file) {
      throw new Error(
        "the captured implementation file does not match the recorded head and assigned path"
      );
    }
    received = file.text;
  } else if (mode === "single-node" && role === "reviewer") {
    if (report.repo !== repo || !report.pull_request || !report.end_commit) {
      throw new Error("the review step names no pull request and head in the test repository");
    }
    received = await orderReviewBody(
      root,
      snapshot,
      report.pull_request,
      Commit.parse(report.end_commit),
      transcript
    );
    // A review writes to GitHub directly, not to the Dispatch handoff table.
    report.report = received;
  } else if (mode === "single-node") {
    if (!z.uuid().safeParse(report.report).success) {
      throw new Error("the completed role has no Dispatch handoff from the tested session");
    }
    const handoff = Handoff.parse(
      await readEvidence(root, `${snapshot}/handoff-bodies/${report.report}.json`)
    );
    if (
      handoff.id !== report.report ||
      handoff.issue_key !== issue ||
      handoff.step_session !== report.session
    ) {
      throw new Error("the Dispatch handoff does not belong to the tested session and issue");
    }
    received = handoff.body;
  }
  requireOrder({
    kind: role,
    task: "inventory",
    issue,
    session: report.session,
    record,
    work: { expected: data.marker, received },
    submittedSteps: orderSteps[role].split(" "),
    messages: agentMessages(transcript),
  });
}

export async function checkCapturedWorkflow(runDir: string, caseName: string): Promise<string> {
  const root = await realpath(runDir);
  const manifest = Manifest.parse(await readEvidence(root, "manifest.json"));
  const data = WorkflowCase.parse(await readEvidence(root, "case.json"));
  if (data.case !== caseName || !manifest.title.startsWith(`[staging-run ${caseName} `)) {
    throw new Error("the requested case does not match the captured run");
  }
  if ("owner" in data) await checkGuidance(root, manifest, data);
  else await checkOrder(root, manifest, data);
  return manifest.issue;
}
