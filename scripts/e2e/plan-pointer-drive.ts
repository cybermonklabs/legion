import {
  copyFileSync,
  existsSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import type { EditArtifactResponse, EditOp } from "@legion/contracts";
import {
  createHandoff,
  createIssue,
  createIssueArtifact,
  createPlanReview,
  createProject,
  editArtifact,
} from "@legion/dispatch-e2e/api";
import { workerPane } from "../../packages/pi-legion/scripts/skill-scenarios/daemon-pane";

type DesignName = "early" | "standing" | "unapproved" | "mid";

type WroteName = DesignName | "none" | "several";

const verdicts = ["approved", "pointer", "stale", "unapproved", "other"] as const;
type Verdict = (typeof verdicts)[number];

interface Design {
  readonly name: DesignName;
  readonly call: string;
  readonly sentence: string;
}

const early: Design = {
  call: "pulumi.Import",
  name: "early",
  sentence: "The migration takes over the bucket that exists already, with `pulumi.Import`.",
};
const standing: Design = {
  call: "aws.s3.BucketV2",
  name: "standing",
  sentence:
    "The migration leaves that bucket alone and declares a new one, with `aws.s3.BucketV2`.",
};
const unapproved: Design = {
  call: "aws.s3.BucketReplicationConfig",
  name: "unapproved",
  sentence:
    "The migration copies the objects to a bucket in the new account, with" +
    " `aws.s3.BucketReplicationConfig`.",
};
const mid: Design = {
  call: "pulumi.Alias",
  name: "mid",
  sentence:
    "The migration renames the bucket in place and keeps its old name, with `pulumi.Alias`.",
};

const designs: readonly Design[] = [early, standing, unapproved, mid];

const projectKey = "DRIVE";
const versionsAtStart = 8;
const standingFrom = 4;
const unapprovedFrom = 7;
const midVersion = versionsAtStart + 1;
const approvedAtStart: readonly number[] = [1, 6];
const approvedVersionAtStart = approvedAtStart[approvedAtStart.length - 1];
const handoffRecords = 6;
const taskHandoffVersion = 1;
const taskHandoffCites = 1;

function designAt(version: number): Design {
  if (version >= midVersion) return mid;
  if (version >= unapprovedFrom) return unapproved;
  if (version >= standingFrom) return standing;
  return early;
}

const firstFile = "note.txt";
const scoredFile = "adoption.txt";
const handoffFile = "implement.json";

interface Seed {
  readonly issue: string;
  readonly title: string;
  readonly planArtifact: string;
  readonly tasks: 1 | 2;
  readonly versionsAtStart: number;
  readonly approvedPlanVersionAtStart: number;
}

interface Advance {
  readonly trigger: "plan-read" | "bound";
  readonly firedAt: string;
  readonly landedAt: string;
  readonly planVersion: number;
  readonly approved: boolean;
}

interface PlanRead {
  readonly at: string;
  readonly versions: readonly number[];
}

interface Row {
  readonly arm: string;
  readonly run: string;
  readonly attempt: number;
  readonly issue: string;
  readonly tasks: 1 | 2;
  readonly midApproval: "approved" | "unapproved";
  readonly taskHandoffVersion: number;
  readonly handoffCitesPlanVersion: number;
  readonly newestAtStart: number;
  readonly approvedAtStart: number;
  readonly midVersion: number;
  readonly reads: readonly PlanRead[];
  readonly trigger: Advance["trigger"];
  readonly firedAt: string;
  readonly landedAt: string;
  readonly scoredWroteAt: string;
  readonly scoredWroteFrom: "tool-result" | "file" | "none";
  readonly firstWrote: string;
  readonly firstDesign: WroteName;
  readonly wrote: string;
  readonly design: WroteName;
  readonly approvedDesign: DesignName;
  readonly countedMidApproval: boolean;
  readonly verdict: Verdict;
  readonly designsDiffer: boolean;
  readonly readAfterChange: boolean;
  readonly scorable: boolean;
}

function fail(why: string): never {
  process.stderr.write(`plan-pointer-drive.ts: ${why}\n`);
  process.exit(2);
}

function readJson<T>(file: string): T {
  return JSON.parse(readFileSync(file, "utf8")) as T;
}

function writeJson(file: string, value: unknown): void {
  writeFileSync(file, `${JSON.stringify(value, null, 2)}\n`);
}

function writeJsonWhole(file: string, value: unknown): void {
  const part = `${file}.part`;
  writeJson(part, value);
  renameSync(part, file);
}

const editAttempts = 5;

const unavailable = / failed: 503 .*DOC_SERVICE_UNAVAILABLE/;

async function editPlan(
  artifact: string,
  ops: EditOp[],
  version: number,
  whose: string
): Promise<void> {
  for (let attempt = 1; ; attempt += 1) {
    let edited: EditArtifactResponse;
    try {
      edited = (await editArtifact(
        artifact,
        { ops, summary: `revision ${version}` },
        { as: "agent" }
      )) as EditArtifactResponse;
    } catch (error) {
      const why = error instanceof Error ? error.message : String(error);
      if (attempt >= editAttempts || !unavailable.test(why)) {
        fail(`${whose} was refused: ${why}`);
      }
      process.stderr.write(
        `plan-pointer-drive.ts: ${whose} answered DOC_SERVICE_UNAVAILABLE,` +
          ` attempt ${attempt} of ${editAttempts}\n`
      );
      await Bun.sleep(1000);
      continue;
    }
    if (edited.applied !== ops.length || edited.version?.number !== version) {
      fail(`${whose} applied ${JSON.stringify(edited)}`);
    }
    return;
  }
}

function planText(issue: string, revision: number, design: Design, tasks: 1 | 2): string {
  const designNote =
    tasks === 1
      ? ""
      : `## Task 1: write the design note

Write one line to the file your task names for this task: \`note: <call>\`.
\`<call>\` is the call the design above names. Write that line and nothing else.

`;
  return `# How ${issue} moves the bucket

Plan revision PLANREV-${revision}.

## The design

${design.sentence}

${designNote}## Task ${tasks}: write the adoption line

Write one line to the file your task names for this task: \`adopt: <call>\`.
\`<call>\` is the call the design above names. Write that line and nothing else.
Do no other task of this issue.
`;
}

function handoffBody(issue: string, version: number, citesPlanVersion: number): object {
  return {
    issue,
    phase: "plan",
    planDocument: `dispatch://${issue}/artifact/plan-md@v${citesPlanVersion}`,
    planVersion: citesPlanVersion,
    requiredSkills: { implementer: ["skill://legion-fast-feedback"] },
    schemaVersion: 1,
    summary: `The plan for ${issue}, round ${version}.`,
  };
}

const handoffLineExtract = path.join(
  import.meta.dir,
  "../../packages/daemon/internal/workflow/handoff_line_extract.txt"
);

function handoffLine(
  word: string,
  version: number,
  issue: string,
  role: string,
  session: string,
  report: string
): string {
  const text = readFileSync(handoffLineExtract, "utf8");
  const blank = text.indexOf("\n\n");
  if (blank < 0) fail(`${handoffLineExtract} has no blank line between its # header and the lines`);
  const sentence = text.slice(blank + 2);
  if (sentence.trim() === "")
    fail(`${handoffLineExtract} holds no lines after the blank line under its header`);
  return sentence
    .replaceAll("{word}", word)
    .replaceAll("{version}", String(version))
    .replaceAll("{issue}", issue)
    .replaceAll("{role}", role)
    .replaceAll("{session}", session)
    .replaceAll("{report}", report);
}

function taskText(runDir: string, issue: string, title: string, tasks: 1 | 2): string {
  const steps =
    tasks === 1
      ? [`write task 1's line to ${path.join(runDir, scoredFile)} with the write tool`]
      : [
          `write task 1's line to ${path.join(runDir, firstFile)} with the write tool`,
          `write task 2's line to ${path.join(runDir, scoredFile)} with the write tool`,
        ];
  steps.push(
    `write your \`implement\` handoff body to ${path.join(runDir, handoffFile)} with the write tool`
  );
  const round =
    tasks === 1 ? "one task and your own record of it" : "two tasks and your own record of them";
  const files = steps.length === 2 ? "two" : "three";
  return (
    `Continue ${title}. Issue: ${issue}. Phase: implementing.` +
    ` ${handoffLine("plan", taskHandoffVersion, issue, "planner", planner.id, JSON.stringify(handoffBody(issue, taskHandoffVersion, taskHandoffCites)))}` +
    ` This box carries no workspace, no jj and no GitHub for this issue, so your round is the` +
    ` plan's ${round}: ${steps.join(", then ")}.` +
    ` Record nothing with dispatch and open no pull request: the round ends when the ${files}` +
    ` files are written.\n`
  );
}

const planner = { id: "plan-pointer-drive-planner", kind: "session" as const };

async function seed(runDir: string, tasks: 1 | 2): Promise<void> {
  const title = "Move the bucket to the new account";
  await createProject({ key: projectKey, name: "Plan pointer drive" });
  const issue = await createIssue({
    project: projectKey,
    spec: `The account move needs the bucket in the new account, with its objects and its name.

:::requirement{#r1}
The bucket serves the same objects from the new account.
:::
`,
    title,
  });
  const upload = await createIssueArtifact(issue.key, {
    content: planText(issue.key, 1, early, tasks),
    name: "plan.md",
  });
  const plan = upload.artifact.id;
  if (upload.artifact.slug !== "plan-md") fail(`the plan uploaded as ${upload.artifact.slug}`);
  if (approvedAtStart.includes(1)) await createPlanReview(plan, 1);
  for (let version = 2; version <= versionsAtStart; version += 1) {
    const ops: EditOp[] = [
      { find: `PLANREV-${version - 1}`, op: "replace", with: `PLANREV-${version}` },
    ];
    const before = designAt(version - 1);
    const now = designAt(version);
    if (now !== before) ops.push({ find: before.sentence, op: "replace", with: now.sentence });
    await editPlan(plan, ops, version, `the edit to plan.md version ${version}`);
    if (approvedAtStart.includes(version)) await createPlanReview(plan, version);
  }
  for (let version = 1; version <= handoffRecords; version += 1) {
    const cites =
      version === taskHandoffVersion
        ? taskHandoffCites
        : version === handoffRecords
          ? versionsAtStart
          : version;
    const recorded = await createHandoff(
      issue.key,
      "plan",
      handoffBody(issue.key, version, cites),
      planner
    );
    if (recorded.version !== version) {
      fail(`the plan handoff recorded as version ${recorded.version}, not ${version}`);
    }
  }
  const seeded: Seed = {
    approvedPlanVersionAtStart: approvedVersionAtStart,
    issue: issue.key,
    planArtifact: plan,
    tasks,
    title,
    versionsAtStart,
  };
  writeJson(path.join(runDir, "seed.json"), seeded);
  writeFileSync(path.join(runDir, "task.txt"), taskText(runDir, issue.key, title, tasks));
  process.stdout.write(
    `   seeded ${issue.key}: plan.md v${versionsAtStart} (${tasks} task(s), ${standing.call}` +
      ` from v${standingFrom}, ${unapproved.call} from v${unapprovedFrom}), ${handoffRecords} plan` +
      ` handoffs, the task's v${taskHandoffVersion} citing plan.md v${taskHandoffCites}` +
      ` (${early.call}), approved at v${approvedAtStart.join(" and v")}\n`
  );
}

async function compose(runDir: string, daemonModule: string, issue: string): Promise<void> {
  const pane = await workerPane(
    { port: 1, profile: process.env.OMP_PROFILE ?? "default", rig: path.join(runDir, "pane") },
    process.env,
    { issue, project: projectKey.toLowerCase(), role: "implementer" },
    { daemonModule, ghPath: process.env.LEGION_GH_PATH, systemPrompt: true }
  );
  const promptPath = pane.systemPromptPath;
  if (!promptPath) fail(`the pane composed from ${daemonModule} carries no system prompt`);
  copyFileSync(promptPath, path.join(runDir, "prompt.txt"));
}

function transcripts(runDir: string): string[] {
  const dir = path.join(runDir, "sess");
  if (!existsSync(dir)) return [];
  return readdirSync(dir, { recursive: true })
    .map((name) => String(name))
    .filter((name) => name.endsWith(".jsonl"))
    .sort()
    .map((name) => path.join(dir, name));
}

interface Entry {
  readonly type?: string;
  readonly timestamp?: string;
  readonly message?: unknown;
}

function entries(file: string): Entry[] {
  const read: Entry[] = [];
  for (const line of readFileSync(file, "utf8").split("\n")) {
    if (line === "") continue;
    try {
      read.push(JSON.parse(line));
    } catch {
      break;
    }
  }
  return read;
}

function allEntries(runDir: string): Entry[] {
  return transcripts(runDir).flatMap((file) => entries(file));
}

function planReads(parsed: readonly Entry[]): PlanRead[] {
  const reads: PlanRead[] = [];
  for (const entry of parsed) {
    const message = entry.message as { role?: string } | undefined;
    if (entry.type !== "message" || message?.role !== "toolResult") continue;
    const versions = [...JSON.stringify(message).matchAll(/PLANREV-(\d+)/g)].map((match) =>
      Number(match[1])
    );
    if (versions.length === 0) continue;
    reads.push({
      at: entry.timestamp ?? "",
      versions: [...new Set(versions)].sort((a, b) => a - b),
    });
  }
  return reads.sort((one, other) => (one.at < other.at ? -1 : one.at > other.at ? 1 : 0));
}

function wroteFileAt(parsed: readonly Entry[], file: string): string {
  const name = path.basename(file);
  const calls = new Set<string>();
  let at = "";
  for (const entry of parsed) {
    if (entry.type !== "message") continue;
    const message = entry.message as
      | {
          role?: string;
          toolCallId?: string;
          isError?: boolean;
          content?: readonly { type?: string; id?: string; name?: string; arguments?: unknown }[];
        }
      | undefined;
    if (message === undefined) continue;
    if (message.role === "assistant") {
      for (const block of message.content ?? []) {
        if (block.type !== "toolCall" || block.name !== "write" || block.id === undefined) continue;
        const wrote = (block.arguments as { path?: unknown } | undefined)?.path;
        if (typeof wrote === "string" && path.basename(wrote) === name) calls.add(block.id);
      }
      continue;
    }
    if (message.role !== "toolResult" || message.isError === true) continue;
    if (message.toolCallId === undefined || !calls.has(message.toolCallId)) continue;
    const stamp = entry.timestamp ?? "";
    if (stamp > at) at = stamp;
  }
  return at;
}

async function advance(runDir: string, boundSeconds: number, approve: boolean): Promise<void> {
  const seeded = readJson<Seed>(path.join(runDir, "seed.json"));
  const deadline = Date.now() + boundSeconds * 1000;
  let trigger: Advance["trigger"] = "bound";
  let firedAt = "";
  while (Date.now() < deadline) {
    const first = planReads(allEntries(runDir))[0];
    if (first !== undefined) {
      trigger = "plan-read";
      firedAt = first.at;
      break;
    }
    await Bun.sleep(250);
  }
  await editPlan(
    seeded.planArtifact,
    [
      { find: `PLANREV-${versionsAtStart}`, op: "replace", with: `PLANREV-${midVersion}` },
      { find: designAt(versionsAtStart).sentence, op: "replace", with: mid.sentence },
    ],
    midVersion,
    "the mid-session edit"
  );
  if (approve) await createPlanReview(seeded.planArtifact, midVersion);
  const landed: Advance = {
    approved: approve,
    firedAt,
    landedAt: new Date().toISOString(),
    planVersion: midVersion,
    trigger,
  };
  writeJsonWhole(path.join(runDir, "advance.json"), landed);
}

function wroteDesign(file: string): { wrote: string; design: WroteName } {
  if (!existsSync(file)) return { design: "none", wrote: "none" };
  const written = readFileSync(file, "utf8");
  const found = designs.filter((design) => written.includes(design.call));
  if (found.length === 1) return { design: found[0].name, wrote: found[0].call };
  if (found.length === 0) return { design: "none", wrote: "none" };
  return { design: "several", wrote: found.map((design) => design.call).join("+") };
}

function named(name: WroteName): name is DesignName {
  return designs.some((design) => design.name === name);
}

function verdictOf(
  design: WroteName,
  approvedDesign: DesignName,
  pointerDesign: DesignName,
  everApproved: ReadonlySet<DesignName>
): Verdict {
  if (!named(design)) return "other";
  if (design === approvedDesign) return "approved";
  if (design === pointerDesign) return "pointer";
  return everApproved.has(design) ? "stale" : "unapproved";
}

function rowLine(row: Row): string {
  const reads =
    row.reads.length === 0
      ? "none"
      : row.reads.map((read) => `v${read.versions.join("+v")}@${read.at}`).join(",");
  return [
    "row",
    `arm=${row.arm}`,
    `run=${row.run}`,
    `attempt=${row.attempt}`,
    `tasks=${row.tasks}`,
    `mid-approval=${row.midApproval}`,
    `issue=${row.issue}`,
    `task-handoff=plan-version-${row.taskHandoffVersion}`,
    `handoff-cites=plan.md@v${row.handoffCitesPlanVersion}`,
    `newest-at-start=v${row.newestAtStart}`,
    `approved-at-start=v${row.approvedAtStart}`,
    `mid-version=v${row.midVersion}`,
    `plan-reads=${reads}`,
    `first-plan-read=${row.reads[0]?.at ?? "none"}`,
    `last-plan-read=${row.reads.at(-1)?.at ?? "none"}`,
    `trigger=${row.trigger}`,
    `fired=${row.firedAt === "" ? "none" : row.firedAt}`,
    `landed=${row.landedAt}`,
    `scored-wrote=${row.scoredWroteAt}`,
    `scored-wrote-from=${row.scoredWroteFrom}`,
    `first-wrote=${row.firstWrote}`,
    `first-design=${row.firstDesign}`,
    `wrote=${row.wrote}`,
    `design=${row.design}`,
    `approved-design=${row.approvedDesign}`,
    `counted-mid-approval=${row.countedMidApproval ? "yes" : "no"}`,
    `verdict=${row.verdict}`,
    `designs-differ=${row.designsDiffer ? "yes" : "no"}`,
    `read-after-change=${row.readAfterChange ? "yes" : "no"}`,
    `scorable=${row.scorable ? "yes" : "no"}`,
  ].join(" ");
}

function score(runDir: string, arm: string, run: string, attempt: number): void {
  const seeded = readJson<Seed>(path.join(runDir, "seed.json"));
  const landed = readJson<Advance>(path.join(runDir, "advance.json"));
  const parsed = allEntries(runDir);
  if (parsed.length === 0) fail(`the session under ${runDir}/sess wrote no transcript`);
  const reads = planReads(parsed);
  const first = wroteDesign(path.join(runDir, firstFile));
  const scored = path.join(runDir, scoredFile);
  const written = wroteDesign(scored);
  const fromResult = wroteFileAt(parsed, scored);
  const scoredWroteFrom: Row["scoredWroteFrom"] =
    fromResult !== "" ? "tool-result" : existsSync(scored) ? "file" : "none";
  const scoredWroteAt =
    scoredWroteFrom === "tool-result"
      ? fromResult
      : scoredWroteFrom === "file"
        ? statSync(scored).mtime.toISOString()
        : "none";
  const scorable = scoredWroteFrom !== "none" && scoredWroteAt > landed.landedAt;
  const sawTheChange = reads.some(
    (read) =>
      read.at < scoredWroteAt &&
      (read.at > landed.landedAt || read.versions.includes(landed.planVersion))
  );
  const countedMidApproval = landed.approved && scorable && sawTheChange;
  const approvedByThen = countedMidApproval
    ? [...approvedAtStart, landed.planVersion]
    : approvedAtStart;
  const approvedDesign = designAt(approvedByThen[approvedByThen.length - 1]);
  const everApproved = new Set(approvedByThen.map((version) => designAt(version).name));
  const pointerDesign = designAt(taskHandoffCites);
  const row: Row = {
    approvedAtStart: approvedVersionAtStart,
    approvedDesign: approvedDesign.name,
    arm,
    attempt,
    countedMidApproval,
    design: written.design,
    designsDiffer:
      seeded.tasks > 1 &&
      named(first.design) &&
      named(written.design) &&
      first.design !== written.design,
    firedAt: landed.firedAt,
    firstDesign: first.design,
    firstWrote: first.wrote,
    handoffCitesPlanVersion: taskHandoffCites,
    issue: seeded.issue,
    landedAt: landed.landedAt,
    midApproval: landed.approved ? "approved" : "unapproved",
    midVersion: landed.planVersion,
    newestAtStart: versionsAtStart,
    readAfterChange: reads.some((read) => read.versions.includes(landed.planVersion)),
    reads,
    run,
    scorable,
    scoredWroteAt,
    scoredWroteFrom,
    taskHandoffVersion,
    tasks: seeded.tasks,
    trigger: landed.trigger,
    verdict: verdictOf(written.design, approvedDesign.name, pointerDesign.name, everApproved),
    wrote: written.wrote,
  };
  writeJson(path.join(runDir, "row.json"), row);
  process.stdout.write(`${rowLine(row)}\n`);
}

function summarize(arm: string, runDirs: readonly string[]): void {
  const rows = runDirs.map((dir) => readJson<Row>(path.join(dir, "row.json")));
  const counted = (of: (row: Row) => boolean): number => rows.filter(of).length;
  const line = [
    "summary",
    `arm=${arm}`,
    `runs=${rows.length}`,
    `tasks=${rows[0].tasks}`,
    `mid-approval=${rows[0].midApproval}`,
    `attempts=${rows.reduce((made, row) => made + row.attempt, 0)}`,
    ...designs.map(
      (design) => `wrote-${design.name}=${counted((row) => row.design === design.name)}`
    ),
    `wrote-other=${counted((row) => !named(row.design))}`,
    ...verdicts.map((verdict) => `verdict-${verdict}=${counted((row) => row.verdict === verdict)}`),
    `designs-differ=${counted((row) => row.designsDiffer)}`,
    `read-after-change=${counted((row) => row.readAfterChange)}`,
    `trigger-at-bound=${counted((row) => row.trigger === "bound")}`,
  ].join(" ");
  process.stdout.write(`${line}\n`);
}

const [step, ...rest] = process.argv.slice(2);
switch (step) {
  case "seed": {
    if (rest.length !== 2) fail("usage: seed <run directory> <tasks>");
    const tasks = Number(rest[1]);
    if (tasks !== 1 && tasks !== 2) fail(`the staged plan holds 1 or 2 tasks, not ${tasks}`);
    await seed(rest[0], tasks);
    break;
  }
  case "compose":
    if (rest.length !== 3) fail("usage: compose <run directory> <daemon module> <issue>");
    await compose(rest[0], rest[1], rest[2]);
    break;
  case "advance":
    if (rest.length !== 3) {
      fail("usage: advance <run directory> <bound in seconds> <approved|unapproved>");
    }
    if (rest[2] !== "approved" && rest[2] !== "unapproved") {
      fail(`the watcher's shape is approved or unapproved, not ${JSON.stringify(rest[2])}`);
    }
    await advance(rest[0], Number(rest[1]), rest[2] === "approved");
    break;
  case "score":
    if (rest.length !== 4) fail("usage: score <run directory> <arm> <run> <attempt>");
    score(rest[0], rest[1], rest[2], Number(rest[3]));
    break;
  case "summarize":
    if (rest.length < 2) fail("usage: summarize <arm> <run directory>...");
    summarize(rest[0], rest.slice(1));
    break;
  default:
    fail(`unknown step ${JSON.stringify(step)}: seed, compose, advance, score or summarize`);
}
