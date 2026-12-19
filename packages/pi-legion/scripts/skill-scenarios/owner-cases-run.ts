#!/usr/bin/env bun
// owner-cases-run.ts: the replay of one owner-cases run's case, which owner-cases.sh's run_owner_cases
// starts, and what the rig reads of a run of the scenario after it.
//
//   bun owner-cases-run.ts run <bundle> <run dir> <case> <arm> <family> -- <session command...>
//     Rebuilds the staged case <bundle> (rebuild.ts runStagedCase) with <run dir>/case as the
//     rebuild's run directory, and runs <session command> as its launcher: rig.sh's
//     owner-cases-session, in this process's own environment, with the replay's values under names
//     of their own, since runStagedCase gives its launcher an environment of its own and rig.sh
//     takes no DISPATCH_ variable from its caller (runSession). <case> is the case's entry of
//     the case list (run-names.ts OWNER_CASES) as JSON. The rebuild builds the replay's Dispatch
//     parser at the commit production Dispatch served at the case's moment, the entry's
//     `served.commit`, which the bundle names as `world.served`, or at the case's own commit where
//     neither names one. It reads the bundle and removes it
//     before anything else, and refuses a bundle that lacks either opt-in a run of the scenario
//     needs (optInsLacked) or that gives other facts than the entry (entryDifferences), and a case
//     whose set the original source head's features do not run (owner-cases.ts ownerCasesSet). It
//     writes the bundle's record of the catch-up (rebuild-case.ts CatchUpRecord) to
//     <run dir>/catch-up-record.json and hands each session of the run that file in
//     SKILL_SCENARIOS_REPLAY_CATCH_UP: the owner starts on the catch-up the label's daemon writes
//     from it, and each session's daemon stand-in holds its tree (owner-cases.sh
//     owner_cases_session); no session gets a stored task. It hands
//     the owner's session the act its planning part ends at, in SKILL_SCENARIOS_REPLAY_PART_END
//     (PartAct), from the same record that decides whether the run starts sub-owners. A
//     case of B3 must give the roles its repository defines beyond Legion's own and the fact that
//     names them (`world.roles`, `world.fact`), and a case of another set none (rolesRefusal): it
//     writes each role as the repository's role file, <checkout>/.legion/roles/<name>.md, kept out
//     of the checkout's git status (writeRoleFiles), which the label's launch reads from the
//     workspace and tells the owner in every arm, and hands each session that directory
//     (SKILL_SCENARIOS_REPLAY_ROLES), whose daemon stand-in gives it to the label's plan-check
//     (owner-cases.sh owner_cases_session). A case of split runs in
//     the world its one fact makes of the bundle, the ends of the turn's own links turned into
//     tasks of one plan (split-world.ts splitWorld), which refuses a bundle that cannot hold it;
//     the bundle itself is the case as captured.
//     Where the original source head holds sub-owners, once the owner's session ends it starts each
//     sub-owner that the newest version of a planned issue's plan the label's own register_plan
//     took names (subOwnerSessions): the same session command, in the same replay, with the
//     sub-owner's file in SKILL_SCENARIOS_REPLAY_SUB_OWNER and a replay session of its own, its
//     files in <run dir>/sub-owners/<issue>/<task>; and then, the same way, each sub-owner that a
//     version a sub-owner's own register_plan took names, each task once. A sub-owner whose
//     session fails, one that does not start among them, fails the run, a rig error. Once they end,
//     an arm asked the question asks it in the owner's question turn (questionTurn): the same
//     session command, under the owner's replay session, with the run's questions.txt in
//     SKILL_SCENARIOS_REPLAY_QUESTION, its files in <run dir>/question; a question turn that fails
//     fails the run too. Where the head holds none, the owner's session asks it.
//     Once the sessions end it writes <run dir>/case.json (caseRecord), which names a case of
//     split's fact, each issue it turned into a task and each end of the turn's own links that the
//     turn filed, and the sub-owners it started and its question turn after them, and
//     <run dir>/captured-reads.json (planning-capture.ts capturedReads) of the world the run ran
//     in, which the run's agent so never sees. A fault of the replay's Dispatch stand-in, a call
//     of its parser that fails among them, ends the session at once and fails the run naming the
//     call and the error (rebuild.ts runStagedCase), with no case.json, so no score takes it.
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
//     SKILL_SCENARIOS_LABEL_CHECKOUT is required where joinedSteps is present. After all sessions,
//     its own plan-check decides each selected stored joined plan, each at the version the write
//     that stored it left (plan-version.ts storedPlanVersion), while replay is still live.
//   bun owner-cases-run.ts gateway-429 <run dir>
//     Prints the model error a transcript of the run ended a turn on, the owner's or a
//     sub-owner's, when that error is a 429, and nothing otherwise (gateway429).
//   bun owner-cases-run.ts gateway-429 --count [<run dir>...]
//     Prints how many of the run directories' transcripts ended a turn on a 429. A transcript it
//     cannot read prints its reason on stderr and counts as none, and the count still exits 0.
// A refusal of its own prints `skill-scenarios: owner-cases-run.ts: …`, the line rig.sh's
// scored_attempt names a rig error by. A session that fails prints its own reason, and this tool
// then prints `owner-cases-run.ts: the owner's session exited <n>` (or the sub-owner's session of
// its task), which leaves that reason the last line of the kind. `run` alone loads the replay
// (rebuild.ts, rebuild-case.ts, planning-capture.ts), the sets' rules (owner-cases.ts) and split's
// fact (split-world.ts): `gateway-429` reads a transcript, once for each run of a cell.
import { appendFile, mkdir, readFile, unlink, writeFile } from "node:fs/promises";
import path from "node:path";
import type { LegionPlanRegisterRequest } from "@legion/contracts/legion-api";
import { type DeploymentRole, ROLES_DIR, roleFileText } from "./deployment-roles";
import { LabelFeatures } from "./label-features-contracts";
import {
  AnsweredWriteLine,
  JoinedPlanCheck,
  OwnerCase,
  OwnerCasesRun,
  QuestionTurn,
  rolesAndFactFaults,
  SUB_OWNER_START,
  SubOwnerStart,
} from "./owner-cases-contracts";
import { hasJoinedSteps } from "./plan-refusal";
import { planVersion, storedPlanVersion } from "./plan-version";
import type { Environment } from "./rebuild";
import type { StagedCase } from "./rebuild-case";
import { issueKey, taskId } from "./record-values";
import { exitOf, jsonLines, partEndOf, registeredPlans, runSessionDirs } from "./run-files";
import { runEvidenceDir } from "./scored-runs";
import type { ParserBuilt, PlanRequest } from "./scored-runs-contracts";
import type { SplitWorld } from "./split-world";
import { modelFailure, session } from "./transcript";

