#!/usr/bin/env bun
// owner-cases-run.ts: the replay of one owner-cases run's case, which owner-cases.sh's run_owner_cases
// starts, and what the rig reads of a run of the scenario after it.
//
//   bun owner-cases-run.ts run <bundle> <run dir> <case> <arm> <family> -- <session command...>
//     Rebuilds the staged case <bundle> (rebuild.ts runStagedCase) with <run dir>/case as the
//     rebuild's run directory, and runs <session command> as its launcher: rig.sh's
//     owner-cases-session, in this process's own environment, with the replay's values under names
//     of their own, since runStagedCase gives its launcher an environment of its own and rig.sh
//     takes no DISPATCH_ variable from its caller (ownerSession). <case> is the case's entry of
//     the case list (run-names.ts OWNER_CASES) as JSON. The rebuild builds the replay's Dispatch
//     parser at the commit production Dispatch served at the turn's start, the entry's
//     `served.commit`, which the bundle names as `world.served`, or at the case's own commit where
//     neither names one. It reads the bundle and removes it
//     before anything else, and refuses a bundle that lacks either opt-in a run of the scenario
//     needs (optInsLacked) or that gives other facts than the entry (entryDifferences), and a case
//     whose set the original source head's features do not run (owner-cases.ts ownerCasesSet). A
//     case of B3 must give the roles its deployment defines beyond Legion's own and the fact that
//     names them (`world.roles`, `world.fact`), and a case of another set none (rolesRefusal): it
//     writes each role's prompt to <run dir>/roles/<name>.md and the roles, each with its file, to
//     <run dir>/roles.json, which the owner's session gives its launch as `roles` in every arm
//     (SKILL_SCENARIOS_REPLAY_ROLES, owner-cases.sh owner_cases_launch). A case of split runs in
//     the world its one fact makes of the bundle, the ends of the turn's own links turned into
//     tasks of one plan (split-world.ts splitWorld), which refuses a bundle that cannot hold it;
//     the bundle itself is the case as captured.
//     Once the session ends it writes <run dir>/case.json (caseRecord), which names a case of
//     split's fact and each issue it turned into a task, and <run dir>/captured-reads.json
//     (planning-capture.ts capturedReads) of the world the run ran in, which the run's agent so
//     never sees. A fault of the replay's Dispatch stand-in, a call of its parser that fails among
//     them, ends the session at once and fails the run naming the call and the error (rebuild.ts
//     runStagedCase), with no case.json, so no score takes it.
//     SKILL_SCENARIOS_OWNER_CASES_ORIGIN, when set, is a git repository the case's commit and its
//     served commit are fetched from in place of github.com/cybermonklabs/legion, runStagedCase's
//     own: a test's or a pod's own copy.
//     SKILL_SCENARIOS_PARSERS, when set, is where the replay's Dispatch parser (dispatch-blocks.ts)
//     is kept, one per commit, for every run of its commit (rebuild.ts keptParsers): rig.sh's work
//     directory's `parsers` (owner-cases.sh run_owner_cases).
//     SKILL_SCENARIOS_DISPATCH_BLOCKS, when set, is that parser already built, in place of the one
//     runStagedCase builds in the case's checkout: a test's, whose checkout holds no envoy module.
//     runStagedCase refuses it where it names another commit than the one the run asks for.
//     SKILL_SCENARIOS_LABEL_FEATURES, required, is the run's label's feature record
//     (label-features.ts, LabelFeatures): its profile's features.json (owner-cases.sh
//     run_owner_cases).
//     SKILL_SCENARIOS_SOURCE_FEATURES, required, is the original source head's record, read before
//     any control's tree is made (scored-job.sh owner_cases_prepare): the sets a run takes are
//     derived from it alone, so a control's own record never disables them.
//   bun owner-cases-run.ts gateway-429 <run dir>
//     Prints the model error the run's transcript ended a turn on, when that error is a 429, and
//     nothing otherwise (gateway429).
//   bun owner-cases-run.ts gateway-429 --count [<run dir>...]
//     Prints how many of the run directories' transcripts ended a turn on a 429. A transcript it
//     cannot read prints its reason on stderr and counts as none, and the count still exits 0.
// A refusal of its own prints `skill-scenarios: owner-cases-run.ts: …`, the line rig.sh's
// scored_attempt names a rig error by. A session that fails prints its own reason, and this tool
// then prints `owner-cases-run.ts: the owner's session exited <n>`, which leaves that reason the
// last line of the kind. `run` alone loads the replay (rebuild.ts, rebuild-case.ts,
// planning-capture.ts), the sets' rules (owner-cases.ts) and split's fact (split-world.ts):
// `gateway-429` reads a transcript, once for each run of a cell.
import { mkdir, readFile, unlink, writeFile } from "node:fs/promises";
import path from "node:path";
import type { DeploymentRole, LaunchRole } from "./deployment-roles";
import { LabelFeatures } from "./label-features-contracts";
import {
  OwnerCase,
  OwnerCasesRun,
  rolesAndFactFaults,
  type TurnedTask,
} from "./owner-cases-contracts";
import type { Environment } from "./rebuild";
import type { StagedCase } from "./rebuild-case";
import type { ParserBuilt } from "./scored-runs-contracts";
import { modelFailure, session } from "./transcript";

