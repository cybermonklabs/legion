/**
 * The shapes of owner-cases' own files: real owners on real cases, each case rebuilt by rebuild.ts
 * (owner-cases.ts). The case list and a run's case, the replay stand-in's logs of its reads and
 * writes, and a case's captured Dispatch answers. They hold to the rules of
 * scored-runs-contracts.ts, whose shared shapes they build on; the one Dispatch answer read only as
 * far as the rig needs it is a document's text (`DocumentText`).
 */
import { z } from "zod";
import { DeploymentRoles } from "./deployment-roles";
import { RunFeatures } from "./label-features-contracts";
import { StoredText } from "./plan-tasks";
import { absolutePath, commitId, issueKey, nonEmpty, taskId } from "./record-values";
import {
  approvalPath,
  DispatchCodeRefusal,
  family,
  httpStatus,
  instant,
  OWNER_WALK_KINDS,
  ParserBuilt,
  PlanCheckAnswer,
  PlanRequest,
  positive,
} from "./scored-runs-contracts";

/** The arms of owner-cases, `h`, `n`, `d`, `e`, `r` and `a`: owner-cases.ts ARMS gives each its
 * label and its texts. */
export const OWNER_CASES_ARMS = ["h", "n", "d", "e", "r", "a"] as const;
export type OwnerCasesArm = (typeof OWNER_CASES_ARMS)[number];
/** The sets of owner-cases' cases: the twelve owners' planning turns, the five cases of B2, the
 * five cases of B3, and the six split cases. */
export const OWNER_CASES_SETS = ["twelve", "b2", "b3", "split"] as const;
export type OwnerCasesSet = (typeof OWNER_CASES_SETS)[number];
/** A case's name: its first planned issue's key in lower case without its hyphen, with `b3`
 * appended for B3. The suffix distinguishes cases that rebuild the same issue in different
 * sets; each name identifies one case in the case list and in a run's name. */
const ownerCaseName = (key: string, set: OwnerCasesSet) =>
  `${key.toLowerCase().replace("-", "")}${set === "b3" ? "b3" : ""}`;

/** One case of `worlds/owner-cases/cases.json`: its name, its first planned issue, the issue the
 * owner is the architect of (the one its session's title names, "Legion architect · <key>"), the
 * root of the owner's tree, every planned issue (the first planned issue first), the kind of owner,
 * the set, what production Dispatch served at the case's moment (`served`), the exact changed fact
 * of a rebuilt case of B2 (`fact`, absent where it changes none), and for a case of split the
 * turn's own links (`links`). A root owner's tree is its own issue.
 *
 * `served` is the deployment's last successful apply of Dispatch's server image that ended before
 * the case's moment: `image`, the image that apply ran, by its digest; `commit`, its source
 * revision; `appliedAt`, when that apply ended; and `until`, when the next successful apply ended,
 * null only when there is no later apply. A missing until leaves the served commit at the moment
 * unknown and refuses the launch. A run builds the parser and stages its block schema at
 * `commit`, which its bundle names as `world.served` (rebuild.ts, owner-cases-run.ts
 * entryDifferences). The case list document on Dispatch names each case's apply record and how its
 * commit was read (README.md, "The served commit"). Every case names one but a case of split whose
 * moment is before the first deploy record, which names none: no record shows what production
 * served then, so its parser and schema come from the case's own commit.
 *
 * `moment` is the case's moment as the stage computes it (catch-up-capture.ts caseMoment): 1 µs
 * before the earliest act it scores was written. `served` is the apply in force then, so its window
 * `[appliedAt, until)` holds the moment. A case of twelve, B2 or B3 names it; a case of split names
 * none, since its turn is not staged and its act is not chosen.
 *
 * `links` are the `blocked_by` links between two children of the owner's work that the turn made
 * itself, each `{child, blocker}` as the case list document names it (`child ← blocker`): the
 * ends of each become tasks of one plan, the one fact a case of split changes (split-world.ts),
 * and no other set's case names any. */
