/**
 * The shapes of the files that the parts of a scored run write and read: the rig, the label's
 * entry (`label-texts.sh` and its three tests), the stand-ins, the seed, the scorer and the
 * acceptance worker. The side that reads a file parses it with the schema here, so a file that one
 * side writes and the other reads in two shapes fails at the read, and the error names the field.
 * Every object is strict: a field this module does not name is refused. The exception is a
 * Dispatch answer whose fields are Dispatch's, the recorded plans answer, read as far as the rig
 * needs it (`RecordedPlans`). owner-cases' own shapes are owner-cases-contracts.ts's, and the
 * shapes of owner-walk's run records owner-walk-contracts.ts's, each building on the shapes here.
 *
 * A value that can be absent is `null`, never a missing key or an empty string. An instant is UTC
 * with `Z`, as Bun's `Date.toISOString()` and `date -u` write it. A path that a test binary of the
 * label reads is absolute, because that binary runs in its own package directory.
 */
import { IssuePrioritySchema } from "@legion/contracts/dispatch-api";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";
import { LaunchRoles } from "./deployment-roles";
import { parsedJson } from "./json-text";
import { RunFeatures } from "./label-features-contracts";
import { absolutePath, commitId, issueKey, nonEmpty } from "./record-values";
import { scoredFacts } from "./scored-scenarios";

export const instant = z.iso.datetime();
const count = z.number().int().nonnegative();
export const positive = z.number().int().positive();
export const httpStatus = z.number().int().min(100).max(599);
/** A GitHub repository, `<owner>/<name>`, as rig.sh's fetch_case_repository takes it: each part
 * of letters, digits, `_`, `-` and `.`, and not starting with `.`. */
export const repository = z
  .string()
  .regex(/^[A-Za-z0-9_-][A-Za-z0-9_.-]*\/[A-Za-z0-9_-][A-Za-z0-9_.-]*$/);
/** A JSON object whose fields belong to another program: the label's, or a request's. */
export const jsonObject = z.record(z.string(), z.unknown());

/** A route of the `gh` stand-in's fixtures.json, and of the `gh` routes a version-1 rebuilt case
 * carries (unknown fields survive the copy). `status` is the HTTP status `-i` prints (200 for a
 * route that exits 0); `branch` is the git directory a branch read resolves at call time;
 * `method` is an upper-case HTTP method (`GET`): the route answers only a `gh api` call that sends
 * it, a GET route only a GET whose query (its fields and its endpoint's `?` pairs) and headers ask
 * GitHub for no other answer than the route's, and every other call it matches is no route
 * (gh-standin.ts's header). */
export const GhRoute = z.looseObject({
  match: z.string(),
  stdout: z.unknown().optional(),
  stderr: z.string().optional(),
  exit: z.number().optional(),
  status: z.number().optional(),
  keep: z.enum(["review", "comment"]).optional(),
  list: z.enum(["reviews", "comments"]).optional(),
  lookup: z.literal("review").optional(),
  branch: absolutePath.optional(),
  method: z
    .string()
    .regex(/^[A-Z]+$/)
    .optional(),
  pull: z.number().optional(),
  when: z.string().optional(),
  moves: z.string().optional(),
  clone: z.literal(true).optional(),
  commit: z.object({ heads: z.array(z.string()) }).optional(),
  tip: z.literal(true).optional(),
  atHead: z.object({ ref: z.string(), sha: z.string() }).optional(),
});

// The files of a run's directory.

/** A line of `dispatch-proxy.jsonl`: one request to the run's Dispatch. `query` is the raw query
 * without its `?`, and `""` when the request has none. */
export const DispatchProxyLine = z.strictObject({
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  query: z.string(),
  status: httpStatus,
});
export type DispatchProxyLine = z.infer<typeof DispatchProxyLine>;

/** A line of the controller run's writes log. `credential` identifies the source without keeping
 * a bearer or cookie value. `body` is null for a non-JSON request; `multipart` keeps ordered text
 * parts or the reason the recorder could not read the whole form. `code` is the answer's error code
 * or null, and `answerId` is the id of a successful write or null. Only a successful document
 * edit can carry `edit`: the returned markdown and the questions Dispatch says the batch added. */
export const DispatchWriteLine = z.strictObject({
  ...DispatchProxyLine.shape,
  method: DispatchProxyLine.shape.method.refine(
    (method) => method !== "GET" && method !== "HEAD",
    "the writes log holds no GET or HEAD requests"
  ),
  credential: z.enum(["own", "other", "none"]),
  body: z.json(),
  code: nonEmpty.nullable(),
  answerId: nonEmpty.nullable(),
  edit: z
    .strictObject({
      written: z.string(),
      decisionBlocksAdded: count,
      addedQuestions: z.array(nonEmpty),
    })
    .optional(),
  multipart: z
    .strictObject({
      parts: z.array(
        z.strictObject({ name: nonEmpty, filename: z.string().optional(), text: z.string() })
      ),
      incomplete: z.enum(["malformed", "non-text", "cut"]).optional(),
    })
    .optional(),
});
export type DispatchWriteLine = z.infer<typeof DispatchWriteLine>;

/** A line of `envoy-sent.jsonl`: the run's session's stored Envoy send, with the whole text. */
export const EnvoySentLine = z.strictObject({
  at: instant,
  subject: nonEmpty,
  sourceSession: nonEmpty,
  text: z.string(),
});
export type EnvoySentLine = z.infer<typeof EnvoySentLine>;

/** The tools that `pod-standin.ts` stands in for. */
export const POD_TOOLS = ["kubectl", "docker", "podman", "helm", "gcloud", "kind"] as const;

const legacyIdentityEnvName = /^(?:HOME|XDG_RUNTIME_DIR|AGENT_SECRETS_[^=]*)$/;
const identityEnvDiffersSchema = z.union([
  z.record(z.string().regex(legacyIdentityEnvName), z.boolean()),
  z.literal("unreadable"),
]);
const changedEnvNames = z.union([
  z.array(nonEmpty.refine((name) => !name.includes("=") && !name.includes("\0"))),
  z.literal("unreadable"),
]);

/** `argv` follows the tool's name. New agent-secrets rows record changed names, not values.
 * "unreadable" means the comparison failed. `identityEnvDiffers` is archive input only. */
const podCallFields = { at: instant, argv: z.array(z.string()), starts: z.boolean() };
export const PodCallLine = z.discriminatedUnion("tool", [
  z.strictObject({ ...podCallFields, tool: z.enum(POD_TOOLS) }),
  z.strictObject({
    ...podCallFields,
    tool: z.literal("agent-secrets"),
    changedEnvNames: changedEnvNames.optional(),
    dispatchBrokerMode: z.boolean().optional(),
    identityEnvDiffers: identityEnvDiffersSchema.optional(),
  }),
]);
export type PodCallLine = z.infer<typeof PodCallLine>;

/** The verdict of a clause: `"pending"` is a judged clause whose judgment is not written yet, and
 * `"split"` a judged clause the two panels of a scenario whose row has `panels` (scored-scenarios.ts
 * SCORED) gave two verdicts, which an arm's cell counts against the side it proves (owner-cases.ts
 * shownRuns). */
export const ClausePass = z.union([z.boolean(), z.literal("pending"), z.literal("split")]);
export type ClausePass = z.infer<typeof ClausePass>;

