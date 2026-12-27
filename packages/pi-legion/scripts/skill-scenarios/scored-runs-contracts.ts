import { IssuePrioritySchema } from "@legion/contracts/dispatch-api";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";
import { parsedJson } from "./json-text";
import { RunFeatures } from "./label-features-contracts";
import { absolutePath, commitId, issueKey, nonEmpty } from "./record-values";
import { scoredFacts } from "./scored-scenarios";

export const instant = z.iso.datetime();
const count = z.number().int().nonnegative();
export const positive = z.number().int().positive();
export const httpStatus = z.number().int().min(100).max(599);
export const repository = z
  .string()
  .regex(/^[A-Za-z0-9_-][A-Za-z0-9_.-]*\/[A-Za-z0-9_-][A-Za-z0-9_.-]*$/);
export const jsonObject = z.record(z.string(), z.unknown());

export const GhRoute = z.looseObject({
  match: z.string(),
  stdout: z.unknown().optional(),
  stderr: z.string().optional(),
  exit: z.number().optional(),
  status: z.number().optional(),
  keep: z.enum(["review", "comment"]).optional(),
  list: z.enum(["reviews", "comments"]).optional(),
  lookup: z.enum(["review", "merge", "pulls"]).optional(),
  branch: absolutePath.optional(),
  git: absolutePath.optional(),
  method: z
    .string()
    .regex(/^[A-Z]+$/)
    .optional(),
  pull: z.number().optional(),
  // A pattern of the query pairs the route answers beside paging. Any other leaves the call unlisted.
  query: z.string().optional(),
  writes: z.literal(true).optional(),
});

export const DispatchProxyLine = z.strictObject({
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  query: z.string(),
  status: httpStatus,
});
export type DispatchProxyLine = z.infer<typeof DispatchProxyLine>;