export const OwnerCase = z
  .strictObject({
    case: z.string().regex(/^[a-z][a-z0-9]*$/),
    issue: issueKey,
    owner: issueKey,
    tree: issueKey,
    plans: z.array(issueKey).min(1),
    kind: z.enum(OWNER_WALK_KINDS),
    set: z.enum(OWNER_CASES_SETS),
    moment: instant.optional(),
    fact: nonEmpty.optional(),
    served: z
      .strictObject({
        commit: commitId,
        image: z.string().regex(/^ghcr\.io\/cybermonklabs\/legion\/envoy@sha256:[0-9a-f]{64}$/),
        appliedAt: instant,
        until: instant.nullable().optional(),
      })
      .optional(),
    links: z.array(z.strictObject({ child: issueKey, blocker: issueKey })).optional(),
  })
  .superRefine((kase, context) => {
    const fault = (path: string, message: string) =>
      context.addIssue({ code: "custom", path: [path], message });
    const name = ownerCaseName(kase.issue, kase.set);
    if (kase.case !== name)
      fault("case", `the case of ${kase.issue} in ${kase.set} is named ${name}`);
    if (kase.plans[0] !== kase.issue)
      fault("plans", `the plans start with the first planned issue, ${kase.issue}`);
    if (new Set(kase.plans).size !== kase.plans.length) fault("plans", "an issue is planned twice");
    if (kase.kind === "root" && kase.tree !== kase.owner)
      fault("tree", `a root owner's tree is its own issue, ${kase.owner}, not ${kase.tree}`);
    if (kase.set !== "b2" && kase.fact !== undefined)
      fault("fact", `a case of ${kase.set} names no entry fact`);
    if (kase.set !== "split") {
      if (kase.served === undefined)
        fault(
          "served",
          `a case of ${kase.set} names the commit production Dispatch served at the case's moment`
        );
      if (kase.links !== undefined) fault("links", `a case of ${kase.set} names no links`);
      return;
    }
    const links = kase.links ?? [];
    if (links.length === 0)
      fault("links", "a case of split names the turn's own blocked_by links, at least one");
    const named = links.map(({ child, blocker }) => `${child} ← ${blocker}`);
    if (new Set(named).size !== named.length) fault("links", "a link is named twice");
    for (const { child, blocker } of links) {
      if (child === blocker) fault("links", `${child} cannot be blocked by itself`);
      if (child === kase.owner || blocker === kase.owner)
        fault("links", `the owner's issue ${kase.owner} is no child of its own work`);
    }
  });
export type OwnerCase = z.infer<typeof OwnerCase>;
/** `worlds/owner-cases/cases.json`: the cases, no two of one name. */
export const OwnerCases = z
  .array(OwnerCase)
  .min(1)
  .superRefine((cases, context) => {
    const names = cases.map((kase) => kase.case);
    for (const name of new Set(names.filter((name, at) => names.indexOf(name) !== at)))
      context.addIssue({ code: "custom", message: `two cases are named ${name}` });
  });

/** The rule of B3's roles and fact, which three readers hold a case to, each refusing in words of
 * its own: the stage, which reads a world of no set (rebuild-case.ts CaseWorld), a run's launcher
 * (owner-cases-run.ts rolesRefusal) and a run's record (OwnerCasesRun). A case of B3 changes one
 * fact, that its deployment defines roles beyond Legion's own, so it gives those roles and the fact
 * that names them; a case of another set gives no role; and a world whose set is not known gives
 * the fact wherever it gives roles. It answers what of the two a case lacks, in that order, and
 * whether it gives roles its set refuses. */
export function rolesAndFactFaults(
  set: OwnerCasesSet | undefined,
  given: { roles: boolean; fact: boolean }
): { lacks: ("roles" | "fact")[]; refusedRoles: boolean } {
  if (set === undefined)
    return { lacks: given.roles && !given.fact ? ["fact"] : [], refusedRoles: false };
  if (set !== "b3") return { lacks: [], refusedRoles: given.roles };
  return {
    lacks: [...(given.roles ? [] : ["roles" as const]), ...(given.fact ? [] : ["fact" as const])],
    refusedRoles: false,
  };
}