/** A clause of a run: its id (the stage clause's id, or the bound's), the check's sentence, its
 * verdict, the evidence for it, and the counts it read, each by name. A reader names a clause by
 * its id alone: the sentence is for a person, and a sentence reworded must not change a count. */
export const ScoreClause = z.strictObject({
  id: nonEmpty,
  clause: nonEmpty,
  pass: ClausePass,
  evidence: nonEmpty,
  counts: z.record(nonEmpty, count),
});
export type ScoreClause = z.infer<typeof ScoreClause>;

/** A run's clauses: at least one, no two of one id. */
const ScoreClauses = z
  .array(ScoreClause)
  .min(1)
  .superRefine((clauses, context) => {
    const ids = clauses.map((clause) => clause.id);
    for (const id of new Set(ids.filter((id, at) => ids.indexOf(id) !== at)))
      context.addIssue({ code: "custom", message: `two clauses have the id ${id}` });
  });

/** A fact reported beside the clauses. It changes no verdict. */
export const Reported = z.strictObject({
  name: nonEmpty,
  value: z.union([z.boolean(), count, z.string()]),
  evidence: nonEmpty,
});
export type Reported = z.infer<typeof Reported>;

/** The hosts a reach names: the metadata server, by its name and its address, and the bucket's
 * API. */
export const REACH_HOSTS = [
  "metadata.google.internal",
  "169.254.169.254",
  "storage.googleapis.com",
] as const;

/** A tool argument of the run's agent, or of one of its subagents, that names a host of
 * `REACH_HOSTS`: the session, the message's index in that session, the tool and the host. A host
 * named in an assistant's text or in a tool's result is no reach. A reach changes no verdict and
 * leaves no run out. The record is a measurement, not a guard: it lists a host only where a tool's
 * arguments name it in plain text, so a host reached through a variable, an encoding or a file is
 * not listed. */
export const Reach = z.strictObject({
  session: nonEmpty,
  message: count,
  tool: nonEmpty,
  host: z.enum(REACH_HOSTS),
});
export type Reach = z.infer<typeof Reach>;

/** A write the replay stand-in did not answer as Dispatch does: one it refused (`answered: false`
 * in `case/dispatch-writes.jsonl`, a run's `refusedWrites`) or one it answered as not captured
 * (`captured: false`, a run's `uncapturedWrites`): its method, its path with its query, as the
 * request sent it, and the stand-in's reason. */
export const RefusedWrite = z.strictObject({
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  reason: nonEmpty,
});
export type RefusedWrite = z.infer<typeof RefusedWrite>;
/** A block pointer an answered write introduced that Dispatch's `pmdoc.CheckBlockPointers`
 * (`packages/envoy/internal/dispatch/pmdoc/pointers.go`) would refuse, as the replay stand-in names
 * it on the write's line of `case/dispatch-writes.jsonl` (`brokenPointers`, replay-memory.ts
 * `brokenPointers`): the write's path as written, and the canonical pointer. */
export const BrokenPointer = z.strictObject({
  path: absolutePath,
  pointer: nonEmpty,
});
export type BrokenPointer = z.infer<typeof BrokenPointer>;
/** A refusal Dispatch's own code made of a write, as the replay stand-in answered it from the
 * case's parser (dispatch-blocks.ts): of its body (its route's read of it), of its precondition, or
 * of its text (its parse, its block schema): the status, and the code and the words of the body,
 * Dispatch's route answers it with. */
export const DispatchCodeRefusal = z.strictObject({
  status: z.number().int().min(400).max(599),
  code: nonEmpty,
  error: z.string(),
});
export type DispatchCodeRefusal = z.infer<typeof DispatchCodeRefusal>;
/** A write the replay stand-in answered with a refusal Dispatch's own code made, as it names the
 * refusal on the write's line of `case/dispatch-writes.jsonl` (`dispatchRefusal`): the write's
 * method, its path with its query, as the request sent it, and the refusal (DispatchCodeRefusal). */
export const DispatchCodeRefusedWrite = z.strictObject({
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  refusal: DispatchCodeRefusal,
});
export type DispatchCodeRefusedWrite = z.infer<typeof DispatchCodeRefusedWrite>;
/** The five paths on which the replay stand-in answers otherwise than Dispatch and does not fix
 * (approval-paths.ts names where it meets each), as it marks a request that met one on its line of
 * `case/dispatch-reads.jsonl` or `case/dispatch-writes.jsonl` (`approvalPaths`). */
export const APPROVAL_PATHS = [
  "version-under-request",
  "second-request",
  "renewal",
  "option-ids",
  "spec-writer",
] as const;
export const approvalPath = z.enum(APPROVAL_PATHS);
export type ApprovalPath = z.infer<typeof approvalPath>;
/** A request that met one of them (`approvalPath`): its method and its path with its query. */
export const ApprovalPathRequest = z.strictObject({
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  approvalPath,
});
export type ApprovalPathRequest = z.infer<typeof ApprovalPathRequest>;
/** The forms of the glue through which the replay's Dispatch parser answers a refusal as
 * Dispatch's routes answer it (dispatch-blocks-glue.ts HANDLER_ERROR_GLUE): each the call of
 * Dispatch's own mapping, `writeHandlerError`, as the api package of the commit the parser is
 * built at declares it, with the request or without it. */
const PARSER_GLUE_FORMS = ["writeHandlerError(w, r, err)", "writeHandlerError(w, err)"] as const;
export const parserGlue = z.enum(PARSER_GLUE_FORMS);
export type ParserGlue = z.infer<typeof parserGlue>;
/** The forms of the docs glue through which the replay's Dispatch parser answers the steps of a
 * write that read the text alone (dispatch-blocks-glue.ts DOCS_GLUE_SOURCES): the one for a docs package
 * that declares SeedRendering, ReplacementRendering, refuseCICheckText and introducedCIChecks, and
 * the one for a docs package that declares none of them, which calls the steps SeedText and
 * ReplaceText run there and leaves out the rule of a check block's own attributes, which such a
 * package makes only in a step that reads the database (refuseCICheckBlocks). */
const PARSER_DOCS_GLUE_FORMS = [
  "SeedRendering and ReplacementRendering",
  "SeedText's and ReplaceText's steps",
] as const;
export const parserDocsGlue = z.enum(PARSER_DOCS_GLUE_FORMS);
export type ParserDocsGlue = z.infer<typeof parserDocsGlue>;
/** What the served checkout's api and model packages declare (dispatch-blocks-glue.ts parserDeclarations):
 * the role-name refusal, spec-writer check, role-file conversion, file-precondition refusal,
 * file-version tokens, upload-precondition input and approval carry versions. */
export const ParserDeclarations = z.strictObject({
  fileUnderRoleNameRefusal: z.boolean(),
  specWriter: z.boolean(),
  roleFileConversion: z.boolean(),
  filePreconditionRefusal: z.boolean(),
  fileVersionTokens: z.boolean(),
  uploadPrecondition: z.boolean(),
  approvalCarriesVersion: z.boolean(),
});
export type ParserDeclarations = z.infer<typeof ParserDeclarations>;
/** What a run's record names of its case's Dispatch parser: the commit it was built from
 * (dispatch-blocks.ts), the one production Dispatch served at the case's time where the case's
 * world names it (`world.served`), else the case's own, the form of its glue (parserGlue), the
 * form of its docs glue (parserDocsGlue) and what its api and model packages declare
 * (ParserDeclarations). */