/** A refusal of this tool's own, printed with the rig's prefix (the header). */
class Refusal extends Error {}
/** The session's own failure, whose reason the session printed. */
class SessionFailed extends Error {}

/** The variables a session of the run takes the replay's values from: the replay's Dispatch, the
 * directory of its gh stand-in, its run directory, the case's checkout, the session the agent runs
 * under, whose reads of itself the replay's Dispatch answers, and the file of the case's catch-up
 * record (catchUpFile); for the owner's session, the act its planning part ends at (PartAct); for a
 * case of B3, the directory of its repository's role files in its checkout (writeRoleFiles); for a
 * sub-owner's session, the
 * file of the sub-owner it is (subOwnerSessions); and for the owner's question turn, the run's
 * questions.txt (questionTurn). Each name starts with REPLAY_PREFIX. */
const REPLAY_VARIABLES = {
  dispatch: "SKILL_SCENARIOS_REPLAY_DISPATCH_URL",
  bin: "SKILL_SCENARIOS_REPLAY_BIN",
  run: "SKILL_SCENARIOS_REPLAY_RUN",
  checkout: "SKILL_SCENARIOS_REPLAY_CHECKOUT",
  session: "SKILL_SCENARIOS_REPLAY_SESSION_ID",
  catchUp: "SKILL_SCENARIOS_REPLAY_CATCH_UP",
  partEnd: "SKILL_SCENARIOS_REPLAY_PART_END",
  roles: "SKILL_SCENARIOS_REPLAY_ROLES",
  subOwner: "SKILL_SCENARIOS_REPLAY_SUB_OWNER",
  question: "SKILL_SCENARIOS_REPLAY_QUESTION",
} as const;
const REPLAY_PREFIX = "SKILL_SCENARIOS_REPLAY_";