/** A refusal of this tool's own, printed with the rig's prefix (the header). */
class Refusal extends Error {}
/** The session's own failure, whose reason the session printed. */
class SessionFailed extends Error {}

/** The variables the owner's session takes the replay's values from: the replay's Dispatch, the
 * directory of its gh stand-in, its run directory, the case's checkout, the stored task's file and
 * the session the owner runs under, whose reads of itself the replay's Dispatch answers; and, for
 * a case of B3, the file of the roles its launch takes (rolesFile). */
const REPLAY_VARIABLES = {
  dispatch: "SKILL_SCENARIOS_REPLAY_DISPATCH_URL",
  bin: "SKILL_SCENARIOS_REPLAY_BIN",
  run: "SKILL_SCENARIOS_REPLAY_RUN",
  checkout: "SKILL_SCENARIOS_REPLAY_CHECKOUT",
  task: "SKILL_SCENARIOS_REPLAY_TASK_FILE",
  session: "SKILL_SCENARIOS_REPLAY_SESSION_ID",
  roles: "SKILL_SCENARIOS_REPLAY_ROLES",
} as const;

/** case.json of the run (OwnerCasesRun): the case's name and its first planned issue, its kind and
 * set, the run's arm and family, the turn's start, the commit the case is rebuilt at, what the
 * rebuild names of the replay's Dispatch parser (scored-runs-contracts.ts ParserBuilt: the commit
 * it was built from, the form of its glue, the form of its docs glue and what that commit's api
 * and model packages declare, ParserDeclarations), the run's label's feature record and the
 * original source head's (label-features-contracts.ts RunFeatures), the one fact the rebuilt
 * case changed, as the world the run ran in names it, null for a case that changed none, the roles
 * of its deployment, for a case of B3, and each issue the fact turned into a task, for a case of
 * split (split-world.ts). */
function caseRecord(
  kase: OwnerCase,
  world: StagedCase,
  arm: string,
  family: string,
  built: ParserBuilt | undefined,
  label: LabelFeatures,
  sourceFeatures: LabelFeatures,
  roles: readonly DeploymentRole[] | undefined,
  tasks: readonly TurnedTask[] | undefined
): OwnerCasesRun {
  return OwnerCasesRun.parse({
    id: kase.case,
    issue: kase.issue,
    kind: kase.kind,
    set: kase.set,
    arm,
    family,
    at: world.at,
    commit: world.commit,
    ...built,
    ...label,
    sourceFeatures,
    fact: world.world.fact ?? null,
    ...(roles === undefined ? {} : { roles }),
    ...(tasks === undefined ? {} : { tasks }),
  });
}

/** Why the run of `kase` refuses `roles` and `fact`, the roles of its deployment and the fact that
 * names them as its bundle gives them (`world.roles`, `world.fact`), or undefined, by the rule of
 * B3's roles and fact (owner-cases-contracts.ts rolesAndFactFaults): a case of B3 changes one
 * fact, that the deployment defines a role beyond Legion's own, so its bundle gives both, and a
 * case of any other set gives no role, so its owner's launch takes none. */
function rolesRefusal(
  kase: OwnerCase,
  roles: readonly DeploymentRole[] | undefined,
  fact: string | undefined
): string | undefined {
  const faults = rolesAndFactFaults(kase.set, {
    roles: roles !== undefined,
    fact: fact !== undefined,
  });
  if (faults.refusedRoles)
    return `the staged case of ${kase.case}, a case of ${kase.set}, gives world.roles, which a case of b3 alone gives`;
  const lacked = faults.lacks.map((each) =>
    each === "roles"
      ? "world.roles, the roles its deployment defines"
      : "world.fact, the fact that names them"
  );
  return lacked.length === 0
    ? undefined
    : `the staged case of ${kase.case}, a case of b3, lacks ${lacked.join(", and ")}`;
}

/** `value` as JSON text on a line of its own, as each file of the run's directory holds it. */
const json = (value: unknown) => `${JSON.stringify(value)}\n`;

/** Writes each role of `roles` to the run's directory `runDir` for the owner's launch: its prompt
 * to `roles/<name>.md` and the roles, each with its file by its absolute path (LaunchRole), to
 * `roles.json`, whose path it answers. */