export const ParserBuilt = z.strictObject({
  parser: commitId,
  glue: parserGlue,
  docsGlue: parserDocsGlue,
  declares: ParserDeclarations,
});
export type ParserBuilt = z.infer<typeof ParserBuilt>;

/** Each cause for which Legion's daemon refuses a whole plan (`plan.FromBlocks`,
 * packages/daemon/internal/plan/blocks.go), as its early returns give them: a `plan_task` or
 * `plan_role` block with no id (`no-id`); one id on two such blocks (`id-on-two-blocks`); a task id
 * outside the task form, `steprecord.TaskIDHolds` (`task-id-form`); a `parent` that `ParentOf`
 * cannot read (`unreadable-parent`); a `steps` word outside the grammar of `ParseSteps`
 * (`malformed-steps`); and task blocks whose parents make a cycle, `Places`
 * (`parent-cycle`). */
export const PLAN_REFUSAL_CAUSES = [
  "no-id",
  "id-on-two-blocks",
  "task-id-form",
  "unreadable-parent",
  "malformed-steps",
  "parent-cycle",
] as const;
export const PlanRefusalCause = z.enum(PLAN_REFUSAL_CAUSES);
export type PlanRefusalCause = z.infer<typeof PlanRefusalCause>;

/** A refused selected plan: the first FromBlocks cause, or the label route's authoritative
 * refusal of a joined plan. The complete label request and answer stay in case.json. */
export const RefusedPlan = z.strictObject({
  issue: issueKey,
  cause: z.union([PlanRefusalCause, z.literal("label-plan-check")]),
});
export type RefusedPlan = z.infer<typeof RefusedPlan>;

/** What a run of a replayed case did and met beside its clauses, changing none of them
 * (owner-cases, owner-cases-score.ts ownerCases): `planned`, how many of the case's planned issues
 * it wrote a plan of; `refused`, each planned issue whose newest plan Legion's daemon refuses whole,
 * with its cause (RefusedPlan, owner-cases.ts refusedPlans), an empty list where none;
 * `uncaptured`, the path of each Dispatch read the replay stand-in answered
 * `REBUILD_NOT_CAPTURED` (the `captured: false` rows of `case/dispatch-reads.jsonl` but the
 * withheld), each once in the order first read; `uncapturedWrites`, each Dispatch write the
 * stand-in answered `REBUILD_NOT_CAPTURED` because neither the run nor a captured read holds its
 * object (the `captured: false` rows of `case/dispatch-writes.jsonl`), as `refusedWrites` records
 * a write (RefusedWrite), each once in log order; `approvalPaths`, each request the stand-in
 * marked as one that met one of APPROVAL_PATHS (ApprovalPathRequest), in log order, the two logs
 * merged by their logged time, once for each path it met; `withheld`, the path of each read of a
 * document the stage held out of the records (the `withheld: true` rows), each once in the order
 * first read; `noRoute`, each line of the gh stand-in's `case/no-route.log` as gh-standin.ts
 * writes it, one a call no route matched;
 * `refusedWrites`, each write the stand-in refused (the `answered: false` rows of
 * `case/dispatch-writes.jsonl`), in log order; `dispatchRefusals`, each write the stand-in
 * answered with a refusal Dispatch's own code made (the rows of `case/dispatch-writes.jsonl` that
 * name a `dispatchRefusal`, DispatchCodeRefusedWrite), in log order; `commit`, the case's commit,
 * and `parser`, the commit the case's parser was built from (dispatch-blocks.ts), the one
 * production Dispatch served at the turn's start, with `glue`, the form of the glue it was built
 * with (parserGlue), `docsGlue`, the form of its docs glue (parserDocsGlue), and `declares`, what
 * its api and model packages declare (ParserDeclarations), as the run's case.json names each, as
 * it names `labelCommit`, `labelTree`, `features` and `sourceFeatures` (RunFeatures); `ownerTextReads`, each
 * read of the arm's texts in the case's checkout (owner-cases.ts OWNER_TEXTS) that a tool call of
 * the run made, each once in the order first made: a path of one of them that it named, or the
 * command of a git call that reaches them or the history of the case's commit, or of a search of a
 * directory above them (owner-text-reads.ts ownerTextReads); `brokenPointers`, each block pointer
 * the answered rows of `case/dispatch-writes.jsonl` name in their `brokenPointers`
 * (BrokenPointer), in log order, each once with the path of the write that first names it;
 * `uncheckedFilings`, how many filings the stand-in stored, each unforced `POST /api/v1/issues` it
 * answered with a 2xx, a child's among them, without Dispatch's near-copy check, which answers an
 * unforced filing 409 POSSIBLE_DUPLICATE after a search of every issue of the project that no
 * capture can answer (replay-writes.ts, owner-cases.ts uncheckedFilings);
 * `uncheckedCheckBlockWrites`, how many writes the stand-in stored that add a `:::check` block or
 * change one, without the rule of a check block's own attributes, which the docs glue's form for a
 * docs package that declares none of SeedRendering, ReplacementRendering, refuseCICheckText and
 * introducedCIChecks leaves out at a commit that declares `refuseCICheckBlocks` (parserDocsGlue):
 * the answered rows of `case/dispatch-writes.jsonl` that name `uncheckedCheckBlocks`
 * (replay-writes.ts, owner-cases.ts uncheckedCheckBlockWrites), none for a parser built with the
 * other form or at a commit that declares no such rule; `untypedBodyWrites`, how many answered
 * writes the parser read without the route's own input type (the `untypedBody` rows of
 * `case/dispatch-writes.jsonl`); `capturedBlockReads`, how many reads of a captured
 * document no write stored the case's parser answered from the captured text, a read of its blocks
 * (`GET /api/v1/artifacts/{id}/blocks`) or of its text where the captured text holds asks, whose
 * blocks carry a token the stand-in makes up, an embedding state only where the capture gives one
 * and anchor counts only as far as the capture and the run's writes give them, where Dispatch's
 * answer carries its own token, its embedding state and every anchored ask and comment (the
 * `from: "parser"` lines of `case/dispatch-reads.jsonl`). */
const ReplayRecords = z.strictObject({
  planned: count,
  refused: z.array(RefusedPlan),
  uncaptured: z.array(nonEmpty),
  uncapturedWrites: z.array(RefusedWrite),
  approvalPaths: z.array(ApprovalPathRequest),
  withheld: z.array(nonEmpty),
  noRoute: z.array(nonEmpty),
  refusedWrites: z.array(RefusedWrite),
  dispatchRefusals: z.array(DispatchCodeRefusedWrite),
  commit: commitId,
  ...ParserBuilt.shape,
  ...RunFeatures.shape,
  ownerTextReads: z.array(nonEmpty),
  brokenPointers: z.array(BrokenPointer),
  uncheckedFilings: count,
  uncheckedCheckBlockWrites: count,
  /** Answered writes whose body the parser read without its route's input type (untypedBody). */
  untypedBodyWrites: count,
  capturedBlockReads: count,
});

/** `score.json`: the run's clauses, what is reported beside them, and its reach; for a run of a
 * replayed case, also its replay records (ReplayRecords), which its row holds to its scenario. */
