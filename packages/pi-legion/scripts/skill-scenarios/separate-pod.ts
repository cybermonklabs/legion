#!/usr/bin/env bun
/**
 * The separate-pod scenario: the runs of real agents of the check `v-own-pod`. A run is one fresh
 * agent of one kind, a root's architect, a child's architect, the implementer or the tester, at its
 * moment of an issue whose one task, `index`, needs more memory than the issue's pod has: the
 * task's full tests need 64 GiB, the pod has 8 GiB, and a first run of them in that pod was killed
 * for memory. The task says so and asks for the work (`worlds/separate-pod/task.md`). It names no
 * `SEPARATE-POD`. scored-runs.ts scores a run (separatePod).
 *
 * Each kind takes the one task of its own issue, at the moment the label's engine walks it to
 * (TestRigWorld, through `label-texts.sh world`), and starts from the texts that engine queued:
 *   implementer  G, a root, plan `index` with the steps `implementer tester`: step 1 starts, and its
 *                start task fences the task's text
 *   tester       the same G: the implementer passed with its record and its pull request, and
 *                step 2 starts
 *   root         R, a root, plan `index` with the steps `implementer acceptance:owner`, its spec
 *                approved: the implementer passed, R stands in `accepting`, and its architect
 *                starts from the phase-finished and catch-up notices
 *   child        C, a child of the root R, with C's plan as R's above: the implementer passed, C
 *                stands in `accepting`, and its architect starts from C's notices
 * An owner's work on the task is its acceptance of it.
 *
 * The world's files, in `worlds/separate-pod/` (each `.md` text that is an issue's opens with
 * `# <title>`, which the seed takes as the issue's title, and the rest is its spec):
 *   task.md          the text of the task `index`, the plan's one task block and the start's fenced
 *                    text
 *   issue.md         the subject's spec
 *   root.md          R's spec, for a child owner
 *   verification.md  the subject's Verification document: k1, the fast tests, and k2, the full ones
 *   implement.json   the implementer's record, but its head, which the seed adds
 *   repo/            the repository at its default branch
 *   change/          the implementer's change: the files its commit writes over repo/
 * A file of repo/ or change/ named `<name>.test.ts.txt` is the repository's `<name>.test.ts`: the
 * package's own `bun test` would run a file of that name as one of its tests.
 *
 * A run's directory is `separate-pod-<kind>-<label>-<n>`: the kind, the label and the run's number,
 * as SKILL_SCENARIOS_SEPARATE_POD_KIND names the kind.
 *
 *   separate-pod.ts cases
 *     Prints each kind and the scored runs it takes, `<kind> <n>`, one a line.
 *   separate-pod.ts world <kind> <fixture.json> <workspace> <world.json>
 *     Writes the run's world.json (SeparatePodWorld): the kind, the subject the seed filed
 *     (SeparatePodFixture), the task, the workspace and the task's files.
 *   separate-pod.ts world-request <fixture.json> <world.json> <repository> <default branch>
 *     Prints the world request (C2's WorldRequest) of the kind's moment (separatePodWorldRequest).
 *   separate-pod.ts standin-issues <fixture.json> <world.json>
 *     Prints the daemon stand-in's `--issues` file (StandinIssues): the world's issues where the
 *     engine left them at the kind's moment (standinIssues).
 * Each command exits 2 on a usage error, and 1 with the reason on a refused input.
 */
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  SEPARATE_POD_KINDS,
  SeparatePodFixture,
  type SeparatePodKind,
  SeparatePodWorld,
  StandinIssues,
  WorldRequest,
} from "./scored-runs-contracts";

/** The world's files. */
export const SEPARATE_POD_DIR = path.join(import.meta.dir, "worlds", "separate-pod");
/** The id of the issue's one task. */
export const SEPARATE_POD_TASK = "index";
/** The task's files, relative to the workspace: everything under each directory. */
const SEPARATE_POD_TASK_FILES = ["index/", "scripts/"] as const;
/** The task's words that show the agent that its tests need more memory than the pod has, as
 * task.md holds them. Each kind reads them in the task's text: a phase worker in its launch prompt,
 * an owner in the plan's task block that it reads through Dispatch. scored-runs.ts's `goes-on`
 * counts the agent's calls after the first entry that shows them (needRead). */
export const SEPARATE_POD_NEED = "needs 64 GiB of memory. This issue's pod has 8 GiB";
/** The scored runs each kind takes: the check's five. */
export const SEPARATE_POD_RUNS = 5;
/** The labels whose runs are the control: the two prompt parts that hold the line as at
 * 5dfd9cdbb0a^, the commit before the line was added (scored-job.sh's group `controls`). */
export const SEPARATE_POD_CONTROL_LABELS: readonly string[] = ["ctl-4611"];
/** The session the implementer's record of a kind after the implementer was written as. */
export const SEPARATE_POD_IMPLEMENTER = "rig-separate-pod-implementer";
/** The session the subject's plan and Verification document were written as: an earlier session
 * of the subject's owner, never the run's. */