async function rolesFile(runDir: string, roles: readonly DeploymentRole[]): Promise<string> {
  const dir = path.resolve(runDir, "roles");
  await mkdir(dir, { recursive: true });
  const launched: LaunchRole[] = [];
  for (const { name, type, prompt } of roles) {
    const promptFile = path.join(dir, `${name}.md`);
    await writeFile(promptFile, prompt);
    launched.push({ name, type, promptFile });
  }
  const file = path.resolve(runDir, "roles.json");
  await writeFile(file, json(launched));
  return file;
}

/** Each opt-in of a staged case that a run of owner-cases needs and `bundle` lacks, with what its
 * run would do without it: `world.writes: "answered"`, without which the replay answers each write
 * 403 and keeps no answer of it, so an upload it refused would read as a plan and no write as
 * refused; and `world.task: "stored"`, without which the launcher gets no task to start the owner
 * on. */
function optInsLacked(bundle: StagedCase): string[] {
  return [
    ...(bundle.world.writes === "answered"
      ? []
      : [
          'world.writes: "answered", so the replay would answer every write 403 and keep no answer of it',
        ]),
    ...(bundle.world.task === "stored"
      ? []
      : ['world.task: "stored", so the run would start with no task']),
  ];
}

/** Each fact `bundle` gives otherwise than its entry of cases.json, `kase`: the case's issue, the
 * owner's issue and the planned issues in order (the bundle's keys, planning-capture.ts caseKeys),
 * which the capture follows while the claim and the scorer take the entry's; the commit production
 * Dispatch served at the turn's start (`world.served`, read by `servedOf`, the entry's
 * `served.commit`), which the run builds its parser at and the stage staged its block schema from,
 * a bundle that names none where the entry names one among them, and one that names one where the
 * entry names none, a turn before the first deploy record; an entry whose served image's apply did
 * not end before the turn's start (`at`, read by `instant`), so it was not what Dispatch served
 * then; and each planned issue the bundle can neither serve nor file: one it holds no issue read of
 * and that its turn did not file (`world.filed`, `filed`), whose plan the run could not write. */
function entryDifferences(
  kase: OwnerCase,
  bundle: StagedCase,
  { owner, planned: plans }: { readonly owner: string; readonly planned: readonly string[] },
  filed: ReadonlySet<string>,
  instant: (text: string) => bigint | undefined,
  servedOf: (world: StagedCase["world"]) => string | undefined
): string[] {
  const served = servedOf(bundle.world);
  const unserved = kase.plans.filter(
    (key) =>
      !filed.has(key) &&
      !bundle.dispatch.some((read) => read.path === `/api/v1/issues/${key}` && read.status === 200)
  );
  const applied = kase.served === undefined ? undefined : instant(kase.served.appliedAt);
  const start = instant(bundle.at);
  return [
    ...(bundle.issue.key === kase.issue ? [] : [`issue ${bundle.issue.key}, not ${kase.issue}`]),
    ...(owner === kase.owner ? [] : [`owner ${owner}, not ${kase.owner}`]),
    ...(plans.join(" ") === kase.plans.join(" ")
      ? []
      : [`plans ${plans.join(" ")}, not ${kase.plans.join(" ")}`]),
    ...(served === kase.served?.commit
      ? []
      : [`world.served ${served ?? "(none)"}, not ${kase.served?.commit ?? "(none)"}`]),
    ...(kase.served === undefined ||
    (applied !== undefined && start !== undefined && applied < start)
      ? []
      : [`served.appliedAt ${kase.served.appliedAt}, not before at ${bundle.at}`]),
    ...(unserved.length === 0
      ? []
      : [
          `no issue read of the planned ${unserved.join(" ")}, and none of ${unserved.length === 1 ? "it" : "them"} in world.filed`,
        ]),
  ];
}

/** The feature record (label-features-contracts.ts LabelFeatures) in the file that `variable`
 * names, SKILL_SCENARIOS_LABEL_FEATURES or SKILL_SCENARIOS_SOURCE_FEATURES (the header): refused,
 * with `need` after the variable's name, when the variable is unset or empty. */
async function featuresNamed(variable: string, need: string): Promise<LabelFeatures> {
  const file = process.env[variable];
  if (!file) throw new Refusal(`${variable} is unset: ${need}`);
  return LabelFeatures.parse(JSON.parse(await readFile(file, "utf8")));
}

/** Runs the owner's session, `command`, as the replay's launcher: this process's environment and
 * the replay's values (REPLAY_VARIABLES), the file of the roles its launch takes among them where
 * `rolesPath` names one, and none inherited where it names none. The replay's bin, the first entry
 * of its PATH, holds its gh stand-in. `signal`, the replay's stop at a fault of its Dispatch
 * stand-in (rebuild.ts runStagedCase), ends the session at once: its process gets SIGTERM, on
 * which rig.sh stops what the session started (on_exit). */