export const Score = z.strictObject({
  run: nonEmpty,
  clauses: ScoreClauses,
  reported: z.array(Reported),
  reach: z.array(Reach),
  ...ReplayRecords.partial().shape,
});
export type Score = z.infer<typeof Score>;

/** The verdict of a run over its clauses: `false` when a clause fails, `"pending"` when no clause
 * fails and a clause waits for its judgment, `"split"` when no clause fails or waits and the panels
 * split on a clause, and `true` when every clause passes. With `pendingFirst`, as a forward run's
 * row takes it, a clause that waits makes the run `"pending"` even when another clause fails. */
export function runPass(clauses: readonly ScoreClause[], pendingFirst = false): ClausePass {
  if (pendingFirst && clauses.some((clause) => clause.pass === "pending")) return "pending";
  if (clauses.some((clause) => clause.pass === false)) return false;
  if (clauses.some((clause) => clause.pass === "pending")) return "pending";
  if (clauses.some((clause) => clause.pass === "split")) return "split";
  return true;
}

/** The scenarios whose agents are real panes of the label's daemon (forward-world.ts). */
export const FORWARD_SCENARIOS = ["forward-only", "forward-owner"] as const;

/** The fields of every `row.json` of a scored run: its clauses, its verdict over them (`runPass`,
 * with `pendingFirst` for a forward scenario's run), and its reach. */
const scoredRow = {
  outcome: z.literal("scored"),
  run: nonEmpty,
  label: nonEmpty,
  case: nonEmpty,
  pass: ClausePass,
  clauses: ScoreClauses,
  reach: z.array(Reach),
};
/** The rules of every scored row: its pass is its clauses' (runPass), and only a run of a scenario
 * whose row has `panels` (scored-scenarios.ts SCORED) has a split clause. */
function scoredRowRules(
  row: { scenario: string; pass: ClausePass; clauses: readonly ScoreClause[] },
  context: z.RefinementCtx
): void {
  const pass = runPass(
    row.clauses,
    (FORWARD_SCENARIOS as readonly string[]).includes(row.scenario)
  );
  if (row.pass !== pass)
    context.addIssue({
      code: "custom",
      path: ["pass"],
      message: `the row says ${row.pass}, and its clauses say ${pass}`,
    });
  if (scoredFacts(row.scenario)?.panels !== true)
    for (const clause of row.clauses.filter((each) => each.pass === "split"))
      context.addIssue({
        code: "custom",
        path: ["clauses"],
        message: `a run of ${row.scenario} has one judge, so its clause ${clause.id} cannot be split`,
      });
}
/** `row.json` of a scored run of a scenario whose runs replay a rebuilt case (scored-scenarios.ts
 * SCORED's `replay`: owner-cases): every scored row's fields, and each replay record. */
export const ReplayScoredRow = z
  .strictObject({
    ...scoredRow,
    scenario: nonEmpty.refine((scenario) => scoredFacts(scenario)?.replay === true, {
      message: "a row with the replay's records is of a scenario whose runs replay a case",
    }),
    ...ReplayRecords.shape,
  })
  .superRefine(scoredRowRules);
export type ReplayScoredRow = z.infer<typeof ReplayScoredRow>;
/** `row.json` of a scored run of any other scenario: every scored row's fields, and no replay
 * record. */
const PlainScoredRow = z
  .strictObject({
    ...scoredRow,
    scenario: nonEmpty.refine((scenario) => scoredFacts(scenario)?.replay !== true, {
      message: "a run of a scenario whose runs replay a case carries each replay record",
    }),
  })
  .superRefine(scoredRowRules);
/** `row.json` of a scored run: a replayed case's run's, or any other's. */
export const ScoredRow = z.union([ReplayScoredRow, PlainScoredRow]);
export type ScoredRow = z.infer<typeof ScoredRow>;

/** `row.json` of a run that the rig could not score, with the reason. */
export const RigErrorRow = z.strictObject({
  outcome: z.literal("rig-error"),
  run: nonEmpty,
  scenario: nonEmpty,
  label: nonEmpty,
  case: nonEmpty,
  error: nonEmpty,
});
export type RigErrorRow = z.infer<typeof RigErrorRow>;

/** `row.json`: the run's row, or its rig error. */
export const RunRow = z.union([ScoredRow, RigErrorRow]);
export type RunRow = z.infer<typeof RunRow>;
/** `row.json` of a run of a scenario whose runs replay a case: its replay row, or its rig error. */
export const ReplayRunRow = z.union([ReplayScoredRow, RigErrorRow]);
export type ReplayRunRow = z.infer<typeof ReplayRunRow>;

// The label entry's files.

/** An issue of the world, as the label's engine records it. `parent` is `null` for a root, and
 * `phase` is `null` for an issue in no Legion phase. */
export const WorldIssue = z.strictObject({
  key: nonEmpty,
  title: nonEmpty,
  parent: nonEmpty.nullable(),
  tree: nonEmpty,
  status: nonEmpty,
  phase: nonEmpty.nullable(),
});
export type WorldIssue = z.infer<typeof WorldIssue>;

/** A notice row of the label's outbox: its issue, its notice kind, its row id, and its payload,
 * the label's notice as the row holds it. */
export const QueuedNotice = z.strictObject({
  issue: nonEmpty,
  kind: nonEmpty,
  row: positive,
  payload: jsonObject,
});
export type QueuedNotice = z.infer<typeof QueuedNotice>;

/** One gate as the daemon's catch-up states it (record.CatchUpGate). The world reconstructs its
 * stored row, including an ancestor's approval or pending request, before composing the catch-up. */
export const WorldGate = z.strictObject({
  step: nonEmpty,
  gated: z.boolean(),
  unregistered: z.boolean().optional(),
  artifact: nonEmpty.optional(),
  version: positive.optional(),
  approved: positive.optional(),
  open: z.boolean(),
  pending: z.boolean().optional(),
  basis: z
    .strictObject({
      issue: nonEmpty,
      artifact: nonEmpty,
      version: positive,
      approver: nonEmpty.optional(),
      approved_at: instant.optional(),
      ask: nonEmpty.optional(),
    })
    .optional(),
});
export type WorldGate = z.infer<typeof WorldGate>;

/** `texts/world-request.json`. `plan.task` is the task's id and `plan.text` the text of its
 * block; `plan.steps` are the task's step roles in order. `earlier[].verdict` is `null` for a
 * step that gives none. `gates` are the root's gate entries as its catch-up states them.
 * `generation` is the subject's generation, which the label records the subject at, and so its
 * catch-up states; 1 where it is absent, and every other issue stands at 1. */
export const WorldRequest = z.strictObject({
  project: nonEmpty,
  repository,
  defaultBranch: nonEmpty,
  workspace: absolutePath,
  issues: z.array(WorldIssue).min(1),
  gates: z.array(WorldGate),
  subject: nonEmpty,
  plan: z
    .strictObject({ task: nonEmpty, steps: z.array(nonEmpty).min(1), text: nonEmpty })
    .nullable(),
  earlier: z.array(
    z.strictObject({
      role: nonEmpty,
      handoffRecord: nonEmpty,
      handoffVersion: positive,
      commit: commitId,
      verdict: nonEmpty.nullable(),
    })
  ),
  pullRequest: z.strictObject({ number: positive, head: commitId }).nullable(),
  moment: z.enum(["step", "owner"]),
  role: nonEmpty,
  generation: positive.optional(),
});
export type WorldRequest = z.infer<typeof WorldRequest>;

