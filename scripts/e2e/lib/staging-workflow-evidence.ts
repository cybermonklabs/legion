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
  target: z.object({ project: Project, repo: Repo }),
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
        needs: needs
          .split(/\s+/u)
          .filter((need) => need.startsWith(reference))
          .map((need) => need.slice(reference.length)),
      };
    });
}

function submitsPlan(command: string, issue: string): boolean {
  const [line = ""] = command.trimStart().split("\n", 1);
  const words = (line.match(/(?:[^\s"'\\]+|"[^"]*"|'[^']*')+/gu) ?? []).map((word) =>
    word.replace(/"([^"]*)"|'([^']*)'/gu, (_, double, single) => double ?? single)
  );
  const [program, group, leaf, ref] = words;
  if (program !== "dispatch") return false;
  if (group === "artifact" && leaf === "edit") {
    return ref?.replace(/^dispatch:\/\//u, "") === `${issue}/artifact/plan-md`;
  }
  if (group === "artifact" && leaf === "upload") {
    const args = words.slice(3);
    const flagValue = (flag: string) => {
      const at = args.findLastIndex((arg) => arg === flag || arg.startsWith(`${flag}=`));
      if (at < 0) return undefined;
      return args[at] === flag ? args[at + 1] : args[at]?.slice(flag.length + 1);
    };
    return flagValue("--issue") === issue && flagValue("--name") === "plan.md";
  }
  return (
    (group === "doc-edit" || (group === "artifact" && leaf?.startsWith("-") === true)) &&
    command.includes(issue) &&
    /\bplan(?:\.md|-md)\b/u.test(command)
  );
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
        const command =
          part.name === "bash" && typeof part.arguments?.command === "string"
            ? part.arguments.command.trim()
            : undefined;
        if (
          (part.name === "dispatch_plans" && part.arguments?.project === project) ||
          command === `dispatch plans --project ${project}` ||
          command === `dispatch issue list --project ${project} --status done --plans`
        ) {
          pending.set(part.id, "plans");
        } else if (
          (part.name === "dispatch_artifact" &&
            part.arguments?.issue === issue &&
            part.arguments?.name === "plan.md") ||
          (part.name === "dispatch_doc_edit" &&
            part.arguments?.issue === issue &&
            part.arguments?.artifact === "plan-md") ||
          (command !== undefined && submitsPlan(command, issue))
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
  { issue, target: { project } }: z.infer<typeof Manifest>,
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
    calls: guidanceCalls(transcript, owner, project, earlierIssue, issue, artifact, version.number),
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
      return requireGuidance({ ...data, ...base, condition: "attestation" });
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

async function checkOrder(
  root: string,
  { issue, target: { repo } }: z.infer<typeof Manifest>,
  data: z.infer<typeof OrderCase>
): Promise<void> {
  const role = OrderRole.parse(data.case.slice("order-".length));
  const { record, report } = await readOrderCompletion(root, issue, role);
  const snapshot = "snapshots/completed";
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
  }
  const transcript = await readEvidence(root, `${snapshot}/sessions/${report.session}.json`);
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