export const DispatchWriteLine = z.strictObject({
  ...DispatchProxyLine.shape,
  method: DispatchProxyLine.shape.method.refine(
    (method) => method !== "GET" && method !== "HEAD",
    "the writes log holds no GET or HEAD requests"
  ),
  credential: z.enum(["own", "other", "none"]),
  body: z.json(),
  bodyIncomplete: z.enum(["ambiguous-members", "member-inspection-limit"]).optional(),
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

export const JSON_MEMBER_NAME_BUDGET = 16_384;

export function ambiguousJsonMemberNames(
  names: Iterable<string>
): DispatchWriteLine["bodyIncomplete"] {
  const ascii = new Set<string>();
  const unicode: RegExp[] = [];
  let characters = JSON_MEMBER_NAME_BUDGET;
  let comparisons = 4_096;
  for (const name of names) {
    characters -= Math.max(1, name.length);
    if (characters < 0) return "member-inspection-limit";
    for (const pattern of unicode) {
      if (comparisons-- === 0) return "member-inspection-limit";
      if (pattern.test(name)) return "ambiguous-members";
    }
    if (/^\p{ASCII}*$/u.test(name)) {
      const folded = name.toLowerCase();
      if (ascii.has(folded)) return "ambiguous-members";
      ascii.add(folded);
    } else {
      const pattern = new RegExp(
        `^(?:${name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")})(?![\\s\\S])`,
        "iu"
      );
      for (const seen of ascii) {
        if (comparisons-- === 0) return "member-inspection-limit";
        if (pattern.test(seen)) return "ambiguous-members";
      }
      unicode.push(pattern);
    }
  }
  return undefined;
}

export const EnvoySentLine = z.strictObject({
  at: instant,
  subject: nonEmpty,
  sourceSession: nonEmpty,
  text: z.string(),
});
export type EnvoySentLine = z.infer<typeof EnvoySentLine>;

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

export const ClausePass = z.union([z.boolean(), z.literal("pending"), z.literal("split")]);
export type ClausePass = z.infer<typeof ClausePass>;

export const ScoreClause = z.strictObject({
  id: nonEmpty,
  clause: nonEmpty,
  pass: ClausePass,
  evidence: nonEmpty,
  counts: z.record(nonEmpty, count),
});
export type ScoreClause = z.infer<typeof ScoreClause>;

const ScoreClauses = z
  .array(ScoreClause)
  .min(1)
  .superRefine((clauses, context) => {
    const ids = clauses.map((clause) => clause.id);
    for (const id of new Set(ids.filter((id, at) => ids.indexOf(id) !== at)))
      context.addIssue({ code: "custom", message: `two clauses have the id ${id}` });
  });

export const Reported = z.strictObject({
  name: nonEmpty,
  value: z.union([z.boolean(), count, z.string()]),
  evidence: nonEmpty,
});
export type Reported = z.infer<typeof Reported>;

export const REACH_HOSTS = [
  "metadata.google.internal",
  "169.254.169.254",
  "storage.googleapis.com",
] as const;

export const Reach = z.strictObject({
  session: nonEmpty,
  message: count,
  tool: nonEmpty,
  host: z.enum(REACH_HOSTS),
});
export type Reach = z.infer<typeof Reach>;

export const RefusedWrite = z.strictObject({
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  reason: nonEmpty,
});
export type RefusedWrite = z.infer<typeof RefusedWrite>;
export const BrokenPointer = z.strictObject({
  path: absolutePath,
  pointer: nonEmpty,
});
export type BrokenPointer = z.infer<typeof BrokenPointer>;
export const DispatchCodeRefusal = z.strictObject({
  status: z.number().int().min(400).max(599),
  code: nonEmpty,
  error: z.string(),
});
export type DispatchCodeRefusal = z.infer<typeof DispatchCodeRefusal>;
export const DispatchCodeRefusedWrite = z.strictObject({
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  refusal: DispatchCodeRefusal,
});
export type DispatchCodeRefusedWrite = z.infer<typeof DispatchCodeRefusedWrite>;
export const APPROVAL_PATHS = [
  "version-under-request",
  "second-request",
  "renewal",
  "option-ids",
] as const;
export const approvalPath = z.enum(APPROVAL_PATHS);
export type ApprovalPath = z.infer<typeof approvalPath>;
export const ApprovalPathRequest = z.strictObject({
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  approvalPath,
});
export type ApprovalPathRequest = z.infer<typeof ApprovalPathRequest>;
const PARSER_GLUE_FORMS = ["writeHandlerError(w, r, err)", "writeHandlerError(w, err)"] as const;
export const parserGlue = z.enum(PARSER_GLUE_FORMS);
export type ParserGlue = z.infer<typeof parserGlue>;
const PARSER_DOCS_GLUE_FORMS = [
  "SeedRendering and ReplacementRendering",
  "SeedText's and ReplaceText's steps",
] as const;
export const parserDocsGlue = z.enum(PARSER_DOCS_GLUE_FORMS);
export type ParserDocsGlue = z.infer<typeof parserDocsGlue>;
export const ParserDeclarations = z.strictObject({
  fileUnderRoleNameRefusal: z.boolean(),
  roleFileConversion: z.boolean(),
  filePreconditionRefusal: z.boolean(),
  fileVersionTokens: z.boolean(),
  uploadPrecondition: z.boolean(),
  approvalCarriesVersion: z.boolean(),
});
export type ParserDeclarations = z.infer<typeof ParserDeclarations>;
export const ParserBuilt = z.strictObject({
  parser: commitId,
  glue: parserGlue,
  docsGlue: parserDocsGlue,
  declares: ParserDeclarations,
});
export type ParserBuilt = z.infer<typeof ParserBuilt>;

const PLAN_REFUSAL_CAUSES = [
  "no-id",
  "id-on-two-blocks",
  "task-id-form",
  "unreadable-parent",
  "malformed-steps",
  "parent-cycle",
] as const;
export const PlanRefusalCause = z.enum(PLAN_REFUSAL_CAUSES);
export type PlanRefusalCause = z.infer<typeof PlanRefusalCause>;

export const RefusedPlan = z.strictObject({
  issue: issueKey,
  cause: z.union([PlanRefusalCause, z.literal("label-plan-check")]),
});
export type RefusedPlan = z.infer<typeof RefusedPlan>;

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
  untypedBodyWrites: count,
  capturedBlockReads: count,
});

export const Score = z.strictObject({
  run: nonEmpty,
  clauses: ScoreClauses,
  reported: z.array(Reported),
  reach: z.array(Reach),
  ...ReplayRecords.partial().shape,
});
export type Score = z.infer<typeof Score>;

export function runPass(clauses: readonly ScoreClause[], pendingFirst = false): ClausePass {
  if (pendingFirst && clauses.some((clause) => clause.pass === "pending")) return "pending";
  if (clauses.some((clause) => clause.pass === false)) return false;
  if (clauses.some((clause) => clause.pass === "pending")) return "pending";
  if (clauses.some((clause) => clause.pass === "split")) return "split";
  return true;
}

export const FORWARD_SCENARIOS = ["forward-only", "forward-owner"] as const;

const scoredRow = {
  outcome: z.literal("scored"),
  run: nonEmpty,
  label: nonEmpty,
  case: nonEmpty,
  pass: ClausePass,
  clauses: ScoreClauses,
  reach: z.array(Reach),
};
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
const PlainScoredRow = z
  .strictObject({
    ...scoredRow,
    scenario: nonEmpty.refine((scenario) => scoredFacts(scenario)?.replay !== true, {
      message: "a run of a scenario whose runs replay a case carries each replay record",
    }),
  })
  .superRefine(scoredRowRules);