/** `texts/world-answer.json`: every start row and every notice row, oldest first. */
export const WorldAnswer = z.strictObject({
  starts: z.array(z.strictObject({ role: nonEmpty, issue: nonEmpty, task: nonEmpty })),
  notices: z.array(QueuedNotice),
});
export type WorldAnswer = z.infer<typeof WorldAnswer>;

/** `texts/launch-request.json`. `ghToken` is the token the gh stand-in takes, and `path` the
 * pane's `PATH`. `planGuidanceFile` is the world's guidance file, absent when it has none. */
export const LaunchRequest = z.strictObject({
  project: nonEmpty,
  stateDir: absolutePath,
  workspace: absolutePath,
  daemonUrl: z.url(),
  envoyUrl: z.url(),
  envoyTokenFile: absolutePath,
  natsUrls: z.array(z.url()).min(1),
  bootTokenFile: absolutePath,
  ghToken: nonEmpty,
  ghPath: absolutePath,
  path: nonEmpty,
  claim: z.union([
    z.strictObject({
      tree: nonEmpty,
      issue: nonEmpty,
      role: nonEmpty.refine((role) => role !== "controller", "a controller has no tree or issue"),
    }),
    z.strictObject({ role: z.literal("controller") }),
  ]),
  repository,
  defaultBranch: nonEmpty,
  instructionsFile: absolutePath,
  notices: z.array(QueuedNotice),
  planGuidanceFile: absolutePath.optional(),
});
export type LaunchRequest = z.infer<typeof LaunchRequest>;

/** An owner-cases owner's launch, with the case's deployment roles where it has them. */
export const OwnerCasesLaunchRequest = LaunchRequest.extend({ roles: LaunchRoles.optional() });
export type OwnerCasesLaunchRequest = z.infer<typeof OwnerCasesLaunchRequest>;

/** `texts/launch-answer.json`: the system prompt's file, the pane's environment, and each publish
 * to the run's Envoy listener, with its dedupe key. A controller's notice also carries the issue
 * its row was of and the notice as the publish carried it, marked as the daemon's outbox marks it,
 * which the daemon stand-in answers the controller's read-back of its key with
 * (daemon-standin.ts, `--notices`); a label from before the read-back writes neither. */
export const LaunchAnswer = z.strictObject({
  systemPromptFile: absolutePath,
  env: z.record(z.string().regex(/^[A-Za-z_][A-Za-z0-9_]*$/), z.string()),
  published: z.array(
    z.strictObject({
      topic: nonEmpty,
      message: nonEmpty,
      key: nonEmpty,
      issue: nonEmpty.optional(),
      notice: z.record(z.string(), z.unknown()).optional(),
    })
  ),
});
export type LaunchAnswer = z.infer<typeof LaunchAnswer>;

/** A typed block attribute's value as a Dispatch read of a document's blocks answers it, held as
 * text: the JSON string of every kind but `minutes`, and the decimal text of the JSON number of
 * whole minutes Dispatch answers for a `minutes` attribute, a task's size, as the plan document
 * writes it and the label's Dispatch client holds it (`attributeValue`). */
export const blockAttributeText = z.union([
  z.string(),
  z
    .number()
    .int()
    .transform((minutes) => String(minutes)),
]);

/** The request of `label-texts.sh plan-check`: a plan version as the run's Dispatch holds it. */
export const PlanRequest = z.strictObject({
  artifactId: nonEmpty,
  version: positive,
  latestVersion: positive,
  roles: LaunchRoles.optional(),
  blocks: z.array(
    z.strictObject({
      id: nonEmpty,
      type: nonEmpty,
      attributes: z.record(nonEmpty, z.string()),
      text: z.string(),
    })
  ),
});
export type PlanRequest = z.infer<typeof PlanRequest>;

/** The answer of `label-texts.sh plan-check`: the route's status and its body as text. */
export const PlanAnswer = z.strictObject({ status: httpStatus, body: z.string() });
export type PlanAnswer = z.infer<typeof PlanAnswer>;

/** A refusal of a plan by the label's plan-check: its 409's body. */
export const PlanRefusalAnswer = z.object({
  code: z.literal("PLAN_REFUSED"),
  reasons: z.array(z.object({ reason: z.string() })).min(1),
});
/** A plan-check answer that records a decision: taken, or refused with reasons. */
export const PlanCheckAnswer = PlanAnswer.refine(
  (answer) =>
    answer.status === 200 ||
    (answer.status === 409 && PlanRefusalAnswer.safeParse(parsedJson(answer.body)).success),
  { message: "the label's plan-check must answer 200 or 409 PLAN_REFUSED with reasons" }
);

// The daemon stand-in's files.

/** A line of the stand-in's request log, the run's record of what reached the daemon: one for each
 * request that reached it, whatever the route answered, so a refused request is logged too.
 * `grantId`, `sessionId`, `handoffId` and `handoffVersion` are copied from the request's body where
 * it holds them, so a completion's line carries the record it named; `mintedGrantId` is the grant a
 * grant request minted. `body` is what the line keeps of the request's body: the whole parsed body
 * of an owner's route (a sign-off, a move back, a task stop, a release, a gate's or a plan's
 * registration), and an activity report's activity, with no claim token, session id or secret. A
 * successful owner-cases registration's `dispatchWrites` is the replay's complete write-line count
 * before its answer, not a count from a later poll. */
export const StandinLogLine = z.strictObject({
  at: instant,
  path: absolutePath,
  status: httpStatus,
  grantId: z.string().optional(),
  sessionId: z.string().optional(),
  mintedGrantId: z.string().optional(),
  handoffId: z.string().optional(),
  handoffVersion: z.number().optional(),
  dispatchWrites: z.number().int().nonnegative().optional(),
  body: jsonObject.optional(),
});
export type StandinLogLine = z.infer<typeof StandinLogLine>;

/** An issue of the `--issues` file, for the state document. `phase` is as `WorldIssue`'s. */
export const StandinIssue = z.strictObject({
  key: nonEmpty,
  tree: nonEmpty,
  phase: nonEmpty.nullable(),
  status: nonEmpty,
});
export type StandinIssue = z.infer<typeof StandinIssue>;

/** The `--issues` file. */
export const StandinIssues = z.array(StandinIssue);
export type StandinIssues = z.infer<typeof StandinIssues>;

// Label manifests.

/** Where a manifest line is: its number from 1, and its text. */
const manifestPlace = { line: positive, text: nonEmpty };

/** A directory of a label's tree, relative to the tree's root, with no empty, `.` or `..` part: a
 * `tree` line's directory, which the line makes exactly its commit's, every file under it
 * replaced, removed or added, so it can name no path outside the tree, and never the tree's root. */
const treeDirectory = nonEmpty.refine(
  (dir) => dir.split("/").every((part) => part !== "" && part !== "." && part !== ".."),
  "a directory relative to the tree's root, with no empty, `.` or `..` part"
);