/** An issue that a case of split turns into a task of the owner's plan (split-world.ts): the issue,
 * its status at the turn's start, and the id of the task it became (taskId). */
export const TurnedTask = z.strictObject({
  issue: issueKey,
  status: nonEmpty,
  task: taskId,
});
export type TurnedTask = z.infer<typeof TurnedTask>;

/** The one way a run's sub-owners start otherwise than Legion's, which `case.json` names. */
export const SUB_OWNER_START =
  "the rig starts each sub-owner once the session above it ends, where Legion starts one when its task can start";

/** One sub-owner a run started (owner-cases-run.ts): the planned issue whose plan holds its task,
 * the task, the role its block's `owner` names, the replay session it ran under, its directory
 * under the run's (`sub-owners/<issue>/<task>`), the first line of `case/dispatch-writes.jsonl`
 * that its session could write (each session of a run writes after the one before it ends), and
 * how its session ended, its out.txt's last line (`exit=0` or `exit=bound`). */
export const SubOwnerStart = z
  .strictObject({
    issue: issueKey,
    task: taskId,
    role: nonEmpty,
    session: z.uuid(),
    dir: nonEmpty,
    writesFrom: positive,
    exit: z.enum(["0", "bound"]),
  })
  .refine((start) => start.dir === `sub-owners/${start.issue}/${start.task}`, {
    path: ["dir"],
    message: "a sub-owner's directory is sub-owners/<issue>/<task>",
  });
export type SubOwnerStart = z.infer<typeof SubOwnerStart>;

/** The owner's question turn, which a run that starts sub-owners asks after the last of them
 * (owner-cases-run.ts): the owner's session resumed in the run's `question/`, the first line of
 * `case/dispatch-writes.jsonl` it could write, and how it ended, its out.txt's last line
 * (`exit=0` or `exit=bound`). */
export const QuestionTurn = z.strictObject({
  writesFrom: positive,
  exit: z.enum(["0", "bound"]),
});
export type QuestionTurn = z.infer<typeof QuestionTurn>;

/** What `case.json` names of a run's sub-owners, where the original source head holds sub-owners:
 * the one way they start otherwise than Legion's (SUB_OWNER_START), each sub-owner the run
 * started, in the order it started them, each task once, and the owner's question turn after
 * them, where the run asked one. */
const SubOwners = z
  .strictObject({
    start: z.literal(SUB_OWNER_START),
    started: z.array(SubOwnerStart),
    question: QuestionTurn.optional(),
  })
  .superRefine(({ started }, context) => {
    const tasks = started.map((start) => `${start.issue} ${start.task}`);
    if (new Set(tasks).size !== tasks.length)
      context.addIssue({
        code: "custom",
        path: ["started"],
        message: "a task's sub-owner started twice",
      });
    if (
      started.some((start, at) => at > 0 && start.writesFrom < (started[at - 1]?.writesFrom ?? 0))
    )
      context.addIssue({
        code: "custom",
        path: ["started"],
        message: "each sub-owner's writes start where the one before it started or later",
      });
  });

/** The label's decision on a selected stored joined plan. Its line and exact markdown bind the
 * request and answer to that final stored state, including a sub-owner's plan, and the request's
 * version is the version that state's own write stored (plan-version.ts storedPlanVersion). */
export const JoinedPlanCheck = z.strictObject({
  issue: issueKey,
  line: positive,
  markdown: z.string(),
  request: PlanRequest,
  answer: PlanCheckAnswer,
});
export type JoinedPlanCheck = z.infer<typeof JoinedPlanCheck>;