/** The act that ends the owner's planning part, which its session's check of that end reads
 * (owner-cases.sh owner_cases_session, acts-made.ts): `register-plan`, a 2xx
 * register_plan of each planned issue, where the run starts sub-owners once the owner's session
 * ends, since a sub-owner starts only from a plan version that route took; and `plan-write`, a
 * plan write of each, where it starts none. runCase decides it from the record that decides the
 * sub-owners' start, the original source head's, so the two never differ. */
type PartAct = "register-plan" | "plan-write";

/** case.json of the run (OwnerCasesRun): the case's name and its first planned issue, its kind and
 * set, the run's arm and family, the turn's start, the commit the case is rebuilt at, what the
 * rebuild names of the replay's Dispatch parser (scored-runs-contracts.ts ParserBuilt: the commit
 * it was built from, the form of its glue, the form of its docs glue and what that commit's api
 * and model packages declare, ParserDeclarations), the run's label's feature record and the
 * original source head's (label-features-contracts.ts RunFeatures), the one fact the rebuilt
 * case changed, as the world the run ran in names it, null for a case that changed none, the roles
 * of its deployment, for a case of B3, each issue the fact turned into a task and each end of the
 * turn's own links that the turn filed, for a case of split (split-world.ts), and, where the
 * original source head holds sub-owners, the sub-owners the run started (subOwnerSessions) with
 * the one way they start otherwise than Legion's, and the owner's question turn after them
 * (questionTurn), where it asked one. */
