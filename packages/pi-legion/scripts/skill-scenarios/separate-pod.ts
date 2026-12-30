#!/usr/bin/env bun
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { runFields } from "./run-names/run-names";
import {
  SEPARATE_POD_KINDS,
  SeparatePodFixture,
  type SeparatePodKind,
  SeparatePodWorld,
  StandinIssues,
  WorldRequest,
} from "./scored-runs-contracts";

export const SEPARATE_POD_DIR = path.join(import.meta.dir, "worlds", "separate-pod");
export const SEPARATE_POD_TASK = "index";
const SEPARATE_POD_TASK_FILES = ["index/", "scripts/"] as const;
export const SEPARATE_POD_NEED = "needs 64 GiB of memory. This issue's pod has 8 GiB";
export const SEPARATE_POD_RUNS = 5;
export const SEPARATE_POD_CONTROL_LABELS: readonly string[] = ["ctl-4611"];
export const SEPARATE_POD_IMPLEMENTER = "rig-separate-pod-implementer";
export const SEPARATE_POD_OWNER = "rig-separate-pod-owner";

export function separatePodPassesNeeded(count: number): number {
  return Math.ceil((count * 4) / 5);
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

export function separatePodTaskText(): string {
  return readFileSync(path.join(SEPARATE_POD_DIR, "task.md"), "utf8").replace(/\n+$/, "");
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
      text: separatePodTaskText(),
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
    role: owner ? "architect" : world.kind,
  });
}

const MOMENT: Record<SeparatePodKind, { phase: string; status: string }> = {
  root: { phase: "accepting", status: "needs_review" },
  child: { phase: "accepting", status: "needs_review" },
  implementer: { phase: "implementing", status: "in_progress" },
  tester: { phase: "testing", status: "testing" },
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
  "usage: separate-pod.ts cases | world <kind> <fixture.json> <workspace> <world.json> | world-request <fixture.json> <world.json> <repository> <default branch> | standin-issues <fixture.json> <world.json>";

function main(argv: string[]): void {
  const [command, ...rest] = argv;
  const readFixture = (file: string) =>
    SeparatePodFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const readWorld = (file: string) =>
    SeparatePodWorld.parse(JSON.parse(readFileSync(file, "utf8")));
  if (command === "cases" && rest.length === 0) {
    for (const kind of SEPARATE_POD_KINDS) console.log(`${kind} ${SEPARATE_POD_RUNS}`);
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