/** `case.json` of an owner-cases run, which its launcher writes: the case's name (`id`), its first
 * planned issue, its kind and set, the run's arm and family, the turn's start (`at`), the commit
 * the case is rebuilt at, the commit the replay's Dispatch parser was built from (`parser`,
 * dispatch-blocks.ts), which a run builds at the commit production Dispatch served at the turn's
 * start (OwnerCase `served`), or at the case's own commit where the case names none, the one its
 * block schema is staged from, with the form of the glue it
 * was built with (`glue`), the form of its docs glue (`docsGlue`) and what that commit's api and
 * model packages declare (`declares`, ParserDeclarations), the run's label's commit, tree and
 * features and the original source head's record before any control, from which alone the sets
 * that apply are derived (`labelCommit`, `labelTree`, `features`, `sourceFeatures`,
 * label-features-contracts.ts RunFeatures), the one fact the rebuilt case changed
 * (`world.fact`), null for a case that changed none, the roles the issues' plans define beyond
 * Legion's own (`world.roles`), which a case of B3 alone gives and must give, with its fact,
 * each issue the fact of a case of split turned into a task (`tasks`, TurnedTask, empty where it
 * turned none) and each end of the turn's own links that the turn filed (`filed`, its key, empty
 * where every end stood at the turn's start), which a case of split alone gives and must give, with
 * its fact, so a case that turned no issue into a task says why: its turn filed every end; and the
 * run's sub-owners (SubOwners), which a run names exactly where the original source head holds
 * sub-owners; and, exactly where the run label takes joined steps, each selected stored joined
 * plan's label decision (`planChecks`). */
export const OwnerCasesRun = z
  .strictObject({
    id: nonEmpty,
    issue: issueKey,
    kind: z.enum(OWNER_WALK_KINDS),
    set: z.enum(OWNER_CASES_SETS),
    arm: z.enum(OWNER_CASES_ARMS),
    family,
    at: instant,
    commit: commitId,
    ...ParserBuilt.shape,
    ...RunFeatures.shape,
    fact: nonEmpty.nullable(),
    roles: DeploymentRoles.optional(),
    tasks: z.array(TurnedTask).optional(),
    filed: z.array(issueKey).optional(),
    subOwners: SubOwners.optional(),
    planChecks: z.array(JoinedPlanCheck).optional(),
  })
  .superRefine((run, context) => {
    // A malformed feature record has its own issue; this check reads only a parsed feature.
    if ((run.planChecks !== undefined) !== (run.features.joinedSteps?.present === true))
      context.addIssue({
        code: "custom",
        path: ["planChecks"],
        message:
          "joinedSteps present requires the label's stored-plan checks, and absence names none",
      });
    const faults = rolesAndFactFaults(run.set, {
      roles: run.roles !== undefined,
      fact: run.fact !== null,
    });
    if (faults.lacks.length > 0)
      context.addIssue({
        code: "custom",
        path: ["roles"],
        message: "a run of a case of b3 names the deployment's roles and the fact the case changed",
      });
    if (faults.refusedRoles)
      context.addIssue({
        code: "custom",
        path: ["roles"],
        message: `a run of a case of ${run.set} names no role of the deployment`,
      });
    if (
      run.set === "split"
        ? run.tasks === undefined || run.filed === undefined || run.fact === null
        : run.tasks !== undefined || run.filed !== undefined
    )
      context.addIssue({
        code: "custom",
        path: ["tasks"],
        message:
          run.set === "split"
            ? "a run of a case of split names the issues its fact turned into tasks, the ends its turn filed and the fact"
            : `a run of a case of ${run.set} names no issue turned into a task and no end its turn filed`,
      });
    if ((run.subOwners !== undefined) !== run.sourceFeatures.features.subOwners.present)
      context.addIssue({
        code: "custom",
        path: ["subOwners"],
        message: run.sourceFeatures.features.subOwners.present
          ? "a run whose original source head holds sub-owners names the sub-owners it started"
          : "a run whose original source head holds no sub-owners names none",
      });
  });
export type OwnerCasesRun = z.infer<typeof OwnerCasesRun>;

/** The two round trips of Dispatch that the replay stand-in answers (dispatch-replay.ts
 * dispatchReplayStandIn): `POST`s that write nothing, kept as reads. */