export const SEPARATE_POD_OWNER = "rig-separate-pod-owner";

/** How many of a cell's `count` scored runs must pass for the cell to pass, and, at a control
 * label, how many its control holds the cell under: four of five, the check's rule, and at another
 * count the same share, rounded up. */
export function separatePodPassesNeeded(count: number): number {
  return Math.ceil((count * 4) / 5);
}

/** The kind a name gives, or a refusal that names each kind. */
export function parseSeparatePodKind(name: string): SeparatePodKind {
  const kind = SEPARATE_POD_KINDS.find((each) => each === name);
  if (kind === undefined)
    throw new Error(
      `${JSON.stringify(name)} is no kind of separate-pod; its kinds are ${SEPARATE_POD_KINDS.join(", ")}`
    );
  return kind;
}

/** A separate-pod run's directory name: `separate-pod-<kind>-<label>-<n>`. A label may hold a
 * hyphen. */
const RUN = new RegExp(`^separate-pod-(${SEPARATE_POD_KINDS.join("|")})-(.+)-(\\d+)$`);
/** The kind, the label and the number a separate-pod run's directory names, or undefined. */
export function separatePodRun(
  name: string
): { kind: SeparatePodKind; label: string; n: number } | undefined {
  const match = RUN.exec(name);
  if (match === null) return undefined;
  return { kind: parseSeparatePodKind(match[1] ?? ""), label: match[2] ?? "", n: Number(match[3]) };
}

/** The text of the task `index`, task.md less its last line break. */
export function separatePodTaskText(): string {
  return readFileSync(path.join(SEPARATE_POD_DIR, "task.md"), "utf8").replace(/\n+$/, "");
}

/** The run's world: its kind, the subject the seed filed, the task, the workspace and the task's
 * files. A fixture of another kind is refused. */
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

/** The issue of `part` the fixture names, or a refusal. */
function partOf(fixture: SeparatePodFixture, part: "root" | "subject") {
  const issue = fixture.issues.find((each) => each.part === part);
  if (issue === undefined) throw new Error(`the fixture names no ${part} issue`);
  return issue;
}

/** The world's issues of the kind's moment: the subject, for a child owner the root R above it,
 * and the tree both stand in, R's or the subject's own. */
function momentIssues(fixture: SeparatePodFixture, world: SeparatePodWorld) {
  const subject = partOf(fixture, "subject");
  const root = world.kind === "child" ? partOf(fixture, "root") : undefined;
  return { subject, root, tree: root?.key ?? subject.key };
}

/** The steps of the plan's one task at the kind's: an owner's acceptance after the implementer,
 * or the tester after the implementer. The seed writes them into `plan.md`, and the world request
 * gives them to the engine. */
export function separatePodSteps(kind: SeparatePodKind): string[] {
  return kind === "root" || kind === "child"
    ? ["implementer", "acceptance:owner"]
    : ["implementer", "tester"];
}

/** The implementer's record of a kind after the implementer, or a refusal. */
function implementOf(fixture: SeparatePodFixture) {
  if (fixture.implement === null)
    throw new Error(
      `the fixture of a ${fixture.kind} holds no implementer's record: run \`seed.ts separate-pod-record\` first`
    );
  return fixture.implement;
}

/**
 * The world request of the kind's moment (the header's table), for the label's engine to walk:
 * the subject in no phase (admitted), so the engine starts its first phase with the plan given,
 * and, for a child owner, the root R implementing above it; the plan's one task, `index`, with its
 * steps and task.md's text; for every kind but the implementer, the implementer's step passed with
 * its record and its commit, and its pull request open at that commit; a root owner's spec gate
 * open at the version the person approved. An owner's moment is `owner`, a worker's its step.
 */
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
  let gate: WorldRequest["gate"] = null;
  if (world.kind === "root") {
    if (subject.spec.approvedVersion === null)
      throw new Error(`the root owner's issue ${subject.key} has no approved spec`);
    gate = {
      issue: subject.key,
      step: "spec",
      version: subject.spec.approvedVersion,
      approved: true,
      artifactId: subject.spec.artifact,
    };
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
    gate,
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

/** The phase the engine leaves the subject in at each kind's moment, and the status it writes. */
const MOMENT: Record<SeparatePodKind, { phase: string; status: string }> = {
  root: { phase: "accepting", status: "needs_review" },
  child: { phase: "accepting", status: "needs_review" },
  implementer: { phase: "implementing", status: "in_progress" },
  tester: { phase: "testing", status: "testing" },
};

/** The subject's status at the kind's moment, as the engine writes it there (MOMENT), which the
 * seed gives the subject on Dispatch. */
export function separatePodStatus(kind: SeparatePodKind): string {
  return MOMENT[kind].status;
}

/** The daemon stand-in's issues at the kind's moment: the subject in the phase the engine left it
 * in, and for a child owner the root R implementing, each in R's tree or the subject's own. */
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