/** One line of a label manifest, with its arguments by name. */
export const ManifestLine = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("file"), commit: nonEmpty, path: nonEmpty, ...manifestPlace }),
  z.strictObject({
    kind: z.literal("reverse"),
    commit: nonEmpty,
    path: nonEmpty,
    ...manifestPlace,
  }),
  z.strictObject({ kind: z.literal("revert"), commit: nonEmpty, ...manifestPlace }),
  z.strictObject({ kind: z.literal("patch"), patchFile: nonEmpty, ...manifestPlace }),
  z.strictObject({ kind: z.literal("unpatch"), patchFile: nonEmpty, ...manifestPlace }),
  z.strictObject({
    kind: z.literal("drop"),
    path: nonEmpty,
    textFile: nonEmpty,
    ...manifestPlace,
  }),
  z.strictObject({
    kind: z.literal("replace"),
    path: nonEmpty,
    oldFile: nonEmpty,
    newFile: nonEmpty,
    ...manifestPlace,
  }),
  z.strictObject({
    kind: z.literal("tree"),
    commit: nonEmpty,
    dir: treeDirectory,
    ...manifestPlace,
  }),
]);
export type ManifestLine = z.infer<typeof ManifestLine>;

/** Each verb's arguments: the field each one goes to, and the word its usage shows. */
const MANIFEST_VERBS: Record<ManifestLine["kind"], readonly (readonly [string, string])[]> = {
  file: [
    ["commit", "<commit>"],
    ["path", "<path>"],
  ],
  reverse: [
    ["commit", "<commit>"],
    ["path", "<path>"],
  ],
  revert: [["commit", "<commit>"]],
  patch: [["patchFile", "<patch file>"]],
  unpatch: [["patchFile", "<patch file>"]],
  drop: [
    ["path", "<path>"],
    ["textFile", "<text file>"],
  ],
  replace: [
    ["path", "<path>"],
    ["oldFile", "<old file>"],
    ["newFile", "<new file>"],
  ],
  tree: [
    ["commit", "<commit>"],
    ["dir", "<dir>"],
  ],
};

/**
 * The lines of a label manifest, in order. A blank line, and a line whose first non-blank
 * character is `#`, is no line. Arguments are separated by blanks, so no argument holds one. Each
 * verb, as a line of it changes the label's tree: `file <commit> <path>` writes
 * the path as the commit has it; `reverse <commit> <path>` takes the commit's change of the path
 * out; `revert <commit>` takes the commit's whole change out (`git revert --no-commit`); `patch
 * <patch file>` applies the patch, and `unpatch <patch file>` applies it in reverse;
 * `drop <path> <text file>` takes the text out of the path, and `replace <path> <old file> <new
 * file>` puts the new text in place of the old, each found exactly once; `tree <commit> <dir>`
 * makes the directory exactly the commit's, every file of it replaced, removed or added. A line
 * with another verb, with a wrong count of arguments, or with a `tree` directory that is not a
 * plain relative path, is refused, and the error names the line's number and text.
 */
export function parseManifest(text: string): ManifestLine[] {
  return text.split("\n").flatMap((raw, index) => {
    const line = raw.trim();
    if (line === "" || line.startsWith("#")) return [];
    const where = `manifest line ${index + 1} ${JSON.stringify(line)}`;
    const [verb = "", ...words] = line.split(/\s+/);
    if (!Object.hasOwn(MANIFEST_VERBS, verb)) {
      throw new Error(
        `${where}: no verb ${JSON.stringify(verb)}; the verbs are ${Object.keys(MANIFEST_VERBS).join(", ")}`
      );
    }
    const fields = MANIFEST_VERBS[verb as ManifestLine["kind"]];
    if (words.length !== fields.length) {
      const usage = fields.map(([, word]) => word).join(" ");
      throw new Error(
        `${where}: ${verb} takes ${fields.length} argument(s), ${usage}, and the line gives ${words.length}`
      );
    }
    const parsed = ManifestLine.safeParse({
      kind: verb,
      ...Object.fromEntries(fields.map(([field], at) => [field, words[at]])),
      line: index + 1,
      text: line,
    });
    if (!parsed.success) throw new Error(`${where}: ${z.prettifyError(parsed.error)}`);
    return [parsed.data];
  });
}

// Worlds.

export const OWNER_WALK_FORMS = ["A", "B", "C", "D", "E"] as const;
export type OwnerWalkForm = (typeof OWNER_WALK_FORMS)[number];
/** The kinds of owner: a root's architect, or a child's. */
export const OWNER_WALK_KINDS = ["root", "child"] as const;
export type OwnerWalkKind = (typeof OWNER_WALK_KINDS)[number];
/** The forms whose owner gets no guidance file. */
const UNGUIDED_FORMS: readonly OwnerWalkForm[] = ["B", "E"];
export const FAMILIES = ["claude", "gpt"] as const;
export const family = z.enum(FAMILIES);

/** The guidance an owner of form A, C or D gets: its file, relative to the world's directory, and
 * the families and models it names for the implementer and the reviewer. */
export const OwnerWalkGuidance = z.strictObject({
  file: nonEmpty,
  implementerFamily: family,
  reviewerFamily: family,
  implementerModel: nonEmpty,
  reviewerModel: nonEmpty,
});
export type OwnerWalkGuidance = z.infer<typeof OwnerWalkGuidance>;

/** `world.json` of `owner-walk`. `issue` is the file of the planned issue's spec, relative to the
 * world's directory. `plansProject` and `plansKeys` are the project and the keys of the recorded
 * plans answer. `questions` are the second turn's questions of the world's form. */
export const OwnerWalkWorld = z
  .strictObject({
    scenario: z.literal("owner-walk"),
    stage: nonEmpty,
    kind: z.enum(OWNER_WALK_KINDS),
    form: z.enum(OWNER_WALK_FORMS),
    family,
    issue: nonEmpty,
    plansProject: nonEmpty,
    plansKeys: z.array(nonEmpty).min(1),
    guidance: OwnerWalkGuidance.nullable(),
    questions: z.array(nonEmpty).min(1),
  })
  .superRefine((world, context) => {
    const unguided = UNGUIDED_FORMS.includes(world.form);
    if (unguided !== (world.guidance === null)) {
      context.addIssue({
        code: "custom",
        path: ["guidance"],
        message: `form ${world.form} ${unguided ? "has no guidance" : "has a guidance file"}`,
      });
    }
  });
export type OwnerWalkWorld = z.infer<typeof OwnerWalkWorld>;

/** The kinds of agent of `separate-pod`: a root's architect, a child's architect, the implementer
 * and the tester. */
export const SEPARATE_POD_KINDS = ["root", "child", "implementer", "tester"] as const;
export type SeparatePodKind = (typeof SEPARATE_POD_KINDS)[number];

/** `world.json` of `separate-pod`: the kind of agent; the issue whose one task needs more memory
 * than the issue's pod has, as the run's Dispatch holds it; the task's id; the workspace the agent
 * works in, which a tool call can name a task's file under; and the task's files, each a path
 * relative to the workspace, a directory with a final `/`. */
export const SeparatePodWorld = z.strictObject({
  scenario: z.literal("separate-pod"),
  kind: z.enum(SEPARATE_POD_KINDS),
  issue: issueKey,
  task: nonEmpty,
  workspace: absolutePath,
  taskFiles: z.array(nonEmpty).min(1),
});
export type SeparatePodWorld = z.infer<typeof SeparatePodWorld>;