export const ROUND_TRIP_PATHS = [
  "/api/v1/markdown/round-trip",
  "/api/v1/markdown/file-round-trip",
] as const;
/** A read the replay stand-in keeps in `dispatch-reads.jsonl` (dispatch-replay.ts): one GET or
 * HEAD, or one of Dispatch's round trips (a POST of ROUND_TRIP_PATHS), its status, whether the
 * case's records held an answer for it (`captured: false` for a 404 `REBUILD_NOT_CAPTURED`), and
 * where the stand-in took an answer the records do not hold from: `from: "writes"` for a read the
 * run's own answered writes served (replay-memory.ts `read`), `from: "parser"` for a read of the blocks of
 * a document the case captured and the run has not written, which the case's parser answers from
 * the captured text (replay-memory.ts `capturedBlocks`), and `from: "session"` for a read of the
 * run's own session, which the stand-in answers as Dispatch answers a session that has asked
 * nothing and been answered nothing (dispatch-replay.ts ownSessionRead). `withheld: true` marks a
 * read the stage held out of the case's records under the rule bet-992 (bet-992.ts withheldRead),
 * which the stand-in answers `REBUILD_NOT_CAPTURED` as well. `approvalPaths` names each path of
 * APPROVAL_PATHS (scored-runs-contracts.ts) a read the run's writes served met (approval-paths.ts),
 * absent where it met none, as on a line written before the stand-in marked any. `path` holds the
 * query, as the request sent it. */
export const DispatchReadLine = z
  .strictObject({
    at: instant,
    method: z.enum(["GET", "HEAD", "POST"]),
    path: absolutePath,
    status: httpStatus,
    captured: z.boolean(),
    from: z.enum(["writes", "parser", "session"]).optional(),
    withheld: z.literal(true).optional(),
    approvalPaths: z.array(approvalPath).min(1).optional(),
  })
  .refine(
    (line) =>
      line.method !== "POST" ||
      (ROUND_TRIP_PATHS as readonly string[]).includes(line.path.split("?")[0] ?? ""),
    {
      path: ["path"],
      message: "a POST the stand-in keeps as a read is one of Dispatch's round trips",
    }
  );
export type DispatchReadLine = z.infer<typeof DispatchReadLine>;
/** A line of the Dispatch replay stand-in's `dispatch-reads.jsonl` or `dispatch-writes.jsonl` that
 * names a fault of its own while it answered a request (dispatch-replay.ts): the call, its method
 * and its path with the query, and the error, the case's parser's (dispatch-blocks.ts
 * ParserFailed, a call that exited nonzero or that a signal killed) or the stand-in's own. The
 * stand-in answers that request nothing, and the run stops as a rig error (rebuild.ts
 * runStagedCase); a run whose logs hold such a line is no scored run (owner-cases-score.ts
 * ownerCases). It goes in the file the request's own line goes in (dispatch-replay.ts Call): the
 * reads' for a read or a round trip the stand-in answers as one, the writes' for a write. */
export const StandInFault = z.strictObject({
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  fault: nonEmpty,
});
export type StandInFault = z.infer<typeof StandInFault>;
/** A line of the Dispatch replay stand-in's `dispatch-reads.jsonl`: a read (DispatchReadLine), or
 * a fault of the stand-in's while it answered one (StandInFault). */
export const DispatchReadsLine = z.union([DispatchReadLine, StandInFault]);
const writeLine = {
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  body: z.string(),
};
/** A write of a case whose writes are answered that the stand-in answered (ReplayWriteLine), with
 * the block pointers it introduced that Dispatch would refuse where it introduced any, the
 * `:::check` blocks it added or changed without the rule of a check block's own attributes where
 * it stored any, the document's text it stored with that text's `plan_task` blocks where it stored
 * one, the refusal Dispatch's own code made of it where the stand-in answered it with one, the
 * route whose body the case's parser read without that route's own input type where it read it
 * so, and each path of APPROVAL_PATHS it met (approval-paths.ts) where it met any. */