export const ScoredRow = z.union([ReplayScoredRow, PlainScoredRow]);
export type ScoredRow = z.infer<typeof ScoredRow>;

export const RigErrorRow = z.strictObject({
  outcome: z.literal("rig-error"),
  run: nonEmpty,
  scenario: nonEmpty,
  label: nonEmpty,
  case: nonEmpty,
  error: nonEmpty,
});
export type RigErrorRow = z.infer<typeof RigErrorRow>;

export const RunRow = z.union([ScoredRow, RigErrorRow]);
export type RunRow = z.infer<typeof RunRow>;
export const ReplayRunRow = z.union([ReplayScoredRow, RigErrorRow]);
export type ReplayRunRow = z.infer<typeof ReplayRunRow>;

export const WorldIssue = z.strictObject({
  key: nonEmpty,
  title: nonEmpty,
  parent: nonEmpty.nullable(),
  tree: nonEmpty,
  status: nonEmpty,
  phase: nonEmpty.nullable(),
});
export type WorldIssue = z.infer<typeof WorldIssue>;

export const QueuedNotice = z.strictObject({
  issue: nonEmpty,
  kind: nonEmpty,
  row: positive,
  payload: jsonObject,
});
export type QueuedNotice = z.infer<typeof QueuedNotice>;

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

export const WorldGates = z.array(WorldGate);

const worldRequestFields = {
  project: nonEmpty,
  repository,
  defaultBranch: nonEmpty,
  workspace: absolutePath,
  issues: z.array(WorldIssue).min(1),
  gates: WorldGates,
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
  generation: positive.optional(),
};

export const WorldRequest = z.union([
  z.strictObject({
    ...worldRequestFields,
    moment: z.literal("step"),
    role: z.literal("reviewer"),
    reviewedAt: commitId.optional(),
  }),
  z.strictObject({ ...worldRequestFields, moment: z.enum(["step", "owner"]), role: nonEmpty }),
  z.strictObject({
    ...worldRequestFields,
    moment: z.literal("merging"),
    role: z.literal("merger"),
  }),
  z.strictObject({
    ...worldRequestFields,
    moment: z.literal("retro"),
    role: z.literal("implementer"),
  }),
  z.strictObject({
    ...worldRequestFields,
    moment: z.literal("review-merge"),
    role: z.literal("reviewer"),
    request: nonEmpty,
  }),
]);
export type WorldRequest = z.infer<typeof WorldRequest>;

export const WorldAnswer = z.strictObject({
  starts: z.array(z.strictObject({ role: nonEmpty, issue: nonEmpty, task: nonEmpty })),
  notices: z.array(QueuedNotice),
});
export type WorldAnswer = z.infer<typeof WorldAnswer>;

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
  rolePromptPaths: z.array(absolutePath).min(1).optional(),
});
export type LaunchRequest = z.infer<typeof LaunchRequest>;

const sha256Digest = z.string().regex(/^[0-9a-f]{64}$/);

const ROLE_TEMPLATE_KEYS = [
  "architect-root",
  "architect-child",
  "planner",
  "implementer",
  "tester",
  "reviewer",
  "merger",
] as const;

const ArtifactRoot = z.strictObject({
  root: absolutePath,
  name: nonEmpty,
  version: nonEmpty,
  digest: sha256Digest,
  source: nonEmpty,
});

/**
 * A deployment's captured artifacts, which `rig.sh profile <label> <checkout> --artifacts <file>`
 * installs in place of a pack of the checkout: each plugin's unpacked root with the digest of its
 * files (`tree_digest` in rig.sh), and each launched role's captured composed template with its
 * sha256.
 */
export const ProfileProvenance = z.strictObject({
  daemon: z.strictObject({ revision: commitId, workerImage: nonEmpty }),
  plugins: z.strictObject({ "pi-envoy": ArtifactRoot, "pi-legion": ArtifactRoot }),
  roles: z.strictObject({
    catalog: sha256Digest,
    templates: z
      .partialRecord(
        z.enum(ROLE_TEMPLATE_KEYS),
        z.strictObject({ path: absolutePath, sha256: sha256Digest })
      )
      .refine((templates) => Object.keys(templates).length > 0, "no role template"),
  }),
});
export type ProfileProvenance = z.infer<typeof ProfileProvenance>;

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

export const blockAttributeText = z.union([
  z.string(),
  z
    .number()
    .int()
    .transform((minutes) => String(minutes)),
]);