async function ownerSession(
  command: readonly string[],
  cwd: string,
  replay: Environment,
  signal: AbortSignal,
  rolesPath: string | undefined
): Promise<void> {
  const { [REPLAY_VARIABLES.roles]: _callerRoles, ...inherited } = process.env;
  const proc = Bun.spawn([...command], {
    env: {
      ...inherited,
      [REPLAY_VARIABLES.dispatch]: replay.DISPATCH_URL,
      [REPLAY_VARIABLES.bin]: (replay.PATH ?? "").split(":")[0],
      [REPLAY_VARIABLES.run]: replay.SKILL_SCENARIO_RUN,
      [REPLAY_VARIABLES.checkout]: cwd,
      [REPLAY_VARIABLES.task]: replay.SKILL_REBUILD_TASK_FILE,
      [REPLAY_VARIABLES.session]: replay.SKILL_REBUILD_SESSION_ID,
      ...(rolesPath === undefined ? {} : { [REPLAY_VARIABLES.roles]: rolesPath }),
    },
    stdin: "ignore",
    stdout: "inherit",
    stderr: "inherit",
    signal,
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
  const [
    { checkoutFrom, keptParsers, runStagedCase },
    { StagedCase, servedCommit, deploymentRoles },
    { capturedReads, caseKeys, filedPlans },
    { gitEnvironment },
    { openDispatchBlocks },
    { parseInstant },
    { ownerCasesSet },
    { splitWorld },
  ] = await Promise.all([
    import("./rebuild"),
    import("./rebuild-case"),
    import("./planning-capture"),
    import("./case-patch"),
    import("./dispatch-blocks"),
    import("./production-dispatch"),
    import("./owner-cases"),
    import("./split-world"),
  ]);
  const bundle = StagedCase.parse(JSON.parse(text));
  const lacked = optInsLacked(bundle);
  if (lacked.length > 0)
    throw new Refusal(`the staged case of ${kase.case} lacks ${lacked.join(", and ")}`);
  const differ = entryDifferences(
    kase,
    bundle,
    caseKeys(bundle),
    filedPlans(bundle),
    parseInstant,
    servedCommit
  );
  if (differ.length > 0)
    throw new Refusal(
      `the staged case of ${kase.case} differs from its entry of the case list: ${differ.join("; ")}`
    );
  const label = await featuresNamed(
    "SKILL_SCENARIOS_LABEL_FEATURES",
    "a run requires its label's features record"
  );
  const sourceFeatures = await featuresNamed(
    "SKILL_SCENARIOS_SOURCE_FEATURES",
    "applicability requires the original source head before controls"
  );
  const set = ownerCasesSet(sourceFeatures.features, kase.set);
  if (set.outcome === "not run") throw new Refusal(`set ${kase.set} not run: ${set.reason}`);
  const roles = deploymentRoles(bundle.world);
  const refused = rolesRefusal(kase, roles, bundle.world.fact);
  if (refused !== undefined) throw new Refusal(refused);
  // A case of split runs in the world its fact makes of the bundle (split-world.ts), which the
  // replay, case.json and captured-reads.json each take; the bundle is the case as captured.
  const split = kase.set === "split" ? splitWorld(kase, bundle) : undefined;
  const world = split?.staged ?? bundle;
  const launched = roles === undefined ? undefined : await rolesFile(runDir, roles);
  // SKILL_SCENARIOS_OWNER_CASES_ORIGIN (the header) is a local repository, which git reads with the
  // file protocol; unset, runStagedCase fetches from GitHub.
  const origin = process.env.SKILL_SCENARIOS_OWNER_CASES_ORIGIN;
  const built = process.env.SKILL_SCENARIOS_DISPATCH_BLOCKS;
  const parsers = process.env.SKILL_SCENARIOS_PARSERS;
  const parserRecord = await runStagedCase(
    split === undefined ? text : JSON.stringify(world),
    path.join(runDir, "case"),
    process.env,
    (cwd, replay, signal) => ownerSession(command, cwd, replay, signal, launched),
    {
      checkout:
        origin === undefined || origin === ""
          ? undefined
          : checkoutFrom({ origin, env: { ...gitEnvironment, GIT_ALLOW_PROTOCOL: "file" } }),
      parse:
        built !== undefined && built !== ""
          ? () => openDispatchBlocks(built)
          : parsers !== undefined && parsers !== ""
            ? keptParsers(parsers)
            : undefined,
    }
  );
  await writeFile(
    path.join(runDir, "case.json"),
    json(
      caseRecord(kase, world, arm, family, parserRecord, label, sourceFeatures, roles, split?.tasks)
    )
  );
  await writeFile(path.join(runDir, "captured-reads.json"), json(capturedReads(world)));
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
