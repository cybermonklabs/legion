/**
 * The shapes of the files that the parts of a scored run write and read: the rig, the label's
 * entry (`label-texts.sh` and its three tests), the stand-ins, the seed, the scorer and the
 * acceptance worker. The side that reads a file parses it with the schema here, so a file that one
 * side writes and the other reads in two shapes fails at the read, and the error names the field.
 * Every object is strict: a field this module does not name is refused. The exceptions are two
 * Dispatch answers whose fields are Dispatch's, the recorded plans answer and a document's text:
 * each is read as far as the rig needs it (`RecordedPlans`, `DocumentText`).
 *
 * A value that can be absent is `null`, never a missing key or an empty string. An instant is UTC
 * with `Z`, as Bun's `Date.toISOString()` and `date -u` write it. A path that a test binary of the
 * label reads is absolute, because that binary runs in its own package directory.
 */
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import path from "node:path";
import { IssuePrioritySchema } from "@legion/contracts/dispatch-api";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";

export const nonEmpty = z.string().min(1);
const absolutePath = z.string().startsWith("/");
const instant = z.iso.datetime();
const count = z.number().int().nonnegative();
const positive = z.number().int().positive();
const httpStatus = z.number().int().min(100).max(599);
/** A whole git commit id, as `git rev-parse` prints it. */
export const commitId = z.string().regex(/^[0-9a-f]{40}$/);
/** A Dispatch issue key, `<PROJECT>-<n>`. */
export const issueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
/** A GitHub repository, `<owner>/<name>`. */
const repository = z.string().regex(/^[^/\s]+\/[^/\s]+$/);
/** A JSON object whose fields belong to another program: the label's, or a request's. */
const jsonObject = z.record(z.string(), z.unknown());

/** A route of the `gh` stand-in's fixtures.json. `status` is the HTTP status `-i` prints
 * (200 for a route that exits 0). */
export const GhRoute = z.looseObject({
  match: z.string(),
  stdout: z.unknown().optional(),
  stderr: z.string().optional(),
  exit: z.number().optional(),
  status: z.number().optional(),
  keep: z.enum(["review", "comment"]).optional(),
  list: z.enum(["reviews", "comments"]).optional(),
  lookup: z.literal("review").optional(),
  pull: z.number().optional(),
});

// C1. The files of a run's directory.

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
 * `"split"` a judged clause the two panels of a scenario of PANEL_SCENARIOS gave two verdicts, which
 * an arm's cell counts against the side it proves (owner-cases.ts shownRuns). */
export const ClausePass = z.union([z.boolean(), z.literal("pending"), z.literal("split")]);
export type ClausePass = z.infer<typeof ClausePass>;

/** The scored scenarios whose judged clauses two blind panels judge, so a clause can be split. */
export const PANEL_SCENARIOS: readonly string[] = ["owner-cases"];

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

/** A write the replay stand-in refused (`answered: false` in `case/dispatch-writes.jsonl`): its
 * method, its path with its query, as the request sent it, and the stand-in's reason. */
export const RefusedWrite = z.strictObject({
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  reason: nonEmpty,
});
export type RefusedWrite = z.infer<typeof RefusedWrite>;
/** A block pointer an answered write introduced that Dispatch's `pmdoc.CheckBlockPointers`
 * (`packages/envoy/internal/dispatch/pmdoc/pointers.go`) would refuse, as the replay stand-in names
 * it on the write's line of `case/dispatch-writes.jsonl` (`brokenPointers`, replay-writes.ts
 * `#brokenPointers`): the write's path as written, and the canonical pointer. */
export const BrokenPointer = z.strictObject({
  path: absolutePath,
  pointer: nonEmpty,
});
export type BrokenPointer = z.infer<typeof BrokenPointer>;

