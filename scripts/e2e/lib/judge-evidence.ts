import { randomUUID } from "node:crypto";
import { open } from "node:fs/promises";
import { isAbsolute } from "node:path";
import { parseArgs } from "node:util";
import { z } from "zod";

const id = z.string().regex(/^[A-Za-z0-9_-]{1,100}$/u);
const issue = z.string().regex(/^[A-Z][A-Z0-9]{0,9}-[1-9][0-9]{0,11}$/u);
const revision = z.string().regex(/^[a-f0-9]{40}$/u);
const digest = z.string().regex(/^sha256:[a-f0-9]{64}$/u);
const seq = z.number().int().positive().safe();
const count = z.number().int().nonnegative().safe();
const status = z.number().int().min(100).max(599);
const modelId = z.string().regex(/^[a-z0-9-]+\/[a-z0-9][a-z0-9._-]*$/u);
const document = z.strictObject({ issue, artifact: id, version: seq });
const rig = z.strictObject({
  daemon: revision,
  dispatch: revision,
  cli: revision,
  envoy: revision,
  image: digest,
  agentBundle: digest,
  credentialRoute: id,
});
const task = z.strictObject({
  id,
  role: id,
  needs: z.array(id).max(20),
  attests: z.array(id).max(20),
  agent: id.nullable(),
  model: modelId.nullable(),
  reason: z.boolean(),
});
const attempt = z.strictObject({
  task: id,
  role: id,
  attempt: id,
  launch: seq,
  document,
  session: id,
  agent: id,
  model: modelId,
  started: seq,
  delivery: id,
  report: z.strictObject({ id, at: seq, head: revision, passed: z.boolean() }).nullable(),
});
const planRoute = z.strictObject({
  kind: z.enum(["earlier-plan", "write-request", "write-response"]),
  at: seq,
  operation: id,
  issue,
  session: id,
  status: status.nullable(),
  document: document.nullable(),
});

export const evidenceSchema = z.strictObject({
  ticket: id,
  fixture: id,
  issue,
  rig,
  applied: z.boolean(),
  plan: z.strictObject({ document, tasks: z.array(task).min(1).max(20) }).optional(),
  execution: z
    .strictObject({
      attempts: z.array(attempt).max(100),
      complete: z.boolean(),
      absentWaits: count,
      absentReports: count,
      markers: count,
      markerHead: revision.nullable(),
    })
    .optional(),
  owner: z
    .strictObject({
      session: id,
      parent: issue.nullable(),
      catchUp: id,
      prompt: id,
      headerCount: count,
      guidanceCount: count,
      ordered: z.boolean(),
      roleCount: count,
      workersEqual: z.boolean(),
      workerGuidanceCount: count,
      routes: z.array(planRoute).max(100),
      cited: document.nullable(),
    })
    .optional(),
  earlier: z.strictObject({ document, finished: z.boolean() }).optional(),
  continuation: z.strictObject({ earlier: attempt, next: attempt }).optional(),
  customRole: z.strictObject({ role: id, origin: z.enum(["repository", "plan"]) }).optional(),
  checked: z
    .strictObject({
      producer: attempt,
      checker: attempt,
      consumer: attempt.nullable(),
      heldAt: seq.nullable(),
      consumerInputs: z.array(id).max(20),
      checkerAuthoredProducer: z.boolean(),
    })
    .optional(),
});

type Document = z.infer<typeof document>;
export type PlanTask = z.infer<typeof task>;
export type Attempt = z.infer<typeof attempt>;
export type Evidence = z.infer<typeof evidenceSchema>;
type Check = "v-order-judge" | "v-guidance-judge";
type Observations = Readonly<Record<string, boolean>>;

export type FixtureInput = {
  mode: "agents" | "engine" | "composition" | "trace";
  spec: string;
  plan?: string;
  seedPlan?: string;
  guidance?: string;
  parent?: boolean;
  continuation?: boolean;
  roleFile?: { name: string; text: string };
  marker?: string;
  path?: string;
  testedTask?: string;
  fault?:
    | "drop-report"
    | "absent-wait"
    | "drop-guidance"
    | "drop-role"
    | "drop-read-result"
    | "drop-write"
    | "read-after-write";
};

export type Scenario = {
  name: string;
  input: FixtureInput;
  rejects?: string;
  controlReady?: readonly string[];
  observe: (receipt: Evidence) => Observations;
};

export type FixtureRequest = FixtureInput & {
  check: Check;
  subject: string;
  fixture: string;
  ticket: string;
};
type Execute = (request: FixtureRequest) => Promise<unknown>;
type CaseResult = {
  name: string;
  passed: boolean;
  control?: { assertion: string; rejected: boolean };
  observations?: Observations;
  receipt?: Evidence;
  error?: "invalid-receipt" | "fixture-exit" | "wrong-subject-or-rig" | "wrong-fixture";
};

export function sameDocument(a: Document | null | undefined, b: Document | null | undefined) {
  return (
    a != null &&
    b != null &&
    a.issue === b.issue &&
    a.artifact === b.artifact &&
    a.version === b.version
  );
}

export function controlPassed(assertion: string, observed: Observations, applied: boolean) {
  return applied && observed[assertion] === false;
}

export function successful(status: number | null): boolean {
  return status !== null && status >= 200 && status < 300;
}

