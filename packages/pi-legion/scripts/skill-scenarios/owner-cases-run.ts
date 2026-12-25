#!/usr/bin/env bun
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

class Refusal extends Error {}
class SessionFailed extends Error {}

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

type PartAct = "register-plan" | "plan-write";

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
      ? "world.roles, the roles its repository defines"
      : "world.fact, the fact that names them"
  );
  return lacked.length === 0
    ? undefined
    : `the staged case of ${kase.case}, a case of b3, lacks ${lacked.join(", and ")}`;
}

const json = (value: unknown) => `${JSON.stringify(value)}\n`;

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

async function catchUpFile(runDir: string, { catchUp }: StagedCase): Promise<string> {
  const file = path.resolve(runDir, "catch-up-record.json");
  await writeFile(file, json(catchUp));
  return file;
}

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

async function featuresNamed(variable: string, need: string): Promise<LabelFeatures> {
  const file = process.env[variable];
  if (!file) throw new Refusal(`${variable} is unset: ${need}`);
  return LabelFeatures.parse(JSON.parse(await readFile(file, "utf8")));
}

type SessionOf =
  | { kind: "owner"; partEnd: PartAct }
  | { kind: "question"; question: string }
  | { kind: "sub-owner"; subOwner: string };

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

async function linesOf(file: string): Promise<number> {
  try {
    return (await readFile(file, "utf8")).split("\n").filter((line) => line.trim() !== "").length;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return 0;
    throw error;
  }
}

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
  const split = kase.set === "split" ? splitWorld(kase, bundle) : undefined;
  const world = split?.staged ?? bundle;
  let rolesDir: string | undefined;
  const catchUp = await catchUpFile(runDir, bundle);
  const origin = process.env.SKILL_SCENARIOS_OWNER_CASES_ORIGIN;
  const built = process.env.SKILL_SCENARIOS_DISPATCH_BLOCKS;
  const parsers = process.env.SKILL_SCENARIOS_PARSERS;
  const startsSubOwners = sourceFeatures.features.subOwners.present;
  const partEnd: PartAct = startsSubOwners ? "register-plan" : "plan-write";
  const asks = Object.hasOwn(ARMS, arm) && ARMS[arm as keyof typeof ARMS].question;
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
      if (roles !== undefined && rolesDir === undefined)
        rolesDir = await writeRoleFiles(cwd, roles);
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