function caseRecord(
  kase: OwnerCase,
  world: StagedCase,
  arm: string,
  family: string,
  built: ParserBuilt | undefined,
  label: LabelFeatures,
  sourceFeatures: LabelFeatures,
  roles: readonly DeploymentRole[] | undefined,
  split: SplitWorld | undefined,
  started: readonly SubOwnerStart[] | undefined,
  question: QuestionTurn | undefined,
  planChecks: readonly JoinedPlanCheck[] | undefined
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
    ...(split === undefined ? {} : { tasks: split.tasks, filed: split.filed }),
    ...(started === undefined
      ? {}
      : {
          subOwners: {
            start: SUB_OWNER_START,
            started,
            ...(question === undefined ? {} : { question }),
          },
        }),
    ...(planChecks === undefined ? {} : { planChecks }),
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

/** Writes each role of `roles` into the case's checkout `checkout` as its repository's role file,
 * `.legion/roles/<name>.md` (roleFileText), which the label's launch reads from the workspace and
 * the label's plan-check reads a role a plan names from, and names each file in the checkout's
 * info/exclude, so the owner's git status reads the case's tree as captured. It answers the
 * directory. */
async function writeRoleFiles(checkout: string, roles: readonly DeploymentRole[]): Promise<string> {
  const dir = path.join(checkout, ROLES_DIR);
  await mkdir(dir, { recursive: true });
  for (const role of roles) await writeFile(path.join(dir, `${role.name}.md`), roleFileText(role));
  const asked = Bun.spawnSync(["git", "-C", checkout, "rev-parse", "--git-path", "info/exclude"]);
  if (asked.exitCode !== 0)
    throw new Refusal(
      `git rev-parse --git-path info/exclude in ${checkout} failed: ${asked.stderr}`
    );
  const exclude = path.resolve(checkout, asked.stdout.toString().trim());
  await mkdir(path.dirname(exclude), { recursive: true });
  await appendFile(exclude, roles.map((role) => `/${ROLES_DIR}/${role.name}.md\n`).join(""));
  return dir;
}

/** Each opt-in of a staged case that a run of owner-cases needs and `bundle` lacks, with what its
 * run would do without it: `world.writes: "answered"`, without which the replay answers each write
 * 403 and keeps no answer of it, so an upload it refused would read as a plan and no write as
 * refused; and `world.task: "catch-up"`, without which the owner would start on a message of the
 * real session (`stored`) or on nothing. */
function optInsLacked(bundle: StagedCase): string[] {
  const { writes, task } = bundle.world;
  return [
    ...(writes === "answered"
      ? []
      : [
          'world.writes: "answered", so the replay would answer every write 403 and keep no answer of it',
        ]),
    ...(task === "catch-up"
      ? []
      : [
          `world.task: "catch-up", so ${task === "stored" ? "its task would be a message of the real session" : "the run would start with no task"}`,
        ]),
  ];
}

/** Writes the case's record of the catch-up, `bundle`'s `catchUp`, to the run's directory `runDir`
 * as `catch-up-record.json`, and answers its path: the owner's session composes its task from it
 * (owner-cases.sh owner_cases_session). A bundle optInsLacked takes holds one (rebuild-case.ts
 * StagedCase). */
async function catchUpFile(runDir: string, { catchUp }: StagedCase): Promise<string> {
  const file = path.resolve(runDir, "catch-up-record.json");
  await writeFile(file, json(catchUp));
  return file;
}

/** Each fact `bundle` gives otherwise than its entry of cases.json, `kase`: the case's issue, the
 * owner's issue and the planned issues in order (the bundle's keys, planning-capture.ts caseKeys),
 * which the capture follows while the claim and the scorer take the entry's; the commit production
 * Dispatch served at the case's moment (`world.served`, read by `servedOf`, the entry's
 * `served.commit`), which the run builds its parser at and the stage staged its block schema from,
 * a bundle that names none where the entry names one among them, and one that names one where the
 * entry names none, a turn before the first deploy record; an entry whose served image's apply did
 * not end before the case's moment (`at`, read by `instant`), or whose next apply ended by then,
 * or is unknown, so the served commit at the moment is unknown; the exact changed fact of a
 * case of B2 (`world.fact`), absent where its entry names none and on every case of the twelve;
 * and each planned issue the bundle can neither serve nor file:
 * one it holds no issue read of and that its turn did not file (`world.filed`, `filed`), whose
 * plan the run could not write. B3 keeps its roles' fact, and split generates its own. */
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
  const until = kase.served?.until;
  const nextApply = typeof until === "string" ? instant(until) : undefined;
  return [
    ...(bundle.issue.key === kase.issue ? [] : [`issue ${bundle.issue.key}, not ${kase.issue}`]),
    ...(owner === kase.owner ? [] : [`owner ${owner}, not ${kase.owner}`]),
    ...(plans.join(" ") === kase.plans.join(" ")
      ? []
      : [`plans ${plans.join(" ")}, not ${kase.plans.join(" ")}`]),
    ...((kase.set !== "b2" && kase.set !== "twelve") || bundle.world.fact === kase.fact
      ? []
      : [
          `world.fact ${JSON.stringify(bundle.world.fact) ?? "(none)"}, not ${JSON.stringify(kase.fact) ?? "(none)"}`,
        ]),
    ...(served === kase.served?.commit
      ? []
      : [`world.served ${served ?? "(none)"}, not ${kase.served?.commit ?? "(none)"}`]),
    ...(kase.served === undefined ||
    (applied !== undefined && start !== undefined && applied < start)
      ? []
      : [`served.appliedAt ${kase.served.appliedAt}, not before at ${bundle.at}`]),
    ...(kase.served === undefined || until !== undefined
      ? []
      : ["served.until is missing: the served commit at the moment is unknown"]),
    ...(until === undefined ||
    until === null ||
    (nextApply !== undefined && start !== undefined && start < nextApply)
      ? []
      : [
          `served.until ${until}, not after at ${bundle.at}: the served commit at the moment differs`,
        ]),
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

/** Which session of the run a session is, with the file or act it alone is handed: the owner's,
 * the act its planning part ends at; the owner's question turn, the run's questions.txt; or a
 * sub-owner's, the file of the sub-owner it is. */
type SessionOf =
  | { kind: "owner"; partEnd: PartAct }
  | { kind: "question"; question: string }
  | { kind: "sub-owner"; subOwner: string };

/** Runs one session of the run, `command`, as the replay's launcher: this process's environment and
 * the replay's values (REPLAY_VARIABLES) under the replay session SESSION, the file of the case's
 * catch-up record `catchUp`, the file or act `of` hands the session it is, and the directory of
 * the case's role files where `rolesDir` names one. No replay variable of this process's own
 * environment reaches it (REPLAY_PREFIX): its replay's values are this run's alone, so a file of a
 * stored task, of a record, of roles, of a sub-owner or of a question, or an act, that a caller's
 * environment held gives it nothing. The replay's bin, the first entry of its PATH, holds its gh
 * stand-in. `signal`, the replay's stop at a fault of its Dispatch stand-in (rebuild.ts
 * runStagedCase), ends the session at once: its process gets SIGTERM, on which rig.sh stops what
 * the session started (on_exit). A session that exits otherwise than 0 fails the run as WHAT, after
 * its own reason. */
async function runSession(
  command: readonly string[],
  cwd: string,
  replay: Environment,
  signal: AbortSignal,
  session: string | undefined,
  catchUp: string,
  of: SessionOf,
  rolesDir: string | undefined,
  what: string
): Promise<void> {
  const inherited = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => !name.startsWith(REPLAY_PREFIX))
  );
  const handed =
    of.kind === "owner"
      ? { [REPLAY_VARIABLES.partEnd]: of.partEnd }
      : of.kind === "question"
        ? { [REPLAY_VARIABLES.question]: of.question }
        : { [REPLAY_VARIABLES.subOwner]: of.subOwner };
  const proc = Bun.spawn([...command], {
    env: {
      ...inherited,
      [REPLAY_VARIABLES.dispatch]: replay.DISPATCH_URL,
      [REPLAY_VARIABLES.bin]: (replay.PATH ?? "").split(":")[0],
      [REPLAY_VARIABLES.run]: replay.SKILL_SCENARIO_RUN,
      [REPLAY_VARIABLES.checkout]: cwd,
      [REPLAY_VARIABLES.session]: session,
      [REPLAY_VARIABLES.catchUp]: catchUp,
      ...handed,
      ...(rolesDir === undefined ? {} : { [REPLAY_VARIABLES.roles]: rolesDir }),
    },
    stdin: "ignore",
    stdout: "inherit",
    stderr: "inherit",
    signal,
  });
  const status = await proc.exited;
  if (status !== 0) throw new SessionFailed(`${what} exited ${status}`);
}

