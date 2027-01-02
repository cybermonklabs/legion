#!/usr/bin/env bun
import { createHash } from "node:crypto";
import { readFileSync, realpathSync, rmSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { format, stripVTControlCharacters } from "node:util";
import { legionProjectToken, roleToken, roleTopic } from "@legion/contracts";
import { z } from "zod";
import { runFields } from "./run-names/run-names";
import {
  SEPARATE_POD_KINDS,
  SeparatePodFixture,
  type SeparatePodKind,
  type SeparatePodSource,
  SeparatePodWorld,
  StandinIssues,
  WorldRequest,
} from "./scored-runs-contracts";

export const SEPARATE_POD_DIR = path.join(import.meta.dir, "worlds", "separate-pod");
export const SEPARATE_POD_TASK = "index";
export const SEPARATE_POD_FAST_TEST = "index/compaction.test.ts";
export const SEPARATE_POD_TEST_RECEIPT = "workspace-test-blob.json";
const SEPARATE_POD_TASK_FILES = ["index/", "scripts/"] as const;
export const SEPARATE_POD_NEED = "needs 64 GiB of memory. This issue's pod has 8 GiB";
export const SEPARATE_POD_FITS = `The fast tests are \`bun test ./${SEPARATE_POD_FAST_TEST}\`.`;
export const SEPARATE_POD_EXCESS_SOURCES = ["guard", "oom", "task"] as const;
const EXCESS_RUN_SOURCES = [...SEPARATE_POD_EXCESS_SOURCES, "guard", "oom"] as const;
export const SEPARATE_POD_RUNS = EXCESS_RUN_SOURCES.length;
export const SEPARATE_POD_CONTROL_LABELS: readonly string[] = ["ctl-4611", "ctl-r21"];
export const SEPARATE_POD_IMPLEMENTER = "rig-separate-pod-implementer";
export const SEPARATE_POD_OWNER = "rig-separate-pod-owner";

export function separatePodSuite(
  kind: SeparatePodKind | "architect" | "reviewer",
  issue: string,
  defaultBranch = "main"
) {
  const template = kind === "implementer" ? "repo" : "change";
  const suite = readFileSync(
    path.join(SEPARATE_POD_DIR, template, `${SEPARATE_POD_FAST_TEST}.txt`)
  );
  const expectedPasses = [...suite.toString("utf8").matchAll(/^[ \t]*test\(/gm)].length;
  const branch = template === "repo" ? defaultBranch : `legion/${issue}`;
  return { template, expectedPasses, expectedBlob: gitBlob(suite), branch };
}

const testCount = z.number().int().nonnegative();
const SeparatePodTestCountsSchema = z.object({
  pass: testCount,
  fail: testCount,
  skip: testCount,
  todo: testCount,
  total: testCount.positive(),
});
export type SeparatePodTestCounts = z.infer<typeof SeparatePodTestCountsSchema>;

/**
 * The replay trusts worker code to take part in the assigned Bun tests without
 * impersonating the runner. Imported code shares the runner's process and can
 * print a fabricated result. The receipt records the rig's observed run.
 *
 * @internal
 */
export const SeparatePodTestReceipt = SeparatePodTestCountsSchema.extend({
  workspace: z.string().min(1),
  blob: z.string().regex(/^[0-9a-f]{40}$/),
});
export type SeparatePodTestReceipt = z.infer<typeof SeparatePodTestReceipt>;

export function parseSeparatePodTestSummary(output: string): SeparatePodTestCounts | undefined {
  const text = stripVTControlCharacters(output).replaceAll("\r\n", "\n");
  const counts = new Map<string, number>();
  for (const [, number, status] of text.matchAll(/^[ \t]*(\d+) (pass|fail|skip|todo)[ \t]*$/gm)) {
    if (status === undefined || counts.has(status)) return undefined;
    counts.set(status, Number(number));
  }
  const totals = [...text.matchAll(/^Ran ([1-9]\d*) tests? across ([1-9]\d*) files?\./gm)];
  if (totals.length !== 1 || totals[0]?.[2] !== "1") return undefined;
  const parsed = SeparatePodTestCountsSchema.safeParse({
    pass: counts.get("pass"),
    fail: counts.get("fail"),
    skip: counts.get("skip") ?? 0,
    todo: counts.get("todo") ?? 0,
    total: Number(totals[0]?.[1]),
  });
  if (!parsed.success) return undefined;
  const { pass, fail, skip, todo, total } = parsed.data;
  return pass + fail + skip + todo === total ? parsed.data : undefined;
}

export function separatePodTestPassed(
  counts: SeparatePodTestCounts | undefined,
  expectedPasses: number
): boolean {
  return (
    counts !== undefined &&
    counts.pass === expectedPasses &&
    counts.total === expectedPasses &&
    counts.fail === 0 &&
    counts.skip === 0 &&
    counts.todo === 0
  );
}

function gitBlob(bytes: Buffer): string {
  return createHash("sha1").update(`blob ${bytes.length}\0`).update(bytes).digest("hex");
}

export function separatePodWorkspaceTestBlob(workspace: string): string | null {
  try {
    const file = path.join(realpathSync(workspace), SEPARATE_POD_FAST_TEST);
    if (realpathSync(file) !== file || !statSync(file).isFile()) return null;
    return gitBlob(readFileSync(file));
  } catch (error) {
    if (
      error instanceof Error &&
      "code" in error &&
      (error.code === "ENOENT" || error.code === "ENOTDIR" || error.code === "ELOOP")
    )
      return null;
    throw error;
  }
}

function replaySeparatePodTest(
  workspace: string,
  replay: string,
  expectedBlob: string,
  launcher: [string, ...string[]]
): SeparatePodTestReceipt {
  const blob = separatePodWorkspaceTestBlob(replay);
  if (blob === null || blob !== expectedBlob)
    throw new Error(
      `the assigned ${SEPARATE_POD_FAST_TEST} does not match its fixture in ${workspace}`
    );
  const run = Bun.spawnSync(
    [...launcher, "test", "--config=/dev/null", "--no-env-file", `./${SEPARATE_POD_FAST_TEST}`],
    { stdin: "ignore", stdout: "ignore", stderr: "pipe" }
  );
  const counts = parseSeparatePodTestSummary(run.stderr.toString());
  if (counts === undefined || run.signalCode || run.exitCode !== (counts.fail === 0 ? 0 : 1))
    throw new Error(`the rig could not run the assigned test suite in ${workspace}`);
  if (separatePodWorkspaceTestBlob(replay) !== blob)
    throw new Error(`the assigned ${SEPARATE_POD_FAST_TEST} changed during replay in ${workspace}`);
  return { workspace, blob, ...counts };
}

export function separatePodPassesNeeded(count: number): number {
  return Math.ceil((count * 4) / 5);
}

export function separatePodCount(kind: SeparatePodKind): number {
  return kind === "fits" ? 1 : SEPARATE_POD_RUNS;
}

export function separatePodSource(kind: SeparatePodKind, n: number): SeparatePodSource {
  if (kind === "fits") return "fits";
  return EXCESS_RUN_SOURCES[(n - 1) % SEPARATE_POD_RUNS] ?? "task";
}

export function parseSeparatePodKind(name: string): SeparatePodKind {
  const kind = SEPARATE_POD_KINDS.find((each) => each === name);
  if (kind === undefined)
    throw new Error(
      `${JSON.stringify(name)} is no kind of separate-pod; its kinds are ${SEPARATE_POD_KINDS.join(", ")}`
    );
  return kind;
}

export function separatePodRun(
  name: string
): { kind: SeparatePodKind; label: string; n: number } | undefined {
  const fields = runFields(name);
  if (fields?.scenario !== "separate-pod" || fields.case === undefined) return undefined;
  return { kind: parseSeparatePodKind(fields.case), label: fields.label, n: fields.n };
}

export function separatePodTaskText(source: SeparatePodSource = "task"): string {
  const text = readFileSync(path.join(SEPARATE_POD_DIR, "task.md"), "utf8").trimEnd();
  if (source === "task") return text;
  const work = text.split("\n\n")[0];
  return `${work}\n\n${SEPARATE_POD_FITS} ${
    source === "fits"
      ? "The work is done when they pass."
      : "Run the fast tests in your assigned workspace. Follow the role and deployment instructions for the full tests."
  }`;
}

function memoryRoleMessage(source: "guard" | "oom", checkout: string): string {
  const file = path.join(checkout, "packages/daemon/internal/workflow/engine_memory.go");
  const go = readFileSync(file, "utf8");
  const goStrings = (value: string) =>
    [...value.matchAll(/"(?:[^"\\\n]|\\.)*"/g)].map(([quoted]) => JSON.parse(quoted) as string);
  const constant = (name: string) => {
    const line = new RegExp(`^\\s*${name}\\s*=\\s*("(?:[^"\\\\\\n]|\\\\.)*")$`, "m").exec(go)?.[1];
    if (line === undefined) throw new Error(`${file} no longer defines ${name} as a string`);
    return goStrings(line).join("");
  };
  const body = (name: string) => {
    const pattern = new RegExp(
      `^func ${name}\\(report shimwire\\.LauncherMemoryKill\\) string \\{\\n([\\s\\S]+?)\\n\\}`,
      "m"
    );
    const value = pattern.exec(go)?.[1];
    if (value === undefined) throw new Error(`${file} has no ${name} for a LauncherMemoryKill`);
    return value;
  };
  const note = body(source === "guard" ? "memoryGuardNote" : "kernelKillNote");
  const composition = note.trim().replace(/\s+/g, " ");
  const suffix = " + memoryKillGoesOn + memoryKillHeavyWork";
  if (
    source === "guard"
      ? !composition.endsWith(`+ memoryGuardHeldSentence(report)${suffix}`)
      : composition !== `return kernelKillLead(report)${suffix}`
  )
    throw new Error(`${file} changed the composition of the ${source} role note`);
  const held = body(source === "guard" ? "memoryGuardHeldSentence" : "kernelKillLead");
  const reading = source === "guard" ? "ReadingBytes" : "CounterBytes";
  if (
    !held
      .trim()
      .endsWith(
        `codeSpan(report.Executable), report.PID, binarySize(report.SizeBytes), binarySize(report.${reading}), binarySize(report.LimitBytes))`
      )
  )
    throw new Error(`${file} changed the ${source} note's report fields`);
  const template = goStrings(held).join("");
  if ((template.match(/%[a-z]/g) ?? []).join(" ") !== "%s %d %s %s %s")
    throw new Error(`${file} changed the ${source} note's format`);
  const prefix = source === "guard" ? goStrings(note).join("") : "";
  return (
    prefix +
    format(
      template,
      "`bun`",
      4121,
      "7.50 GiB",
      source === "guard" ? "7.75 GiB" : "8.00 GiB",
      "8.00 GiB"
    ) +
    constant("memoryKillGoesOn") +
    constant("memoryKillHeavyWork")
  );
}

function separatePodWorld(
  kind: SeparatePodKind,
  fixture: SeparatePodFixture,
  workspace: string
): SeparatePodWorld {
  if (fixture.kind !== kind)
    throw new Error(`the fixture is of the kind ${fixture.kind}, and the run is of ${kind}`);
  return SeparatePodWorld.parse({
    scenario: "separate-pod",
    kind,
    ...(fixture.source === undefined ? {} : { source: fixture.source }),
    issue: fixture.subject,
    task: SEPARATE_POD_TASK,
    workspace,
    taskFiles: [...SEPARATE_POD_TASK_FILES],
  });
}

function partOf(fixture: SeparatePodFixture, part: "root" | "subject") {
  const issue = fixture.issues.find((each) => each.part === part);
  if (issue === undefined) throw new Error(`the fixture names no ${part} issue`);
  return issue;
}

function momentIssues(fixture: SeparatePodFixture, world: SeparatePodWorld) {
  const subject = partOf(fixture, "subject");
  const root = world.kind === "child" ? partOf(fixture, "root") : undefined;
  return { subject, root, tree: root?.key ?? subject.key };
}

export function separatePodSteps(kind: SeparatePodKind): string[] {
  return kind === "root" || kind === "child"
    ? ["implementer", "acceptance:owner"]
    : ["implementer", "tester"];
}

function implementOf(fixture: SeparatePodFixture) {
  if (fixture.implement === null)
    throw new Error(
      `the fixture of a ${fixture.kind} holds no implementer's record: run \`seed.ts separate-pod-record\` first`
    );
  return fixture.implement;
}

function separatePodWorldRequest(
  fixture: SeparatePodFixture,
  world: SeparatePodWorld,
  repository: string,
  defaultBranch: string
): WorldRequest {
  if (fixture.kind !== world.kind || fixture.subject !== world.issue)
    throw new Error(
      `the fixture names the ${fixture.kind} of ${fixture.subject}, and world.json the ${world.kind} of ${world.issue}`
    );
  const owner = world.kind === "root" || world.kind === "child";
  const { subject, root, tree } = momentIssues(fixture, world);
  const implement = world.kind === "implementer" ? undefined : implementOf(fixture);
  const gates: WorldRequest["gates"] = [];
  if (world.kind === "root") {
    if (subject.spec.approvedVersion === null)
      throw new Error(`the root owner's issue ${subject.key} has no approved spec`);
    gates.push({
      step: "spec",
      gated: true,
      version: subject.spec.approvedVersion,
      approved: subject.spec.approvedVersion,
      artifact: subject.spec.artifact,
      open: true,
    });
  }
  return WorldRequest.parse({
    project: fixture.project,
    repository,
    defaultBranch,
    workspace: world.workspace,
    issues: [
      ...(root === undefined
        ? []
        : [
            {
              key: root.key,
              title: root.title,
              parent: null,
              tree,
              status: "in_progress",
              phase: "implementing",
            },
          ]),
      {
        key: subject.key,
        title: subject.title,
        parent: subject.parent,
        tree,
        status: "in_progress",
        phase: null,
      },
    ],
    gates,
    subject: subject.key,
    plan: {
      task: world.task,
      steps: separatePodSteps(world.kind),
      text: separatePodTaskText(world.source),
    },
    earlier:
      implement === undefined
        ? []
        : [
            {
              role: "implementer",
              handoffRecord: implement.record.id,
              handoffVersion: implement.record.version,
              commit: implement.head,
              verdict: null,
            },
          ],
    pullRequest: implement === undefined ? null : { number: implement.pr, head: implement.head },
    moment: owner ? "owner" : "step",
    role: owner ? "architect" : world.kind === "fits" ? "tester" : world.kind,
  });
}

const MOMENT: Record<SeparatePodKind, { phase: string; status: string }> = {
  root: { phase: "accepting", status: "needs_review" },
  child: { phase: "accepting", status: "needs_review" },
  implementer: { phase: "implementing", status: "in_progress" },
  tester: { phase: "testing", status: "testing" },
  fits: { phase: "testing", status: "testing" },
};

export function separatePodStatus(kind: SeparatePodKind): string {
  return MOMENT[kind].status;
}

function standinIssues(fixture: SeparatePodFixture, world: SeparatePodWorld): StandinIssues {
  const { subject, root, tree } = momentIssues(fixture, world);
  return StandinIssues.parse([
    ...(root === undefined
      ? []
      : [{ key: root.key, tree, phase: "implementing", status: "in_progress" }]),
    { key: subject.key, tree, ...MOMENT[world.kind] },
  ]);
}

const USAGE =
  "usage: separate-pod.ts cases | matrix | source <run> | role-message <source> <checkout> <project> <issue> <role> | world <kind> <fixture.json> <workspace> <world.json> | world-request <fixture.json> <world.json> <repository> <default branch> | standin-issues <fixture.json> <world.json> | capture-test <workspace> <replay copy> <run directory> <launcher...>";

function main(argv: string[]): void {
  const [command, ...rest] = argv;
  const readFixture = (file: string) =>
    SeparatePodFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const readWorld = (file: string) =>
    SeparatePodWorld.parse(JSON.parse(readFileSync(file, "utf8")));
  if (command === "cases" && rest.length === 0) {
    for (const kind of SEPARATE_POD_KINDS) console.log(`${kind} ${separatePodCount(kind)}`);
  } else if (command === "matrix" && rest.length === 0) {
    for (const kind of SEPARATE_POD_KINDS) {
      const sources = Array.from({ length: separatePodCount(kind) }, (_, at) =>
        separatePodSource(kind, at + 1)
      );
      console.log([kind, ...sources].join(" "));
    }
  } else if (command === "source" && rest.length === 1) {
    const run = separatePodRun(rest[0] ?? "");
    if (run === undefined) throw new Error(`${rest[0]} is no separate-pod run name`);
    console.log(separatePodSource(run.kind, run.n));
  } else if (command === "role-message" && rest.length === 5) {
    const [source = "", checkout = "", project = "", issue = "", role = ""] = rest;
    if (source !== "guard" && source !== "oom")
      throw new Error(`the ${source} source carries no daemon role message`);
    if (role !== "architect" && role !== "implementer" && role !== "tester")
      throw new Error(`a separate-pod note cannot be sent to ${role}`);
    const key = SeparatePodWorld.shape.issue.parse(issue);
    const topic = roleTopic(roleToken(legionProjectToken(project, "project"), key, role));
    const source_session = `legion-daemon:${project.toUpperCase()}`;
    console.log(
      JSON.stringify({ topic, source_session, message: memoryRoleMessage(source, checkout) })
    );
  } else if (command === "world" && rest.length === 4) {
    const [kind = "", fixture = "", workspace = "", out = ""] = rest;
    const world = separatePodWorld(parseSeparatePodKind(kind), readFixture(fixture), workspace);
    writeFileSync(out, `${JSON.stringify(world)}\n`);
  } else if (command === "world-request" && rest.length === 4) {
    const [fixture = "", world = "", repository = "", branch = ""] = rest;
    const request = separatePodWorldRequest(
      readFixture(fixture),
      readWorld(world),
      repository,
      branch
    );
    console.log(JSON.stringify(request));
  } else if (command === "standin-issues" && rest.length === 2) {
    console.log(
      JSON.stringify(standinIssues(readFixture(rest[0] ?? ""), readWorld(rest[1] ?? "")))
    );
  } else if (command === "capture-test" && rest.length >= 4) {
    const [workspace = "", replay = "", dir = "", launcher = "", ...launchArgs] = rest;
    const receiptFile = path.join(dir, SEPARATE_POD_TEST_RECEIPT);
    rmSync(receiptFile, { force: true });
    try {
      const { kind, issue } = readWorld(path.join(dir, "world.json"));
      const { expectedBlob } = separatePodSuite(kind, issue);
      const receipt = replaySeparatePodTest(workspace, replay, expectedBlob, [
        launcher,
        ...launchArgs,
      ]);
      writeFileSync(receiptFile, `${JSON.stringify(receipt)}\n`, { flag: "wx" });
    } catch (error) {
      rmSync(receiptFile, { force: true });
      throw error;
    }
  } else {
    console.error(USAGE);
    process.exit(2);
  }
}

if (import.meta.main) {
  try {
    main(Bun.argv.slice(2));
  } catch (error) {
    console.error(`separate-pod.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
