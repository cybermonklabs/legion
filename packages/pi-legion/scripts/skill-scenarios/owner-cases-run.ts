#!/usr/bin/env bun
// owner-cases-run.ts: the replay of one owner-cases run's case, which rig.sh's run_owner_cases
// starts, and what the rig reads of a run of the scenario after it.
//
//   bun owner-cases-run.ts run <bundle> <run dir> <case> <arm> <family> -- <session command...>
//     Rebuilds the staged case <bundle> (rebuild.ts runStagedCase) with <run dir>/case as the
//     rebuild's run directory, and runs <session command> as its launcher: rig.sh's
//     owner-cases-session, in this process's own environment, with the replay's values under names
//     of their own, since runStagedCase gives its launcher an environment of its own and rig.sh
//     takes no DISPATCH_ variable from its caller (ownerSession). <case> is the case's entry of
//     worlds/owner-cases/cases.json as JSON. It reads the bundle and removes it before anything
//     else, and refuses a bundle of another issue than the case's, and one whose case gives the
//     launcher no stored task (`world.task` other than "stored"). Once the session ends it writes
//     <run dir>/case.json (caseRecord) and <run dir>/captured-reads.json (capturedReads), which
//     the run's agent so never sees.
//     SKILL_SCENARIOS_OWNER_CASES_ORIGIN, when set, is a git repository the case's commit is
//     fetched from in place of github.com/cybermonklabs/legion, runStagedCase's own: a test's or a
//     pod's own copy.
//   bun owner-cases-run.ts gateway-429 <run dir>
//     Prints the model error the run's transcript ended a turn on, when that error is a 429, and
//     nothing otherwise (gateway429).
//   bun owner-cases-run.ts gateway-429 --count [<run dir>...]
//     Prints how many of the run directories' transcripts ended a turn on a 429. A transcript it
//     cannot read prints its reason on stderr and counts as none, and the count still exits 0.
// A refusal of its own prints `skill-scenarios: owner-cases-run.ts: …`, the line rig.sh's
// scored_attempt names a rig error by. A session that fails prints its own reason, and this tool
// then prints `owner-cases-run.ts: the owner's session exited <n>`, which leaves that reason the
// last line of the kind. `run` alone loads the replay (rebuild.ts): `gateway-429` reads a
// transcript, once for each run of a cell.
import { readFile, unlink, writeFile } from "node:fs/promises";
import path from "node:path";
import { z } from "zod";
import type { Environment } from "./rebuild";
import { OwnerCase, OwnerCasesRun } from "./scored-runs-contracts";
import { modelFailure, session } from "./transcript";

/** One captured answer of the staged case (rebuild.ts RecordedRead), kept as it is. */
const CapturedRead = z.looseObject({ path: z.string(), status: z.number() });
type CapturedRead = z.infer<typeof CapturedRead>;

/** The staged case (rebuild.ts StagedCase), as far as this tool reads it; runStagedCase reads and
 * checks it whole. */
const StagedBundle = z.looseObject({
  issue: z.looseObject({ key: z.string() }),
  commit: z.string(),
  at: z.string(),
  dispatch: z.array(CapturedRead),
  world: z.looseObject({
    task: z.string().optional(),
    owner: z.string().optional(),
    plans: z.array(z.string()).optional(),
    fact: z.string().optional(),
  }),
});
type StagedBundle = z.infer<typeof StagedBundle>;

/** A refusal of this tool's own, printed with the rig's prefix (the header). */
class Refusal extends Error {}
/** The session's own failure, whose reason the session printed. */
class SessionFailed extends Error {}

/** The variables the owner's session takes the replay's values from: the replay's Dispatch, the
 * directory of its gh stand-in, its run directory, the case's checkout, the stored task's file and
 * the session the owner runs under, whose reads of itself the replay's Dispatch answers. */
const REPLAY_VARIABLES = {
  dispatch: "SKILL_SCENARIOS_REPLAY_DISPATCH_URL",
  bin: "SKILL_SCENARIOS_REPLAY_BIN",
  run: "SKILL_SCENARIOS_REPLAY_RUN",
  checkout: "SKILL_SCENARIOS_REPLAY_CHECKOUT",
  task: "SKILL_SCENARIOS_REPLAY_TASK_FILE",
  session: "SKILL_SCENARIOS_REPLAY_SESSION_ID",
} as const;