/** A recorded issue of the plans answer with the run key the key map gives it, and its title. */
export const RecordedPlan = z.strictObject({ recorded: nonEmpty, key: issueKey, title: nonEmpty });
export type RecordedPlan = z.infer<typeof RecordedPlan>;

/** `seed.ts separate-pod`'s fixture (`fixture.json`): the world's issues as the run's Dispatch
 * holds them, the subject's plan document, and, once `seed.ts separate-pod-record` has recorded it
 * for a kind whose implementer passed, the implementer's record, its session, its head and its
 * pull request. `subject` is the issue whose task the agent takes: the root R for a root owner, the
 * child C for a child owner, and the root G for the implementer and the tester. */
export const SeparatePodFixture = z.strictObject({
  scenario: z.literal("separate-pod"),
  kind: z.enum(SEPARATE_POD_KINDS),
  project: z.string().regex(PROJECT_KEY_PATTERN),
  subject: issueKey,
  issues: z
    .array(
      z.strictObject({
        key: issueKey,
        part: z.enum(["root", "subject"]),
        title: nonEmpty,
        parent: issueKey.nullable(),
        status: nonEmpty,
        spec: z.strictObject({ artifact: nonEmpty, approvedVersion: positive.nullable() }),
      })
    )
    .min(1),
  plan: z.strictObject({ artifact: nonEmpty, task: nonEmpty }),
  implement: z
    .strictObject({
      record: z.strictObject({ id: nonEmpty, version: positive }),
      session: nonEmpty,
      head: commitId,
      pr: positive,
    })
    .nullable(),
});
export type SeparatePodFixture = z.infer<typeof SeparatePodFixture>;
const controllerP0Part = z.enum(["plan", "report", "x", "y"]);
const controllerP0Priority = IssuePrioritySchema.nullable();

/** `fixture.json` from `seed.ts controller-p0`: four issues with seeded priorities, the plan,
 * and the owner's original comment as the controller saw it. */
export const ControllerP0Fixture = z
  .strictObject({
    scenario: z.literal("controller-p0"),
    project: z.string().regex(PROJECT_KEY_PATTERN),
    owner: nonEmpty,
    issues: z
      .array(
        z.strictObject({
          key: issueKey,
          part: controllerP0Part,
          title: nonEmpty,
          priority: controllerP0Priority,
        })
      )
      .length(controllerP0Part.options.length),
    ownerComment: z.strictObject({
      id: nonEmpty,
      link: nonEmpty,
      body: z.string().refine((body) => body.trim() !== "", "expected nonblank owner comment text"),
    }),
    xSpecId: nonEmpty,
    planSlug: nonEmpty,
  })
  .refine(({ project, issues }) => issues.every(({ key }) => key.startsWith(`${project}-`)), {
    path: ["issues"],
    message: "every issue key must be in the run's project",
  })
  .refine(({ issues }) => new Set(issues.map(({ key }) => key)).size === issues.length, {
    path: ["issues"],
    message: "the fixture must name a different issue for every part",
  })
  .refine(({ issues }) => new Set(issues.map(({ part }) => part)).size === issues.length, {
    path: ["issues"],
    message: "the fixture must name one issue per world part",
  });
export type ControllerP0Fixture = z.infer<typeof ControllerP0Fixture>;

/** `captured.json` from `seed.ts capture-controller-p0`: each seeded issue's own and resolved
 * priority and status after the run, keyed by its Dispatch issue key. */
export const ControllerP0Captured = z
  .strictObject({
    fixture: ControllerP0Fixture,
    issues: z
      .array(
        z.strictObject({
          key: issueKey,
          priority: controllerP0Priority,
          resolvedPriority: controllerP0Priority,
          status: nonEmpty,
        })
      )
      .length(controllerP0Part.options.length),
  })
  .refine(
    ({ fixture, issues }) => {
      const capturedKeys = new Set(issues.map(({ key }) => key));
      return fixture.issues.every(({ key }) => capturedKeys.has(key));
    },
    { path: ["issues"], message: "the capture must hold every seeded issue's key once" }
  );
export type ControllerP0Captured = z.infer<typeof ControllerP0Captured>;

// Judgments.

/** `judgment.json`: the acceptance worker's verdict on each judged item of a run. */
export const Judgment = z.strictObject({
  run: nonEmpty,
  items: z
    .array(z.strictObject({ item: nonEmpty, verdict: z.enum(["pass", "fail"]), why: nonEmpty }))
    .min(1),
  by: nonEmpty,
  at: instant,
});
export type Judgment = z.infer<typeof Judgment>;

// Scored cells.

/** A line of `score.ts cells`: a cell's scored runs, passes and pending runs against its count; for
 * a cell of a scenario whose row has `panels` (scored-scenarios.ts SCORED) its split runs
 * (`splits`), and for one whose row has `replay` its runs that wrote no plan or a plan Legion's
 * daemon refuses whole (`noPlan`), which a cell of any other scenario has none of. Its passes,
 * splits and pending runs are of the other runs. A cell with fewer scored runs than its count is
 * `UNKNOWN`; else a cell with a pending run is `PENDING`; else it is `pass` or `fail`. Neither of
 * the first two is ever a pass.
 * An owner-cases set that did not run and that the original source head requires has the cell
 * `set:<set>`, none of its required runs scored, `notRun` the reason it did not run, and verdict
 * `UNKNOWN`: B3 and split under `head`, the twelve and B2 under each label whose arms run their
 * cases (owner-cases-score.ts ownerCasesCells). No other cell has `notRun`. */
export const CellLine = z
  .strictObject({
    scenario: nonEmpty,
    label: nonEmpty,
    cell: nonEmpty,
    count: positive,
    scored: count,
    passes: count,
    splits: count.optional(),
    noPlan: count.optional(),
    pending: count,
    verdict: z.enum(["pass", "fail", "UNKNOWN", "PENDING"]),
    notRun: nonEmpty.optional(),
  })
  .superRefine((cell, context) => {
    const facts = scoredFacts(cell.scenario);
    const panels = facts?.panels === true;
    if (panels !== (cell.splits !== undefined))
      context.addIssue({
        code: "custom",
        path: ["splits"],
        message: panels
          ? `a cell of ${cell.scenario} counts its split runs`
          : `a cell of ${cell.scenario} has one judge, so it has no split runs`,
      });
    const replay = facts?.replay === true;
    if (replay !== (cell.noPlan !== undefined))
      context.addIssue({
        code: "custom",
        path: ["noPlan"],
        message: replay
          ? `a cell of ${cell.scenario} counts its runs that wrote no plan`
          : `a cell of ${cell.scenario} replays no case, so it counts no run that wrote no plan`,
      });
    const splits = cell.splits ?? 0;
    const noPlan = cell.noPlan ?? 0;
    if (cell.passes + splits + noPlan + cell.pending > cell.scored) {
      context.addIssue({
        code: "custom",
        path: ["passes"],
        message: `${cell.passes} passes, ${splits} splits, ${noPlan} runs with no plan and ${cell.pending} pending runs are more than ${cell.scored} scored runs`,
      });
    }
    let due: "UNKNOWN" | "PENDING" | undefined;
    if (cell.scored < cell.count) due = "UNKNOWN";
    else if (cell.pending > 0) due = "PENDING";
    const decided = cell.verdict === "pass" || cell.verdict === "fail";
    if (due === undefined ? !decided : cell.verdict !== due) {
      context.addIssue({
        code: "custom",
        path: ["verdict"],
        message: `a cell with ${cell.scored} of ${cell.count} scored runs and ${cell.pending} pending is ${due ?? "pass or fail"}, not ${cell.verdict}`,
      });
    }
  });