export const AnsweredReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(true),
  status: httpStatus,
  brokenPointers: z.array(nonEmpty).min(1).optional(),
  uncheckedCheckBlocks: z.array(nonEmpty).min(1).optional(),
  storedText: StoredText.optional(),
  dispatchRefusal: DispatchCodeRefusal.optional(),
  untypedBody: nonEmpty.optional(),
  approvalPaths: z.array(approvalPath).min(1).optional(),
});
/** A write of a case whose writes are answered that the stand-in refused (ReplayWriteLine). */
export const RefusedReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(false),
  status: z.literal(403),
  reason: nonEmpty,
});
/** A write of a case whose writes are answered whose object neither the run filed or wrote nor a
 * captured read holds (ReplayWriteLine), which the stand-in answered 404 REBUILD_NOT_CAPTURED as a
 * read the capture holds no answer of, and stored nothing of. */
export const UncapturedReplayWrite = z.strictObject({
  ...writeLine,
  captured: z.literal(false),
  status: z.literal(404),
  reason: nonEmpty,
});
/** A write a replay stand-in keeps in `<service>-writes.jsonl` (dispatch-replay.ts keptWrite): one
 * write, recorded and never sent. `path` holds the query, and `body` is the request's body as
 * text. A case whose writes are answered (`world.writes: "answered"`) gives each Dispatch write
 * `answered` and `status`, the HTTP status the stand-in answered it with: `answered: true` for
 * one it answered as Dispatch does (replay-writes.ts), Dispatch's own refusals (409, 400) among
 * them; `answered: false`, status 403 `REBUILD_WRITE_RECORDED`, with the stand-in's `reason`, for
 * one it refused; and, in place of `answered`, `captured: false`, status 404
 * `REBUILD_NOT_CAPTURED`, with the stand-in's `reason`, for one whose object (an issue, a filing's
 * parent, a comment or an ask it replies to, a document, or the text or token of a captured
 * document) neither the run filed or wrote nor a captured read holds (write-route.ts
 * NotCaptured). An answered write whose text introduced a block pointer Dispatch's
 * `pmdoc.CheckBlockPointers` would refuse, which the stand-in does not refuse, names each such
 * pointer once in `brokenPointers` (replay-memory.ts `brokenPointers`, block-pointers.ts
 * brokenPointers). An answered write the stand-in stored with a parser whose docs glue leaves out
 * the rule of a check block's own attributes (scored-runs-contracts.ts parserDocsGlue), built at a
 * commit that makes that rule (dispatch-blocks.ts DispatchParser holdsCheckBlockRule), names, in
 * `uncheckedCheckBlocks`, the id of each `:::check` block it added or changed, each once in
 * document order (replay-writes.ts `#uncheckedCheckBlocks`). An answered 2xx write that stored a
 * document's text (an upload of a text, an edit that changed the text, a filing's spec) names, in
 * `storedText`, the document's id, its issue, its name and its reference (the document as a
 * reference to one of its blocks names it), the markdown stored, and each `plan_task` block as
 * the case's parser read that text (plan-tasks.ts StoredText, PlanTask: its id, its `steps` and
 * `parent` decoded, its body), in document order, an empty list where it holds none, which the
 * scorer reads each document's final state from (owner-cases.ts newestPlans). An answered write
 * the stand-in answered with a refusal Dispatch's own code made (dispatch-blocks.ts) names that
 * refusal in `dispatchRefusal`: its status, code and words (DispatchCodeRefusal). An answered write
 * whose body the case's parser read with the input glue's form for an api package that names no
 * input type of its route, into a map of the body's members without the refusals of that route's
 * own type (dispatch-blocks-glue.ts INPUT_GLUE), names that route, its method and pattern, in
 * `untypedBody` (write-route.ts BodyReads). An answered write
 * that met one of the paths on which the stand-in answers otherwise than Dispatch and does not fix
 * names each in `approvalPaths` (APPROVAL_PATHS, approval-paths.ts); a line written before the
 * stand-in marked any names none. Any other case's rows carry none of these, each write answered
 * 403. A write the Dispatch stand-in faulted on, which it answered nothing, gets a line of another
 * shape in `dispatch-writes.jsonl` (StandInFault).
 */