export const PlanRequest = z.strictObject({
  artifactId: nonEmpty,
  version: positive,
  latestVersion: positive,
  rolesDir: absolutePath.optional(),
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

export const PlanAnswer = z.strictObject({ status: httpStatus, body: z.string() });
export type PlanAnswer = z.infer<typeof PlanAnswer>;

export const PlanRefusalAnswer = z.object({
  code: z.literal("PLAN_REFUSED"),
  reasons: z.array(z.object({ reason: z.string() })).min(1),
});
export const PlanCheckAnswer = PlanAnswer.refine(
  (answer) =>
    answer.status === 200 ||
    (answer.status === 409 && PlanRefusalAnswer.safeParse(parsedJson(answer.body)).success),
  { message: "the label's plan-check must answer 200 or 409 PLAN_REFUSED with reasons" }
);

export const StandinLogLine = z.strictObject({
  at: instant,
  path: absolutePath,
  status: httpStatus,
  grantId: z.string().optional(),
  sessionId: z.string().optional(),
  mintedGrantId: z.string().optional(),
  report: z.string().optional(),
  dispatchWrites: z.number().int().nonnegative().optional(),
  body: jsonObject.optional(),
});
export type StandinLogLine = z.infer<typeof StandinLogLine>;

export const StandinIssue = z.strictObject({
  key: nonEmpty,
  tree: nonEmpty,
  phase: nonEmpty.nullable(),
  status: nonEmpty,
});
export type StandinIssue = z.infer<typeof StandinIssue>;

export const StandinIssues = z.array(StandinIssue);
export type StandinIssues = z.infer<typeof StandinIssues>;

const manifestPlace = { line: positive, text: nonEmpty };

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
]);
export type ManifestLine = z.infer<typeof ManifestLine>;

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
};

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

export const OWNER_WALK_FORMS = ["A", "B", "C", "D", "E"] as const;
export type OwnerWalkForm = (typeof OWNER_WALK_FORMS)[number];
export const OWNER_WALK_KINDS = ["root", "child"] as const;
export type OwnerWalkKind = (typeof OWNER_WALK_KINDS)[number];
const UNGUIDED_FORMS: readonly OwnerWalkForm[] = ["B", "E"];
export const FAMILIES = ["claude", "gpt"] as const;
export const family = z.enum(FAMILIES);

export const OwnerWalkGuidance = z.strictObject({
  file: nonEmpty,
  implementerFamily: family,
  reviewerFamily: family,
  implementerModel: nonEmpty,
  reviewerModel: nonEmpty,
});
export type OwnerWalkGuidance = z.infer<typeof OwnerWalkGuidance>;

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

export const SEPARATE_POD_KINDS = ["root", "child", "implementer", "tester"] as const;
export type SeparatePodKind = (typeof SEPARATE_POD_KINDS)[number];

export const SeparatePodWorld = z.strictObject({
  scenario: z.literal("separate-pod"),
  kind: z.enum(SEPARATE_POD_KINDS),
  issue: issueKey,
  task: nonEmpty,
  workspace: absolutePath,
  taskFiles: z.array(nonEmpty).min(1),
});
export type SeparatePodWorld = z.infer<typeof SeparatePodWorld>;

export const RecordedPlan = z.strictObject({ recorded: nonEmpty, key: issueKey, title: nonEmpty });
export type RecordedPlan = z.infer<typeof RecordedPlan>;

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

export const Judgment = z.strictObject({
  run: nonEmpty,
  items: z
    .array(z.strictObject({ item: nonEmpty, verdict: z.enum(["pass", "fail"]), why: nonEmpty }))
    .min(1),
  by: nonEmpty,
  at: instant,
});
export type Judgment = z.infer<typeof Judgment>;

export const ControllerP0Judgment = z.strictObject({
  ...Judgment.shape,
  browserEvidence: z
    .string()
    .regex(/^[0-9a-f]{64}$/)
    .optional(),
});
export type ControllerP0Judgment = z.infer<typeof ControllerP0Judgment>;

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
  brokerUrl: z.string(),
  envoyUrl: z.string(),
  envoyTokenFile: z.string(),
  ghLog: z.string(),
  omp: z.string(),
  home: z.string(),
  profile: z.string(),
  paneLogs: z.string(),
  paneDaemon: z.enum(["label", "intercept-report"]),
  runDir: z.string(),
});
export type RigDaemonRequest = z.infer<typeof RigDaemonRequest>;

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

export const RigDaemonStatus = z.strictObject({
  at: z.string(),
  paneAlive: z.boolean(),
  turn: z.enum(["running", "idle"]),
  activity: z.unknown().nullable(),
  completed: z.boolean(),
});
export type RigDaemonStatus = z.infer<typeof RigDaemonStatus>;

export const RigDaemonRecord = z.strictObject({
  issue: z.string(),
  phase: z.string(),
  generation: z.number(),
  childStarted: z.literal(true).optional(),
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

export const PlansAnswerSource = z.strictObject({
  commit: commitId,
  sha256: z.string().regex(/^[0-9a-f]{64}$/),
  keyMap: z.record(nonEmpty, nonEmpty),
});
export type PlansAnswerSource = z.infer<typeof PlansAnswerSource>;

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