/** Updates each issue's taken plan from the 2xx register_plan lines of one session's log, the
 * daemon.log of the session's directory `dir` (registeredPlans). Once a document is taken, only a
 * later version of that same document replaces it. Of the owner's log it reads the lines of its
 * planning part alone, the first `registrations` of its part-end.json (run-files.ts partEndOf), as
 * the scorer reads the part's writes alone: a plan the owner registered after its part ended,
 * before the abort took, is no part of the case, so no sub-owner starts from it. A directory with
 * no part-ended.txt, a sub-owner's, is read whole. A session's log it cannot read, or an owner's
 * part-end.json that names no registrations, is the rig's fault, thrown. */
export async function takePlans(
  dir: string,
  issues: readonly string[],
  taken: Map<string, { artifactId: string; version: number }>,
  registerPlan: typeof LegionPlanRegisterRequest
): Promise<void> {
  const end = partEndOf(dir);
  const cut = end?.registrations;
  if (end !== undefined && cut === undefined)
    throw new Error(
      `${path.join(dir, "part-end.json")} names no registrations, the lines of daemon.log the owner's planning part holds, which the sub-owners start from`
    );
  const registered = registeredPlans(
    await readFile(path.join(runEvidenceDir(dir), "daemon.log"), "utf8"),
    registerPlan
  ).filter((plan) => cut === undefined || plan.line <= cut);
  for (const { issue, artifactId, version } of registered) {
    const held = taken.get(issue);
    if (
      issues.includes(issue) &&
      (held === undefined || (held.artifactId === artifactId && version > held.version))
    )
      taken.set(issue, { artifactId, version });
  }
}

/** How many lines `file` holds, 0 for a file that does not exist yet. */
async function linesOf(file: string): Promise<number> {
  try {
    return (await readFile(file, "utf8")).split("\n").filter((line) => line.trim() !== "").length;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return 0;
    throw error;
  }
}