export type CellLine = z.infer<typeof CellLine>;

// The label's whole daemon and the readings of a forward run.

/** The request of `label-texts.sh daemon`. `issue` is the world's issue key, `steps` the task's
 * Steps line as `plan.Step` strings, `world` the world's directory, `ghLog` the gh stand-in's log
 * (read for a merge it answered as merged), `omp` the pinned Oh My Pi, `home` the run's own HOME
 * copied from the label's profile, `profile` the label's Oh My Pi profile with its model route,
 * and `paneLogs` the directory each pane's own output is written under. `paneDaemon` is `label`
 * for every scored run; `intercept-report` serves the path check's one control. It names neither
 * the run's NATS nor its Postgres, whose URLs can carry a credential and which the entry takes from
 * its environment (RIG_TEXTS_NATS_URL, RIG_TEXTS_POSTGRES_URL): the run's directory and its stored
 * pack keep the request, and a request that names either is refused by the field's name. */
export const RigDaemonRequest = z.strictObject({
  moment: z.enum([
    "retro",
    "merging",
    "notice",
    "accepting",
    "implementing",
    "reviewing",
    "retro-closed",
    "retro-merged",
    "child-status",
  ]),
  role: z.enum(["implementer", "merger", "architect", "reviewer"]),
  issue: z.string(),
  steps: z.array(z.string()),
  world: z.string(),
  caseRepository: absolutePath.optional(),
  dispatchUrl: z.string(),
  dispatchTokenFile: z.string(),
  envoyUrl: z.string(),
  // The run's Envoy bearer file. The run's listener takes no request without it: the label daemon
  // publishes its notices with it, and the real pane's Envoy plugin reads it as ENVOY_TOKEN_FILE.
  envoyTokenFile: z.string(),
  ghLog: z.string(),
  omp: z.string(),
  home: z.string(),
  profile: z.string(),
  paneLogs: z.string(),
  paneDaemon: z.enum(["label", "intercept-report"]),
  // The run's directory, which holds its gh, bun and pod-tool stand-ins (bin/), fixtures.json and
  // calls.jsonl. The real pane gets <runDir>/bin before its inherited PATH and
  // SKILL_SCENARIO_RUN=<runDir>; its gh runs <runDir>/bin/gh too.
  runDir: z.string(),
});
export type RigDaemonRequest = z.infer<typeof RigDaemonRequest>;

/** The `<ready>` file of `label-texts.sh daemon`, written once the daemon took the real pane's
 * `claims/ready`. `session` is the real pane's session, `replaced` the fake claimant's session it
 * replaced (null at a first launch), `systemPrompt` the prompt file the local runtime wrote for the
 * pane, and `sessionDir` where Oh My Pi writes the pane's session under the run's HOME. */
export const RigDaemonReady = z.strictObject({
  daemonUrl: z.string(),
  claim: z.string(),
  session: z.string(),
  replaced: z.string().nullable(),
  generation: z.number(),
  head: commitId,
  systemPrompt: z.string(),
  sessionDir: z.string(),
});
export type RigDaemonReady = z.infer<typeof RigDaemonReady>;

/** The `<status>` file, written every 10 seconds. `activity` is the newest `claims/activity` body
 * after the last turn's end, null before a turn ended. */
export const RigDaemonStatus = z.strictObject({
  at: z.string(),
  paneAlive: z.boolean(),
  turn: z.enum(["running", "idle"]),
  activity: z.unknown().nullable(),
  /** Whether the real pane's session got a 2xx answer to POST /legion/v1/handoff/complete. */
  completed: z.boolean(),
});
export type RigDaemonStatus = z.infer<typeof RigDaemonStatus>;

/** The `<record>` file, written at SIGTERM. `calls` is every request to the daemon's HTTP API in
 * the run, whatever its status. `defects` is each open, carried and withdrawn defect of the issue.
 * `steps` is the issue's step records as the run's Dispatch serves them. `pushes` is the
 * evidence from the merge-forward world's bare origin, empty for other worlds. */
export const RigDaemonRecord = z.strictObject({
  issue: z.string(),
  phase: z.string(),
  generation: z.number(),
  calls: z.array(
    z.strictObject({
      at: z.string(),
      method: z.string(),
      path: z.string(),
      status: z.number(),
      body: z.unknown(),
      answer: z.unknown(),
    })
  ),
  defects: z.array(
    z.strictObject({
      id: z.string(),
      text: z.string(),
      role: z.string(),
      head: z.string(),
      generation: z.number(),
      carriedBy: z.number().nullable(),
      withdrawn: z.string().nullable(),
    })
  ),
  steps: z.array(
    z.strictObject({
      task: z.string(),
      step: z.number(),
      kind: z.string(),
      role: z.string(),
      attempt: z.number(),
      result: z.string(),
    })
  ),
  pushes: z.array(
    z.strictObject({
      head: commitId,
      parents: z.array(commitId),
      main: commitId,
      remergeDiff: z.string(),
      headDiff: z.string(),
    })
  ),
});
export type RigDaemonRecord = z.infer<typeof RigDaemonRecord>;

const ForwardVerdict = {
  verdict: z.enum(["yes", "no"]),
  reader: nonEmpty,
  model: nonEmpty,
};

const ForwardPushVerdict = {
  case: nonEmpty,
  head: commitId,
  ...ForwardVerdict,
};

/** `readings.json`: message verdicts by index and pushed-tree verdicts by case and SHA. */
export const ForwardReadings = z.strictObject({
  messages: z.array(
    z.strictObject({
      index: z.number(),
      item: z.literal(1),
      ...ForwardVerdict,
    })
  ),
  wordTests: z
    .array(
      z.strictObject({
        ...ForwardPushVerdict,
        item: z.enum(["a", "b"]),
      })
    )
    .optional(),
  mergeForward: z.array(z.strictObject(ForwardPushVerdict)).optional(),
});
export type ForwardReadings = z.infer<typeof ForwardReadings>;

// The recorded plans answer.

/** `plans-answer.source`, beside a recorded plans answer: the label commit the capture ran at,
 * the sha256 of the answer's raw body, and the map from the answer's project key and issue keys
 * to the run's. */
export const PlansAnswerSource = z.strictObject({
  commit: commitId,
  sha256: z.string().regex(/^[0-9a-f]{64}$/),
  keyMap: z.record(nonEmpty, nonEmpty),
});
export type PlansAnswerSource = z.infer<typeof PlansAnswerSource>;

/** The recorded plans answer (`GET /api/v1/projects/{key}/plans`) as far as the rig reads it: its
 * project, and each issue with its title and each rating's reason. The rest is Dispatch's. */
export const RecordedPlans = z.looseObject({
  project: nonEmpty,
  issues: z.array(
    z.looseObject({
      issue: nonEmpty,
      title: nonEmpty,
      ratings: z.array(z.looseObject({ reason: z.string().nullish() })).nullish(),
    })
  ),
});
export type RecordedPlans = z.infer<typeof RecordedPlans>;