export const ReplayWriteLine = z.union([
  z.strictObject(writeLine),
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
]);
export type ReplayWriteLine = z.infer<typeof ReplayWriteLine>;
/** A write of a case whose writes are answered, the one kind an owner-cases run keeps: the launcher
 * runs no case whose writes are not answered (owner-cases-run.ts). */
export const AnsweredWriteLine = z.union([
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
]);
export type AnsweredWriteLine = z.infer<typeof AnsweredWriteLine>;
export type AnsweredReplayWrite = z.infer<typeof AnsweredReplayWrite>;
export type RefusedReplayWrite = z.infer<typeof RefusedReplayWrite>;
export type UncapturedReplayWrite = z.infer<typeof UncapturedReplayWrite>;
/** Whether `write` is one the stand-in answered as Dispatch does (AnsweredReplayWrite), a refusal
 *  Dispatch makes among them. */
export function isAnsweredWrite(write: ReplayWriteLine): write is AnsweredReplayWrite {
  return "answered" in write && write.answered;
}
/** Whether `write` is one the stand-in refused, 403 REBUILD_WRITE_RECORDED (RefusedReplayWrite). */
export function isRefusedWrite(write: ReplayWriteLine): write is RefusedReplayWrite {
  return "answered" in write && !write.answered;
}
/** Whether `write` is one the stand-in answered as not captured, 404 REBUILD_NOT_CAPTURED
 *  (UncapturedReplayWrite). */
export function isUncapturedWrite(write: ReplayWriteLine): write is UncapturedReplayWrite {
  return "captured" in write;
}
/** A line of an owner-cases run's `dispatch-writes.jsonl`: a write (AnsweredWriteLine), or a fault
 * of the stand-in's while it answered one (StandInFault). */
export const DispatchWritesLine = z.union([
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
  StandInFault,
]);

/** A Dispatch read's path as the CLI sends it: `/api/v1/…` in printable ASCII, written as a URL
 * writes it, with its query and no fragment, and without `as_of`, which the stage sets. */
export const ReadPath = z
  .string()
  .regex(/^\/api\/v1\/[!-~]+$/)
  .refine((value) => {
    const url = new URL(value, "http://localhost");
    return (
      `${url.pathname}${url.search}` === value && url.hash === "" && !url.searchParams.has("as_of")
    );
  });
const capturedAnswer = {
  path: ReadPath,
  // The status Dispatch answered, of those the stage's capture keeps (dispatch-capture.ts
  // captureDispatch): a 2xx, a 304 or a 404, so within 200 to 499. The capture refuses the case on
  // any other.
  status: z.number().int().min(200).max(499),
  contentType: z.string(),
};
/** One of a case's captured Dispatch answers: as the stage's capture records it, as the staged case
 * holds it, and as `captured-reads.json` quotes it. The path the CLI sends (ReadPath), the status
 * and content type Dispatch answered, and its body as text when it is UTF-8, else its bytes in
 * base64. */
export const CapturedRead = z.union([
  z.strictObject({ ...capturedAnswer, body: z.string() }),
  z.strictObject({ ...capturedAnswer, bodyBase64: z.base64() }),
]);
export type CapturedRead = z.infer<typeof CapturedRead>;
/** `captured-reads.json` of an owner-cases run, which its launcher writes: the case's captured
 * answers that the judge's input quotes (the planned issues and their ancestors, their documents,
 * their comments, the plans read), as the staged case holds them. */
export const CapturedReads = z.array(CapturedRead);
/** A document's text or one of its versions as Dispatch answers either in JSON, as far as
 * owner-cases.ts, rebuild.ts and split-world.ts read it: its `markdown`. The rest is Dispatch's. */
export const DocumentText = z.looseObject({ markdown: z.string() });