/** Starts each sub-owner the run's taken plans name, once its owner's session has ended, in the
 * case world the replay still serves. The plan of each planned issue is the newest version the
 * label's own `register_plan` route took (takePlans, the owner's service log first, from
 * runEvidenceDir, up to the end of its planning part): Legion runs no plan it did not take.
 * Of those plans, in the case's order of its planned issues and each plan's block order, the
 * first task that names an `owner` and whose sub-owner has not started yet starts next through
 * `start` with its file
 * (`<dir>/sub-owner.json`: its issue, its task and that plan, as owner-cases.sh's
 * owner_cases_session gives it to the label's launch) and a session of its own (`newSession`).
 * Once it ends, the versions its own register_plan took are laid over the others, so a part that
 * names an owner of its own starts its sub-owner too, in block order, each task once. Each
 * sub-owner's directory is `sub-owners/<issue>/<task>` of the run's; its session's writes start
 * after the lines case/dispatch-writes.jsonl holds when it starts. Answers each sub-owner started,
 * with how its session ended (its out.txt's last line); a session that did not end as a run ends
 * is the rig's fault, thrown. */
async function subOwnerSessions(
  runDir: string,
  kase: OwnerCase,
  dispatch: string,
  newSession: () => string,
  start: (session: string, what: string, subOwner: string) => Promise<void>,
  registerPlan: typeof LegionPlanRegisterRequest
): Promise<SubOwnerStart[]> {
  const taken = new Map<string, { artifactId: string; version: number }>();
  await takePlans(runDir, kase.plans, taken, registerPlan);
  const versions = new Map<string, Promise<PlanRequest>>();
  const versionOf = (artifactId: string, version: number) => {
    const key = `${artifactId} ${version}`;
    const known = versions.get(key) ?? planVersion(dispatch, artifactId, version);
    versions.set(key, known);
    return known;
  };
  const started: SubOwnerStart[] = [];
  for (;;) {
    let next: { issue: string; task: string; role: string; plan: PlanRequest } | undefined;
    for (const issue of kase.plans) {
      const version = taken.get(issue);
      if (version === undefined) continue;
      const plan = await versionOf(version.artifactId, version.version);
      const block = plan.blocks.find(
        (each) =>
          each.type === "plan_task" &&
          (each.attributes.owner ?? "") !== "" &&
          !started.some((one) => one.issue === issue && one.task === each.id)
      );
      if (block !== undefined) {
        next = { issue, task: block.id, role: block.attributes.owner ?? "", plan };
        break;
      }
    }
    if (next === undefined) return started;
    for (const [name, value, schema] of [
      ["issue", next.issue, issueKey],
      ["task", next.task, taskId],
    ] as const)
      if (!schema.safeParse(value).success)
        throw new Refusal(
          `the taken plan ${next.plan.artifactId} version ${next.plan.version} of ${next.issue} names ${name} ${JSON.stringify(value)}, which is no ${name === "issue" ? "Dispatch issue key" : "plan task id"}`
        );
    const dir = `sub-owners/${next.issue}/${next.task}`;
    await mkdir(path.join(runDir, dir), { recursive: true });
    const file = path.join(runDir, dir, "sub-owner.json");
    await writeFile(file, json({ issue: next.issue, task: next.task, plan: next.plan }));
    const writesFrom = (await linesOf(path.join(runDir, "case", "dispatch-writes.jsonl"))) + 1;
    const session = newSession();
    const what = `the sub-owner's session of task ${next.task} of ${next.issue}`;
    await start(session, what, file);
    const out = path.join(runDir, dir, "out.txt");
    const ended = /^exit=(0|bound)$/.exec(exitOf(path.join(runDir, dir)) ?? "")?.[1];
    if (ended === undefined)
      throw new Refusal(`${what} ended with no exit=0 or exit=bound in ${out}`);
    const { issue, task, role } = next;
    started.push(SubOwnerStart.parse({ issue, task, role, session, dir, writesFrom, exit: ended }));
    await takePlans(path.join(runDir, dir), kase.plans, taken, registerPlan);
  }
}