export function planBlock(
  taskId: string,
  role: string,
  body: string,
  fields: Record<string, string | undefined> = {}
) {
  const attributes = { role, size: "5", ...fields };
  const attrs = Object.entries(attributes)
    .filter((entry): entry is [string, string] => entry[1] !== undefined)
    .map(([key, value]) => `${key}=${JSON.stringify(value)}`)
    .join(" ");
  return `:::plan_task{#${taskId} ${attrs}}\n${body}\n:::\n`;
}

export function taskRef(taskId: string) {
  return `dispatch://{{ISSUE}}/artifact/plan-md#b-${taskId}`;
}

export function dependsOn(tasks: readonly PlanTask[], from: string, target: string) {
  const byId = new Map(tasks.map((task) => [task.id, task]));
  const pending = [from];
  const seen = new Set(pending);
  while (pending.length) {
    const task = byId.get(pending.pop() ?? "");
    if (!task) continue;
    for (const need of [...task.needs, ...task.attests]) {
      if (need === target) return true;
      if (!seen.has(need)) {
        seen.add(need);
        pending.push(need);
      }
    }
  }
  return false;
}

export async function runJudge(options: {
  check: Check;
  subject: string;
  output: string;
  scenarios: readonly Scenario[];
  execute: Execute;
  selected?: string;
  skip?: { fixture: "sub-owner"; issue: "INFRA-4117"; closedPR: 8702; removalPR: 14171 };
}) {
  const cases: CaseResult[] = [];
  const output = await open(options.output, "wx", 0o600);
  const selected = options.scenarios.filter(
    (test) => options.selected === undefined || test.name === options.selected
  );
  const issues = new Set<string>();
  let commonRig: Evidence["rig"] | undefined;
  let passed = false;
  try {
    if (revision.safeParse(options.subject).success && selected.length > 0) {
      for (const test of selected) {
        if (!test.rejects && cases.some((result) => result.control && !result.passed)) break;
        const result: CaseResult = { name: test.name, passed: false };
        if (test.rejects) result.control = { assertion: test.rejects, rejected: false };
        cases.push(result);
        try {
          const ticket = randomUUID();
          const raw = await options.execute({
            ...test.input,
            check: options.check,
            subject: options.subject,
            fixture: test.name,
            ticket,
          });
          const parsed = evidenceSchema.safeParse(raw);
          if (!parsed.success) {
            result.error = "invalid-receipt";
            continue;
          }
          const receipt = parsed.data;
          if (
            receipt.fixture !== test.name ||
            receipt.ticket !== ticket ||
            issues.has(receipt.issue)
          ) {
            result.error = "wrong-fixture";
            continue;
          }
          issues.add(receipt.issue);
          const { daemon, dispatch, cli, envoy } = receipt.rig;
          if (
            [daemon, dispatch, cli, envoy].some((ref) => ref !== options.subject) ||
            (commonRig && JSON.stringify(commonRig) !== JSON.stringify(receipt.rig))
          ) {
            result.error = "wrong-subject-or-rig";
            continue;
          }
          commonRig = receipt.rig;
          const observed = test.observe(receipt);
          result.observations = observed;
          result.receipt = receipt;
          const ready = test.controlReady?.every((name) => observed[name] === true) ?? true;
          result.passed = test.rejects
            ? controlPassed(test.rejects, observed, receipt.applied && ready)
            : !receipt.applied &&
              Object.values(observed).length > 0 &&
              Object.values(observed).every(Boolean);
          if (result.control) result.control.rejected = result.passed;
        } catch {
          result.error = "fixture-exit";
        }
      }
      passed = cases.length === selected.length && cases.every((result) => result.passed);
    }
  } finally {
    try {
      await output.writeFile(
        `${JSON.stringify(
          {
            check: options.check,
            subject: revision.safeParse(options.subject).success ? options.subject : null,
            complete: options.selected === undefined && passed,
            passed,
            ...(options.skip && { conditional: [options.skip] }),
            cases,
          },
          null,
          2
        )}\n`
      );
    } finally {
      await output.close();
    }
  }
  return passed ? 0 : 1;
}

async function receiveFixture(runner: string, request: FixtureRequest) {
  const child = Bun.spawn([runner], {
    stdin: Buffer.from(JSON.stringify(request)),
    stdout: "pipe",
    stderr: "ignore",
    timeout: 900_000,
  });
  const reader = child.stdout.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    for (;;) {
      const item = await reader.read();
      if (item.done) break;
      size += item.value.length;
      if (size > 64 * 1024) throw new Error("oversized fixture receipt");
      chunks.push(item.value);
    }
  } catch (error) {
    child.kill();
    await child.exited;
    throw error;
  } finally {
    reader.releaseLock();
  }
  if ((await child.exited) !== 0) throw new Error("fixture runner failed");
  return JSON.parse(Buffer.concat(chunks).toString("utf8")) as unknown;
}

export async function judgeMain(
  check: Check,
  scenarios: () => Scenario[],
  skip?: Parameters<typeof runJudge>[0]["skip"]
) {
  try {
    const { values } = parseArgs({
      options: { summary: { type: "string" }, case: { type: "string" } },
      strict: true,
    });
    const subject = process.env.JUDGE_SUBJECT ?? "";
    const runner = process.env.JUDGE_FIXTURE_RUNNER;
    if (!values.summary) return 2;
    const available = scenarios();
    return await runJudge({
      check,
      subject,
      scenarios: available,
      output: values.summary,
      selected: values.case,
      skip,
      execute: (request) => {
        if (!runner || !isAbsolute(runner)) throw new Error("no external fixture runner");
        return receiveFixture(runner, request);
      },
    });
  } catch {
    return 2;
  }
}