/** case.json of the run (OwnerCasesRun): the case's name and its first planned issue, its kind and
 * set, the run's arm and family, the turn's start, the commit the case is rebuilt at, and the one
 * fact the rebuilt case changed, null for a case that changed none. */
function caseRecord(
  kase: OwnerCase,
  bundle: StagedBundle,
  arm: string,
  family: string
): OwnerCasesRun {
  return OwnerCasesRun.parse({
    id: kase.case,
    issue: kase.issue,
    kind: kase.kind,
    set: kase.set,
    arm,
    family,
    at: bundle.at,
    commit: bundle.commit,
    fact: bundle.world.fact ?? null,
  });
}

const ISSUE_READ = /^\/api\/v1\/issues\/([^/?]+)(?:\/comments|\/artifacts)?$/;
const DOCUMENT_OR_COMMENT =
  /^\/api\/v1\/(?:artifacts\/[^/?]+\/(?:text|versions\/\d+)|comments\/[^/?]+)$/;

/** The members of a captured issue read that the ancestor walk follows. */
const IssueParent = z.looseObject({ parent: z.string().min(1).nullish() });

/** What `run` takes of the replay's modules, which it alone loads: the plans read's route
 * (rebuild.ts PLANS_ROUTE) and the parse of an answer's JSON (replay-writes.ts parsedJson). */
interface ReplayReads {
  plansRoute: RegExp;
  parsedJson: (text: string) => unknown;
}

/** The parent an issue read of the bundle names, or undefined. */
function parentOf(bundle: StagedBundle, key: string, replay: ReplayReads): string | undefined {
  const read = bundle.dispatch.find((each) => each.path === `/api/v1/issues/${key}`);
  if (read === undefined || read.status !== 200 || typeof read.body !== "string") return undefined;
  return IssueParent.safeParse(replay.parsedJson(read.body)).data?.parent ?? undefined;
}

/** captured-reads.json of the run: the bundle's captured answers the judge's input quotes, each as
 * the bundle holds it, in its order: the issue read, the comments and the documents list of each
 * planned issue (`world.plans`, else the case's issue), of the owner's issue (`world.owner`, else
 * the case's issue) and of each of their ancestors (the `parent` chain of the captured issue
 * reads); every read of a document or a comment; and every plans read. */
function capturedReads(bundle: StagedBundle, replay: ReplayReads): CapturedRead[] {
  const keys = new Set([
    ...(bundle.world.plans ?? [bundle.issue.key]),
    bundle.world.owner ?? bundle.issue.key,
  ]);
  const walk = [...keys];
  for (let key = walk.shift(); key !== undefined; key = walk.shift()) {
    const parent = parentOf(bundle, key, replay);
    if (parent !== undefined && !keys.has(parent)) {
      keys.add(parent);
      walk.push(parent);
    }
  }
  return bundle.dispatch.filter((read) => {
    const issue = ISSUE_READ.exec(read.path)?.[1];
    return (
      (issue !== undefined && keys.has(issue)) ||
      DOCUMENT_OR_COMMENT.test(read.path) ||
      replay.plansRoute.test(read.path)
    );
  });
}

/** Runs the owner's session, `command`, as the replay's launcher: this process's environment and
 * the replay's values (REPLAY_VARIABLES). The replay's bin, the first entry of its PATH, holds its
 * gh stand-in. */
async function ownerSession(
  command: readonly string[],
  cwd: string,
  replay: Environment
): Promise<void> {
  const proc = Bun.spawn([...command], {
    env: {
      ...process.env,
      [REPLAY_VARIABLES.dispatch]: replay.DISPATCH_URL,
      [REPLAY_VARIABLES.bin]: (replay.PATH ?? "").split(":")[0],
      [REPLAY_VARIABLES.run]: replay.SKILL_SCENARIO_RUN,
      [REPLAY_VARIABLES.checkout]: cwd,
      [REPLAY_VARIABLES.task]: replay.SKILL_REBUILD_TASK_FILE,
      [REPLAY_VARIABLES.session]: replay.SKILL_REBUILD_SESSION_ID,
    },
    stdin: "ignore",
    stdout: "inherit",
    stderr: "inherit",
  });
  const status = await proc.exited;
  if (status !== 0) throw new SessionFailed(`the owner's session exited ${status}`);
}