/** Asks the owner the arm's question, where the run starts sub-owners, once the last of them has
 * ended: through `start`, the owner's session again under its own replay session, handed the run's
 * questions.txt, which the owner's session wrote (owner-cases.sh owner_cases_session: the owner's
 * transcript resumed, its files in `question/` of the run's). An arm asked no question, `asks`
 * false, is asked none, and nor is an owner whose session ended at its bound, as the owner's own
 * session sends no question past its bound in a run that starts no sub-owner. Its writes start
 * after the lines case/dispatch-writes.jsonl holds when it starts. Answers where they start and how
 * the turn ended (its out.txt's last line), or undefined where it asks none; a turn that did not
 * end as a run ends is the rig's fault, thrown. */
async function questionTurn(
  runDir: string,
  asks: boolean,
  start: (question: string) => Promise<void>
): Promise<QuestionTurn | undefined> {
  if (!asks || exitOf(runDir) !== "exit=0") return undefined;
  const writesFrom = (await linesOf(path.join(runDir, "case", "dispatch-writes.jsonl"))) + 1;
  await start(path.join(runDir, "questions.txt"));
  const dir = path.join(runDir, "question");
  const ended = /^exit=(0|bound)$/.exec(exitOf(dir) ?? "")?.[1];
  if (ended === undefined)
    throw new Refusal(
      `the owner's question turn ended with no exit=0 or exit=bound in ${path.join(dir, "out.txt")}`
    );
  return QuestionTurn.parse({ writesFrom, exit: ended });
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
    { keptParsers, runStagedCase },
    { StagedCase, servedCommit, deploymentRoles },
    { capturedReads, caseKeys, filedPlans },
    { checkoutFrom, gitEnvironment },
    { openDispatchBlocks },
    { parseInstant },
    { ARMS, ownerCasesSet, runPlans, statesAfter },
    { splitWorld },
    { checkLabelPlan, labelTree },
    { LegionPlanRegisterRequest },
  ] = await Promise.all([
    import("./rebuild"),
    import("./rebuild-case"),
    import("./planning-capture"),
    import("./case-patch"),
    import("./dispatch-blocks"),
    import("./production-dispatch"),
    import("./owner-cases"),
    import("./split-world"),
    import("./label-features"),
    // A static import would load daemon API schemas for gateway-429, which reads only transcripts.
    import("@legion/contracts/legion-api"),
  ]);
  const bundle = StagedCase.parse(JSON.parse(text));
  const lacked = optInsLacked(bundle);
  if (lacked.length > 0)
    throw new Refusal(`the staged case of ${kase.case} lacks ${lacked.join(", and ")}`);
  const label = await featuresNamed(
    "SKILL_SCENARIOS_LABEL_FEATURES",
    "a run requires its label's features record"
  );
  const sourceFeatures = await featuresNamed(
    "SKILL_SCENARIOS_SOURCE_FEATURES",
    "applicability requires the original source head before controls"
  );
  const checkout = process.env.SKILL_SCENARIOS_LABEL_CHECKOUT;
  if (label.features.joinedSteps.present && !checkout)
    throw new Refusal("joinedSteps present requires SKILL_SCENARIOS_LABEL_CHECKOUT");
  const set = ownerCasesSet(sourceFeatures.features, kase.set);
  if (set.outcome === "not run") throw new Refusal(`set ${kase.set} not run: ${set.reason}`);
  const roles = deploymentRoles(bundle.world);
  const refused = rolesRefusal(kase, roles, bundle.world.fact);
  if (refused !== undefined) throw new Refusal(refused);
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
  // A case of split runs in the world its fact makes of the bundle (split-world.ts), which the
  // replay, case.json and captured-reads.json each take; the bundle is the case as captured.
  const split = kase.set === "split" ? splitWorld(kase, bundle) : undefined;
  const world = split?.staged ?? bundle;
  let rolesDir: string | undefined;
  const catchUp = await catchUpFile(runDir, bundle);
  // SKILL_SCENARIOS_OWNER_CASES_ORIGIN (the header) is a local repository, which git reads with the
  // file protocol; unset, runStagedCase fetches from GitHub.
  const origin = process.env.SKILL_SCENARIOS_OWNER_CASES_ORIGIN;
  const built = process.env.SKILL_SCENARIOS_DISPATCH_BLOCKS;
  const parsers = process.env.SKILL_SCENARIOS_PARSERS;
  // Whether the run starts sub-owners once the owner's session ends, decided once, from the
  // original source head's record: the owner's planning part ends at the act they start from, and
  // the question comes after them.
  const startsSubOwners = sourceFeatures.features.subOwners.present;
  const partEnd: PartAct = startsSubOwners ? "register-plan" : "plan-write";
  const asks = Object.hasOwn(ARMS, arm) && ARMS[arm as keyof typeof ARMS].question;
  // The sub-owners the run started, and its question turn after them, where it starts them.
  let started: SubOwnerStart[] | undefined;
  let question: QuestionTurn | undefined;
  const planChecks: JoinedPlanCheck[] | undefined = label.features.joinedSteps.present
    ? []
    : undefined;
  const parserRecord = await runStagedCase(
    split === undefined ? text : JSON.stringify(world),
    path.join(runDir, "case"),
    process.env,
    async (cwd, replay, signal, newSession) => {
      // The repository's role files are in the checkout before any session starts, so the
      // label's launch tells the owner each role in every arm.
      if (roles !== undefined && rolesDir === undefined)
        rolesDir = await writeRoleFiles(cwd, roles);
      // Every session holds the case's catch-up record; the owner's starts on its catch-up, a
      // sub-owner's on the label's own start of it, and the question turn on the question
      // (owner-cases.sh owner_cases_session).
      const start = (session: string | undefined, what: string, of: SessionOf) =>
        runSession(command, cwd, replay, signal, session, catchUp, of, rolesDir, what);
      const owner = replay.SKILL_REBUILD_SESSION_ID;
      await start(owner, "the owner's session", { kind: "owner", partEnd });
      if (startsSubOwners) {
        started = await subOwnerSessions(
          runDir,
          kase,
          replay.DISPATCH_URL ?? "",
          newSession,
          (session, what, subOwner) => start(session, what, { kind: "sub-owner", subOwner }),
          LegionPlanRegisterRequest
        );
        question = await questionTurn(runDir, asks, (file) =>
          start(owner, "the owner's question turn", { kind: "question", question: file })
        );
      }
      if (planChecks !== undefined) {
        if (checkout === undefined || labelTree(checkout) !== label.labelTree)
          throw new Refusal("the stored-plan check's checkout does not match the run label's tree");
        const writes = jsonLines(runDir, "case/dispatch-writes.jsonl", AnsweredWriteLine);
        const plans = runPlans({
          case: kase,
          writes,
          subOwners: started,
          partWrites: partEndOf(runDir)?.writes,
          questionFrom: question?.writesFrom,
        });
        const joined = [...plans].flatMap(([issue, each]) =>
          each.filter(hasJoinedSteps).map((plan) => ({ issue, plan }))
        );
        for (const { issue, plan } of joined) {
          const request = {
            ...(await storedPlanVersion(
              replay.DISPATCH_URL ?? "",
              plan.artifact,
              statesAfter(writes, plan)
            )),
            ...(rolesDir === undefined ? {} : { rolesDir }),
          };
          planChecks.push(
            JoinedPlanCheck.parse({
              issue,
              line: plan.line,
              markdown: plan.markdown,
              ...checkLabelPlan(checkout, request),
            })
          );
        }
        if (labelTree(checkout) !== label.labelTree)
          throw new Refusal("the label's tree changed during its stored-plan checks");
      }
    },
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
      caseRecord(
        kase,
        world,
        arm,
        family,
        parserRecord,
        label,
        sourceFeatures,
        roles,
        split,
        started,
        question,
        planChecks
      )
    )
  );
  await writeFile(path.join(runDir, "captured-reads.json"), json(capturedReads(world)));
}

/** The error of the first turn of a transcript of the run, its owner's or a sub-owner's
 * (`sub-owners/<issue>/<task>` of the run's directory), that ended on a model error (transcript.ts
 * modelFailure, which score.ts's rig errors quote), when that error names a 429, and undefined
 * otherwise. Oh My Pi writes a request its retries could not get past as such a message, its
 * errorMessage led by the HTTP status (`429 …`). */
function gateway429(runDir: string): string | undefined {
  for (const dir of runSessionDirs(runDir)) {
    const error = modelFailure(session(dir));
    if (error !== undefined && /\b429\b/.test(error)) return error;
  }
  return undefined;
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