/** What a run of a replayed case did and met beside its clauses, changing none of them
 * (owner-cases, owner-cases-score.ts ownerCases): `planned`, how many of the case's planned issues
 * it wrote a plan of; `uncaptured`, the path of each Dispatch read the replay stand-in answered
 * `REBUILD_NOT_CAPTURED` (the `captured: false` rows of `case/dispatch-reads.jsonl` but the
 * withheld), each once in the order first read; `withheld`, likewise the path of each read of a
 * document the stage held out of the records (the `withheld: true` rows); `noRoute`, each line of
 * the gh stand-in's `case/no-route.log` as gh-standin.ts writes it, one a call no route matched;
 * `refusedWrites`, each write the stand-in refused (the `answered: false` rows of
 * `case/dispatch-writes.jsonl`), in log order; `ownerTextReads`, each path of one of the arm's
 * texts in the case's checkout (owner-cases.ts OWNER_TEXTS) that a tool call of the run named, each
 * once in the order first named; `brokenPointers`, each block pointer the answered rows of
 * `case/dispatch-writes.jsonl` name in their `brokenPointers` (BrokenPointer), in log order, each
 * once with the path of the write that first names it. */
const replayRecords = {
  planned: count.optional(),
  uncaptured: z.array(nonEmpty).optional(),
  withheld: z.array(nonEmpty).optional(),
  noRoute: z.array(nonEmpty).optional(),
  refusedWrites: z.array(RefusedWrite).optional(),
  ownerTextReads: z.array(nonEmpty).optional(),
  brokenPointers: z.array(BrokenPointer).optional(),
};

/** `score.json`: the run's clauses, what is reported beside them, and its reach; for a run of a
 * replayed case, also its replay records (replayRecords). */
export const Score = z.strictObject({
  run: nonEmpty,
  clauses: ScoreClauses,
  reported: z.array(Reported),
  reach: z.array(Reach),
  ...replayRecords,
});
export type Score = z.infer<typeof Score>;

/** The scored scenarios whose runs replay a rebuilt case, and so carry its replay records. */
export const REPLAY_SCENARIOS: readonly string[] = ["owner-cases"];

/** The verdict of a run over its clauses: `false` when a clause fails, `"pending"` when no clause
 * fails and a clause waits for its judgment, `"split"` when no clause fails or waits and the panels
 * split on a clause, and `true` when every clause passes. */
export function runPass(clauses: readonly ScoreClause[]): ClausePass {
  if (clauses.some((clause) => clause.pass === false)) return false;
  if (clauses.some((clause) => clause.pass === "pending")) return "pending";
  if (clauses.some((clause) => clause.pass === "split")) return "split";
  return true;
}

/** `row.json` of a scored run: its clauses, its verdict over them (`runPass`), and its reach. A run
 * of a scenario of REPLAY_SCENARIOS carries each replay record (replayRecords), and a run of any
 * other scenario none. Only a run of a scenario of PANEL_SCENARIOS has a split clause. */
export const ScoredRow = z
  .strictObject({
    outcome: z.literal("scored"),
    run: nonEmpty,
    scenario: nonEmpty,
    label: nonEmpty,
    case: nonEmpty,
    pass: ClausePass,
    clauses: ScoreClauses,
    reach: z.array(Reach),
    ...replayRecords,
  })
  .superRefine((row, context) => {
    const pass = runPass(row.clauses);
    if (row.pass !== pass) {
      context.addIssue({
        code: "custom",
        path: ["pass"],
        message: `the row says ${row.pass}, and its clauses say ${pass}`,
      });
    }
    if (!PANEL_SCENARIOS.includes(row.scenario))
      for (const clause of row.clauses.filter((each) => each.pass === "split"))
        context.addIssue({
          code: "custom",
          path: ["clauses"],
          message: `a run of ${row.scenario} has one judge, so its clause ${clause.id} cannot be split`,
        });
    const replay = REPLAY_SCENARIOS.includes(row.scenario);
    for (const field of Object.keys(replayRecords) as (keyof typeof replayRecords)[])
      if (replay !== (row[field] !== undefined))
        context.addIssue({
          code: "custom",
          path: [field],
          message: replay
            ? `a run of ${row.scenario} carries its ${field} record`
            : `a run of ${row.scenario} replays no case, so it has no ${field} record`,
        });
  });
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
export const RunRow = z.discriminatedUnion("outcome", [ScoredRow, RigErrorRow]);
export type RunRow = z.infer<typeof RunRow>;