async function runCase(
  bundleFile: string,
  runDir: string,
  caseText: string,
  arm: string,
  family: string,
  command: readonly string[]
): Promise<void> {
  const text = await readFile(bundleFile, "utf8");
  await unlink(bundleFile);
  const kase = OwnerCase.parse(JSON.parse(caseText));
  const bundle = StagedBundle.parse(JSON.parse(text));
  if (bundle.issue.key !== kase.issue) {
    throw new Refusal(
      `the staged case of ${kase.case} is a case of ${bundle.issue.key}, not of ${kase.issue}`
    );
  }
  if (bundle.world.task !== "stored") {
    throw new Refusal(
      `the staged case of ${kase.case} holds no stored task for its owner (its world.task is not "stored"), so the run would start with no task`
    );
  }
  const [{ checkoutFrom, PLANS_ROUTE, runStagedCase }, { parsedJson }, { gitEnvironment }] =
    await Promise.all([import("./rebuild"), import("./replay-writes"), import("./case-patch")]);
  // SKILL_SCENARIOS_OWNER_CASES_ORIGIN (the header) is a local repository, which git reads with the
  // file protocol; unset, runStagedCase fetches from GitHub.
  const origin = process.env.SKILL_SCENARIOS_OWNER_CASES_ORIGIN;
  await runStagedCase(
    text,
    path.join(runDir, "case"),
    process.env,
    (cwd, replay) => ownerSession(command, cwd, replay),
    origin === undefined || origin === ""
      ? undefined
      : checkoutFrom({ origin, env: { ...gitEnvironment, GIT_ALLOW_PROTOCOL: "file" } })
  );
  const json = (value: unknown) => `${JSON.stringify(value)}\n`;
  await writeFile(path.join(runDir, "case.json"), json(caseRecord(kase, bundle, arm, family)));
  await writeFile(
    path.join(runDir, "captured-reads.json"),
    json(capturedReads(bundle, { plansRoute: PLANS_ROUTE, parsedJson }))
  );
}

/** The error of the first turn of the run's transcript that ended on a model error (transcript.ts
 * modelFailure, which score.ts's rig errors quote), when that error names a 429, and undefined
 * otherwise. Oh My Pi writes a request its retries could not get past as such a message, its
 * errorMessage led by the HTTP status (`429 …`). */
function gateway429(runDir: string): string | undefined {
  const error = modelFailure(session(runDir));
  return error !== undefined && /\b429\b/.test(error) ? error : undefined;
}

const USAGE =
  "usage: owner-cases-run.ts run <bundle> <run dir> <case> <arm> <family> -- <session command...> | gateway-429 <run dir> | gateway-429 --count [<run dir>...]";

async function main(argv: readonly string[]): Promise<void> {
  const [command, ...rest] = argv;
  if (command === "gateway-429" && rest[0] === "--count") {
    let count = 0;
    for (const runDir of rest.slice(1)) {
      try {
        if (gateway429(runDir) !== undefined) count += 1;
      } catch (error) {
        console.error(
          `skill-scenarios: owner-cases-run.ts: ${runDir}: ${error instanceof Error ? error.message : String(error)}`
        );
      }
    }
    console.log(count);
    return;
  }
  if (command === "gateway-429" && rest.length === 1) {
    const error = gateway429(rest[0] ?? "");
    if (error !== undefined) console.log(error);
    return;
  }
  const [bundle, runDir, kase, arm, family, separator, ...launcher] = rest;
  if (
    command !== "run" ||
    bundle === undefined ||
    runDir === undefined ||
    kase === undefined ||
    arm === undefined ||
    family === undefined ||
    separator !== "--" ||
    launcher.length === 0
  )
    throw new Refusal(USAGE);
  await runCase(bundle, runDir, kase, arm, family, launcher);
}

if (import.meta.main) {
  try {
    await main(Bun.argv.slice(2));
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    console.error(
      error instanceof SessionFailed
        ? `owner-cases-run.ts: ${message}`
        : `skill-scenarios: owner-cases-run.ts: ${message}`
    );
    process.exitCode = 1;
  }
}