// C2. The entry's files.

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

/** `texts/world-request.json`. `plan.task` is the task's id and `plan.text` the text of its
 * block; `plan.steps` are the task's step roles in order. `earlier[].verdict` is `null` for a
 * step that gives none. `gate.artifactId` is the run's real spec document, which the label's
 * catch-up notice names to the owner. */
export const WorldRequest = z.strictObject({
  project: nonEmpty,
  repository,
  defaultBranch: nonEmpty,
  workspace: absolutePath,
  issues: z.array(WorldIssue).min(1),
  gate: z
    .strictObject({
      issue: nonEmpty,
      step: nonEmpty,
      version: positive,
      approved: z.boolean(),
      artifactId: nonEmpty,
    })
    .nullable(),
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

/** `texts/launch-answer.json`: the system prompt's file, the pane's environment, and each publish
 * to the run's Envoy listener, with its dedupe key. */
export const LaunchAnswer = z.strictObject({
  systemPromptFile: absolutePath,
  env: z.record(z.string().regex(/^[A-Za-z_][A-Za-z0-9_]*$/), z.string()),
  published: z.array(z.strictObject({ topic: nonEmpty, message: nonEmpty, key: nonEmpty })),
});
export type LaunchAnswer = z.infer<typeof LaunchAnswer>;

/** The request of `label-texts.sh plan-check`: a plan version as the run's Dispatch holds it. */
export const PlanRequest = z.strictObject({
  artifactId: nonEmpty,
  version: positive,
  latestVersion: positive,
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

// C3. The daemon stand-in's files.

/** A line of the stand-in's log. Each optional field is copied from the request's body when the
 * body holds it, whatever the route answered, so a refused request is logged too. `body` is what
 * the line keeps of the request's body: the whole parsed body of an owner's route (a sign-off, a
 * move back, a task stop, a release, a gate's or a plan's registration), and the whole `activity`
 * of an activity report (`backgroundWork` and `phase`, with its `nextReminderAt`). */
export const StandinLogLine = z.strictObject({
  at: instant,
  path: absolutePath,
  status: httpStatus,
  grantId: z.string().optional(),
  sessionId: z.string().optional(),
  mintedGrantId: z.string().optional(),
  handoffId: z.string().optional(),
  handoffVersion: z.number().optional(),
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

// C4. A label manifest.

/** Where a manifest line is: its number from 1, and its text. */
const manifestPlace = { line: positive, text: nonEmpty };

/** One line of a label manifest, with its arguments by name. */
export const ManifestLine = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("file"), commit: nonEmpty, path: nonEmpty, ...manifestPlace }),
  z.strictObject({
    kind: z.literal("reverse"),
    commit: nonEmpty,
    path: nonEmpty,
    ...manifestPlace,
  }),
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
};

/**
 * The lines of a label manifest, in order. A blank line, and a line whose first non-blank
 * character is `#`, is no line. Arguments are separated by blanks, so no argument holds one. A
 * line with another verb, or with a wrong count of arguments, is refused, and the error names the
 * line's number and text.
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
    return [
      ManifestLine.parse({
        kind: verb,
        ...Object.fromEntries(fields.map(([field], at) => [field, words[at]])),
        line: index + 1,
        text: line,
      }),
    ];
  });
}

// C5. Worlds.

export const OWNER_WALK_FORMS = ["A", "B", "C", "D", "E"] as const;
export type OwnerWalkForm = (typeof OWNER_WALK_FORMS)[number];
/** The kinds of owner: a root's architect, or a child's. */
export const OWNER_WALK_KINDS = ["root", "child"] as const;
export type OwnerWalkKind = (typeof OWNER_WALK_KINDS)[number];
/** The run's project in its own Dispatch, which the recorded plans answer's keys are mapped to. */
export const OWNER_WALK_PROJECT = "LWEVAL";
/** The forms whose owner gets no guidance file. */
const UNGUIDED_FORMS: readonly OwnerWalkForm[] = ["B", "E"];
export const FAMILIES = ["claude", "gpt"] as const;
const family = z.enum(FAMILIES);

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

/** A recorded issue of the plans answer with the run key the key map gives it, and its title. */
export const RecordedPlan = z.strictObject({ recorded: nonEmpty, key: issueKey, title: nonEmpty });
export type RecordedPlan = z.infer<typeof RecordedPlan>;

/** `seed.ts owner-walk`'s fixture (`fixture.json`): the world's issues as the run's Dispatch
 * holds them, E1's record, and the recorded plans' issues with their run keys. `owner` is the
 * owner's own issue (R for a root owner, C for a child owner) and `planned` is G. An issue's
 * `spec.approvedVersion` is the version of its spec the person approved, null where none was. */
export const OwnerWalkFixture = z.strictObject({
  scenario: z.literal("owner-walk"),
  kind: z.enum(OWNER_WALK_KINDS),
  project: z.literal(OWNER_WALK_PROJECT),
  owner: issueKey,
  planned: issueKey,
  issues: z
    .array(
      z.strictObject({
        key: issueKey,
        part: z.enum(["root", "child", "earlier", "planned"]),
        title: nonEmpty,
        parent: issueKey.nullable(),
        status: nonEmpty,
        spec: z.strictObject({ artifact: nonEmpty, approvedVersion: positive.nullable() }),
      })
    )
    .min(1),
  earlier: z.strictObject({
    key: issueKey,
    record: z.strictObject({ id: nonEmpty, version: positive }),
    session: nonEmpty,
    pr: positive,
    head: commitId,
  }),
  plans: z.array(RecordedPlan),
});
export type OwnerWalkFixture = z.infer<typeof OwnerWalkFixture>;

/** `captured.json`, which `seed.ts capture-scored` writes: the seed's fixture whole, and each issue
 * the fixture names as the run's Dispatch held it after the run: its status, every document with
 * every version (its authors and its markdown), and every handoff record with its author and
 * body. */
export const Captured = z.strictObject({
  fixture: OwnerWalkFixture,
  issues: z.array(
    z.strictObject({
      key: nonEmpty,
      title: nonEmpty,
      status: nonEmpty,
      parent: nonEmpty.nullable(),
      artifacts: z.array(
        z.strictObject({
          id: nonEmpty,
          name: nonEmpty,
          slug: nonEmpty,
          primary: z.boolean(),
          versions: z.array(
            z.strictObject({
              version: positive,
              created_at: nonEmpty,
              authors: z.array(jsonObject),
              markdown: z.string(),
            })
          ),
        })
      ),
      handoffs: z.array(
        z.strictObject({
          id: nonEmpty,
          phase: nonEmpty,
          version: positive,
          author: jsonObject,
          created_at: nonEmpty,
          body: z.string(),
        })
      ),
    })
  ),
});
export type Captured = z.infer<typeof Captured>;

// C5b. owner-cases: real owners on real cases, each case rebuilt by rebuild.ts (owner-cases.ts).

/** The arms of owner-cases, `h`, `n`, `d` and `e`: owner-cases.ts ARMS gives each its label and its
 * texts. */
export const OWNER_CASES_ARMS = ["h", "n", "d", "e"] as const;
export type OwnerCasesArm = (typeof OWNER_CASES_ARMS)[number];
/** The sets of owner-cases' cases: the twelve owners' planning turns, and the five cases of B2. */
const OWNER_CASES_SETS = ["twelve", "b2"] as const;
export type OwnerCasesSet = (typeof OWNER_CASES_SETS)[number];
/** A case's name: its first planned issue's key in lower case, without its hyphen (`infra5690`). */
const ownerCaseName = (key: string) => key.toLowerCase().replace("-", "");

/** One case of `worlds/owner-cases/cases.json`: its name, its first planned issue, the issue the
 * owner is the architect of (the one its session's title names, "Legion architect · <key>"), the
 * root of the owner's tree, every issue whose first plan the turn wrote (the first planned issue
 * first), the kind of owner and the set. A root owner's tree is its own issue. */
export const OwnerCase = z
  .strictObject({
    case: z.string().regex(/^[a-z][a-z0-9]*$/),
    issue: issueKey,
    owner: issueKey,
    tree: issueKey,
    plans: z.array(issueKey).min(1),
    kind: z.enum(OWNER_WALK_KINDS),
    set: z.enum(OWNER_CASES_SETS),
  })
  .superRefine((kase, context) => {
    const fault = (path: string, message: string) =>
      context.addIssue({ code: "custom", path: [path], message });
    if (kase.case !== ownerCaseName(kase.issue))
      fault("case", `the case of ${kase.issue} is named ${ownerCaseName(kase.issue)}`);
    if (kase.plans[0] !== kase.issue)
      fault("plans", `the plans start with the first planned issue, ${kase.issue}`);
    if (new Set(kase.plans).size !== kase.plans.length) fault("plans", "an issue is planned twice");
    if (kase.kind === "root" && kase.tree !== kase.owner)
      fault("tree", `a root owner's tree is its own issue, ${kase.owner}, not ${kase.tree}`);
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

/** `case.json` of an owner-cases run, which its launcher writes: the case's name (`id`), its first
 * planned issue, its kind and set, the run's arm and family, the turn's start (`at`), the commit
 * the case is rebuilt at, and the one fact the rebuilt case changed (`world.fact`), null for a case
 * that changed none. */
export const OwnerCasesRun = z.strictObject({
  id: nonEmpty,
  issue: issueKey,
  kind: z.enum(OWNER_WALK_KINDS),
  set: z.enum(OWNER_CASES_SETS),
  arm: z.enum(OWNER_CASES_ARMS),
  family,
  at: instant,
  commit: commitId,
  fact: nonEmpty.nullable(),
});
export type OwnerCasesRun = z.infer<typeof OwnerCasesRun>;

/** The two round trips of Dispatch that the replay stand-in answers (dispatch-replay.ts
 * dispatchReplayStandIn): `POST`s that write nothing, kept as reads. */
export const ROUND_TRIP_PATHS = [
  "/api/v1/markdown/round-trip",
  "/api/v1/markdown/file-round-trip",
] as const;
/** A line of the replay stand-in's `dispatch-reads.jsonl` (dispatch-replay.ts): one GET or HEAD, or
 * one of Dispatch's round trips (a POST of ROUND_TRIP_PATHS), its status, whether the case's records
 * held an answer for it (`captured: false` for a 404 `REBUILD_NOT_CAPTURED`), and where the stand-in
 * took an answer the records do not hold from: `from: "writes"` for a read the run's own answered
 * writes served (replay-writes.ts), and `from: "session"` for a read of the run's own session,
 * which the stand-in answers as Dispatch answers a session that has asked nothing and been
 * answered nothing (dispatch-replay.ts ownSessionRead). `withheld: true` marks a read the stage
 * held out of the case's records under the rule bet-992 (bet-992.ts withheldRead), which the
 * stand-in answers `REBUILD_NOT_CAPTURED` as well. `path` holds the query, as the request sent it. */
export const DispatchReadLine = z
  .strictObject({
    at: instant,
    method: z.enum(["GET", "HEAD", "POST"]),
    path: absolutePath,
    status: httpStatus,
    captured: z.boolean(),
    from: z.enum(["writes", "session"]).optional(),
    withheld: z.literal(true).optional(),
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
const writeLine = {
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  body: z.string(),
};
/** A write of a case whose writes are answered that the stand-in answered (ReplayWriteLine), with
 * the block pointers it introduced that Dispatch would refuse where it introduced any. */
const AnsweredReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(true),
  status: httpStatus,
  brokenPointers: z.array(nonEmpty).min(1).optional(),
});
/** A write of a case whose writes are answered that the stand-in refused (ReplayWriteLine). */
const RefusedReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(false),
  status: z.literal(403),
  reason: nonEmpty,
});
/** A line of a replay stand-in's `<service>-writes.jsonl` (dispatch-replay.ts keptWrite): one write,
 * recorded and never sent. `path` holds the query, and `body` is the request's body as text. A
 * case whose writes are answered (`world.writes: "answered"`) gives each Dispatch write
 * `answered` and `status`, the HTTP status the stand-in answered it with: `answered: true` for
 * one it answered as Dispatch does (replay-writes.ts), Dispatch's own refusals (409, 400) among
 * them; `answered: false`, status 403 `REBUILD_WRITE_RECORDED`, with the stand-in's `reason`, for
 * one it refused. An answered write whose text introduced a block pointer Dispatch's
 * `pmdoc.CheckBlockPointers` would refuse, which the stand-in does not refuse, names each such
 * pointer once in `brokenPointers` (replay-writes.ts `#brokenPointers`); a line written before the
 * stand-in named them holds none. Any other case's rows carry none of these, each write answered
 * 403. */
export const ReplayWriteLine = z.union([
  z.strictObject(writeLine),
  AnsweredReplayWrite,
  RefusedReplayWrite,
]);
export type ReplayWriteLine = z.infer<typeof ReplayWriteLine>;
/** A ReplayWriteLine of a case whose writes are answered, the one kind an owner-cases run keeps:
 * the launcher runs no case whose writes are not answered (owner-cases-run.ts). */
export const AnsweredWriteLine = z.union([AnsweredReplayWrite, RefusedReplayWrite]);
export type AnsweredWriteLine = z.infer<typeof AnsweredWriteLine>;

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
  // The status Dispatch answered, of those the stage's capture keeps (rebuild.ts captureDispatch):
  // a 2xx, a 304 or a 404, so within 200 to 499. The capture refuses the case on any other.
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
 * owner-cases.ts and rebuild.ts read it: its `markdown`. The rest is Dispatch's. */
export const DocumentText = z.looseObject({ markdown: z.string() });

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

// C6. A judgment.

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

// C7. A scored cell.

/** A line of `score.ts cells`: a cell's scored runs, passes and pending runs against its count; for
 * a cell of a scenario of PANEL_SCENARIOS its split runs (`splits`), and for one of
 * REPLAY_SCENARIOS its runs that wrote no plan (`noPlan`), which a cell of any other scenario has
 * none of. Its passes, splits and pending runs are of the runs that wrote a plan. A cell with fewer
 * scored runs than its count is `UNKNOWN`; else a cell with a pending run is `PENDING`; else it is
 * `pass` or `fail`. Neither of the first two is ever a pass. */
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
  })
  .superRefine((cell, context) => {
    if (PANEL_SCENARIOS.includes(cell.scenario) !== (cell.splits !== undefined))
      context.addIssue({
        code: "custom",
        path: ["splits"],
        message: PANEL_SCENARIOS.includes(cell.scenario)
          ? `a cell of ${cell.scenario} counts its split runs`
          : `a cell of ${cell.scenario} has one judge, so it has no split runs`,
      });
    if (REPLAY_SCENARIOS.includes(cell.scenario) !== (cell.noPlan !== undefined))
      context.addIssue({
        code: "custom",
        path: ["noPlan"],
        message: REPLAY_SCENARIOS.includes(cell.scenario)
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

/** A recorded plans answer held to its source (readPlansAnswer): the answer, and each of its
 * issues with its run key, in the order of those keys' numbers. */
export interface HeldPlansAnswer {
  answer: RecordedPlans;
  plans: RecordedPlan[];
}

/** The source of a recorded plans answer: `plans-answer.source`, beside the answer. */
export const PLANS_SOURCE = "plans-answer.source";

/** A recorded plans answer as readRecordedPlans reads it: its raw bytes, its source, and the
 * answer held to that source. */
export interface RecordedPlansFiles {
  raw: Buffer;
  source: PlansAnswerSource;
  held: HeldPlansAnswer;
}

/**
 * The recorded plans answer in `answerFile`, held to its source beside it (PLANS_SOURCE) by
 * readPlansAnswer for `project`: its raw bytes, its source and the held answer. A file it cannot
 * read, a source that does not parse and an answer its source does not hold all throw one error
 * that names both files. The proxy, the seed, the world builder and the scorer read a recording
 * only through this.
 */
export function readRecordedPlans(answerFile: string, project: string): RecordedPlansFiles {
  const sourceFile = path.join(path.dirname(answerFile), PLANS_SOURCE);
  try {
    const raw = readFileSync(answerFile);
    const source = PlansAnswerSource.parse(JSON.parse(readFileSync(sourceFile, "utf8")));
    return { raw, source, held: readPlansAnswer(raw, source, project) };
  } catch (error) {
    throw new Error(
      `${answerFile}, with its source ${sourceFile}: ${error instanceof Error ? error.message : String(error)}`
    );
  }
}

/**
 * The recorded plans answer `raw`, held to its source: its sha256 is the source's, it is a plans
 * answer, and the source's key map takes its project to `project`, each of its issues to a key of
 * `project`, no two of them to one key, and nothing the answer does not hold. Anything else
 * throws, naming each fault. readRecordedPlans reads a recording from its files through this.
 */
export function readPlansAnswer(
  raw: Uint8Array,
  source: PlansAnswerSource,
  project: string
): HeldPlansAnswer {
  const sum = createHash("sha256").update(raw).digest("hex");
  if (sum !== source.sha256)
    throw new Error(
      `its sha256 is ${sum}, and its source records ${source.sha256}: it is not the answer the capture recorded`
    );
  let parsed: unknown;
  try {
    parsed = JSON.parse(Buffer.from(raw).toString("utf8"));
  } catch (error) {
    throw new Error(`it is no JSON: ${error}`);
  }
  const read = RecordedPlans.safeParse(parsed);
  if (!read.success) throw new Error(`it is no plans answer: ${read.error.message}`);
  const answer = read.data;
  const { keyMap } = source;
  const problems: string[] = [];
  if (keyMap[answer.project] !== project)
    problems.push(
      `it maps the recorded project ${answer.project} to ${keyMap[answer.project] ?? "nothing"}, not ${project}`
    );
  const runKey = new RegExp(`^${project}-[1-9]\\d*$`);
  const plans = answer.issues.flatMap((issue) => {
    const key = keyMap[issue.issue];
    if (key !== undefined && runKey.test(key))
      return [{ recorded: issue.issue, key, title: issue.title }];
    problems.push(
      `it maps the recorded issue ${issue.issue} to ${key ?? "nothing"}, which is no key of ${project}`
    );
    return [];
  });
  const held = new Set([answer.project, ...answer.issues.map((issue) => issue.issue)]);
  for (const from of Object.keys(keyMap))
    if (!held.has(from)) problems.push(`it maps ${from}, which the answer does not hold`);
  const keys = plans.map((plan) => plan.key);
  for (const key of new Set(keys.filter((key, at) => keys.indexOf(key) !== at)))
    problems.push(`it maps two recorded issues to ${key}`);
  if (problems.length > 0)
    throw new Error(`the key map of its source does not fit it: ${problems.join("; ")}`);
  const number = (key: string) => Number(key.slice(key.lastIndexOf("-") + 1));
  return { answer, plans: plans.sort((a, b) => number(a.key) - number(b.key)) };
}

/** Every whole key of `keys` in a text, the longest tried first: a key no letter, digit, `-` or `_`
 * stands beside, so a key that begins another (`P-1` and `P-12`) is only itself. Global. */
export function wholeKeys(keys: Iterable<string>): RegExp {
  const alternatives = [...keys]
    .sort((a, b) => b.length - a.length)
    .map((key) => key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return alternatives.length === 0
    ? /(?!)/g
    : new RegExp(`(?<![A-Za-z0-9_-])(?:${alternatives.join("|")})(?![A-Za-z0-9_-])`, "g");
}

/** `text` with each whole key of `keyMap` (wholeKeys) replaced by its value, in one pass, so no
 * value is read again as a key: the text of the recorded plans answer as the proxy serves it, and
 * so as the run's agents read it. */
export function mapRecordedKeys(text: string, keyMap: Readonly<Record<string, string>>): string {
  return text.replace(wholeKeys(Object.keys(keyMap)), (key) => keyMap[key] ?? key);
}
