import { IssuePrioritySchema } from "@legion/contracts/dispatch-api";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";
import { parsedJson } from "./json-text";
import { RunFeatures } from "./label-features-contracts";
import { absolutePath, commitId, issueKey, nonEmpty } from "./record-values";
import {
  FAMILIES,
  FORWARD_SCENARIOS,
  OWNER_WALK_FORMS,
  OWNER_WALK_KINDS,
  SEPARATE_POD_KINDS,
  SEPARATE_POD_SOURCES,
} from "./run-name-parts";
import { scoredFacts } from "./scored-scenarios";

export { FAMILIES, FORWARD_SCENARIOS, OWNER_WALK_FORMS, OWNER_WALK_KINDS, SEPARATE_POD_KINDS };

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
  lookup: z.literal("review").optional(),
  branch: absolutePath.optional(),
  method: z
    .string()
    .regex(/^[A-Z]+$/)
    .optional(),
  pull: z.number().optional(),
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

const GO_JSON_FOLD_RANGES: readonly (readonly [number, number, number])[] = [
  [0x00e0, 0x00f6, -32],
  [0x00f8, 0x00fe, -32],
  [0x0100, 0x012f, 0],
  [0x0132, 0x0137, 0],
  [0x0139, 0x0148, 0],
  [0x014a, 0x0177, 0],
  [0x0178, 0x0178, -121],
  [0x0179, 0x017e, 0],
  [0x017f, 0x017f, -300],
  [0x0182, 0x0185, 0],
  [0x0187, 0x0188, 0],
  [0x018b, 0x018c, 0],
  [0x0191, 0x0192, 0],
  [0x0198, 0x0199, 0],
  [0x01a0, 0x01a5, 0],
  [0x01a7, 0x01a8, 0],
  [0x01ac, 0x01ad, 0],
  [0x01af, 0x01b0, 0],
  [0x01b3, 0x01b6, 0],
  [0x01b8, 0x01b9, 0],
  [0x01bc, 0x01bd, 0],
  [0x01c5, 0x01c5, -1],
  [0x01c6, 0x01c6, -2],
  [0x01c8, 0x01c8, -1],
  [0x01c9, 0x01c9, -2],
  [0x01cb, 0x01cb, -1],
  [0x01cc, 0x01cc, -2],
  [0x01cd, 0x01dc, 0],
  [0x01dd, 0x01dd, -79],
  [0x01de, 0x01ef, 0],
  [0x01f2, 0x01f2, -1],
  [0x01f3, 0x01f3, -2],
  [0x01f4, 0x01f5, 0],
  [0x01f6, 0x01f6, -97],
  [0x01f7, 0x01f7, -56],
  [0x01f8, 0x021f, 0],
  [0x0220, 0x0220, -130],
  [0x0222, 0x0233, 0],
  [0x023b, 0x023c, 0],
  [0x023d, 0x023d, -163],
  [0x0241, 0x0242, 0],
  [0x0243, 0x0243, -195],
  [0x0246, 0x024f, 0],
  [0x0253, 0x0253, -210],
  [0x0254, 0x0254, -206],
  [0x0256, 0x0257, -205],
  [0x0259, 0x0259, -202],
  [0x025b, 0x025b, -203],
  [0x0260, 0x0260, -205],
  [0x0263, 0x0263, -207],
  [0x0268, 0x0268, -209],
  [0x0269, 0x0269, -211],
  [0x026f, 0x026f, -211],
  [0x0272, 0x0272, -213],
  [0x0275, 0x0275, -214],
  [0x0280, 0x0280, -218],
  [0x0283, 0x0283, -218],
  [0x0288, 0x0288, -218],
  [0x0289, 0x0289, -69],
  [0x028a, 0x028b, -217],
  [0x028c, 0x028c, -71],
  [0x0292, 0x0292, -219],
  [0x0370, 0x0373, 0],
  [0x0376, 0x0377, 0],
  [0x03ac, 0x03ac, -38],
  [0x03ad, 0x03af, -37],
  [0x03b1, 0x03c1, -32],
  [0x03c2, 0x03c2, -31],
  [0x03c3, 0x03cb, -32],
  [0x03cc, 0x03cc, -64],
  [0x03cd, 0x03ce, -63],
  [0x03d0, 0x03d0, -62],
  [0x03d1, 0x03d1, -57],
  [0x03d5, 0x03d5, -47],
  [0x03d6, 0x03d6, -54],
  [0x03d7, 0x03d7, -8],
  [0x03d8, 0x03ef, 0],
  [0x03f0, 0x03f0, -86],
  [0x03f1, 0x03f1, -80],
  [0x03f3, 0x03f3, -116],
  [0x03f5, 0x03f5, -96],
  [0x03f7, 0x03f8, 0],
  [0x03f9, 0x03f9, -7],
  [0x03fa, 0x03fb, 0],
  [0x03fd, 0x03ff, -130],
  [0x0430, 0x043f, -32],
  [0x0440, 0x044f, -32],
  [0x0450, 0x045f, -80],
  [0x0460, 0x0481, 0],
  [0x048a, 0x04bf, 0],
  [0x04c1, 0x04ce, 0],
  [0x04cf, 0x04cf, -15],
  [0x04d0, 0x052f, 0],
  [0x0561, 0x0586, -48],
  [0x13f8, 0x13fd, -8],
  [0x1c80, 0x1c80, -6254],
  [0x1c81, 0x1c81, -6253],
  [0x1c82, 0x1c82, -6244],
  [0x1c83, 0x1c84, -6242],
  [0x1c85, 0x1c85, -6243],
  [0x1c86, 0x1c86, -6236],
  [0x1c87, 0x1c87, -6181],
  [0x1c89, 0x1c8a, 0],
  [0x1c90, 0x1cba, -3008],
  [0x1cbd, 0x1cbf, -3008],
  [0x1e00, 0x1e95, 0],
  [0x1e9b, 0x1e9b, -59],
  [0x1e9e, 0x1e9e, -7615],
  [0x1ea0, 0x1eff, 0],
  [0x1f08, 0x1f0f, -8],
  [0x1f18, 0x1f1d, -8],
  [0x1f28, 0x1f2f, -8],
  [0x1f38, 0x1f3f, -8],
  [0x1f48, 0x1f4d, -8],
  [0x1f59, 0x1f59, -8],
  [0x1f5b, 0x1f5b, -8],
  [0x1f5d, 0x1f5d, -8],
  [0x1f5f, 0x1f5f, -8],
  [0x1f68, 0x1f6f, -8],
  [0x1f88, 0x1f8f, -8],
  [0x1f98, 0x1f9f, -8],
  [0x1fa8, 0x1faf, -8],
  [0x1fb8, 0x1fb9, -8],
  [0x1fba, 0x1fbb, -74],
  [0x1fbc, 0x1fbc, -9],
  [0x1fc8, 0x1fcb, -86],
  [0x1fcc, 0x1fcc, -9],
  [0x1fd8, 0x1fd9, -8],
  [0x1fda, 0x1fdb, -100],
  [0x1fe8, 0x1fe9, -8],
  [0x1fea, 0x1feb, -112],
  [0x1fec, 0x1fec, -7],
  [0x1ff8, 0x1ff9, -128],
  [0x1ffa, 0x1ffb, -126],
  [0x1ffc, 0x1ffc, -9],
  [0x212a, 0x212a, -8383],
  [0x214e, 0x214e, -28],
  [0x2170, 0x217f, -16],
  [0x2183, 0x2184, 0],
  [0x24d0, 0x24e9, -26],
  [0x2c30, 0x2c5f, -48],
  [0x2c60, 0x2c61, 0],
  [0x2c62, 0x2c62, -10743],
  [0x2c63, 0x2c63, -3814],
  [0x2c64, 0x2c64, -10727],
  [0x2c65, 0x2c65, -10795],
  [0x2c66, 0x2c66, -10792],
  [0x2c67, 0x2c6c, 0],
  [0x2c6d, 0x2c6d, -10780],
  [0x2c6e, 0x2c6e, -10749],
  [0x2c6f, 0x2c6f, -10783],
  [0x2c70, 0x2c70, -10782],
  [0x2c72, 0x2c73, 0],
  [0x2c75, 0x2c76, 0],
  [0x2c7e, 0x2c7f, -10815],
  [0x2c80, 0x2ce3, 0],
  [0x2ceb, 0x2cee, 0],
  [0x2cf2, 0x2cf3, 0],
  [0x2d00, 0x2d25, -7264],
  [0x2d27, 0x2d27, -7264],
  [0x2d2d, 0x2d2d, -7264],
  [0xa640, 0xa66d, 0],
  [0xa680, 0xa69b, 0],
  [0xa722, 0xa72f, 0],
  [0xa732, 0xa76f, 0],
  [0xa779, 0xa77c, 0],
  [0xa77d, 0xa77d, -35332],
  [0xa77e, 0xa787, 0],
  [0xa78b, 0xa78c, 0],
  [0xa78d, 0xa78d, -42280],
  [0xa790, 0xa793, 0],
  [0xa796, 0xa7a9, 0],
  [0xa7aa, 0xa7aa, -42308],
  [0xa7ab, 0xa7ab, -42319],
  [0xa7ac, 0xa7ac, -42315],
  [0xa7ad, 0xa7ad, -42305],
  [0xa7ae, 0xa7ae, -42308],
  [0xa7b0, 0xa7b0, -42258],
  [0xa7b1, 0xa7b1, -42282],
  [0xa7b2, 0xa7b2, -42261],
  [0xa7b4, 0xa7c3, 0],
  [0xa7c4, 0xa7c4, -48],
  [0xa7c5, 0xa7c5, -42307],
  [0xa7c6, 0xa7c6, -35384],
  [0xa7c7, 0xa7ca, 0],
  [0xa7cb, 0xa7cb, -42343],
  [0xa7cc, 0xa7db, 0],
  [0xa7dc, 0xa7dc, -42561],
  [0xa7f5, 0xa7f6, 0],
  [0xab53, 0xab53, -928],
  [0xab70, 0xabbf, -38864],
  [0xff41, 0xff5a, -32],
  [0x10428, 0x1044f, -40],
  [0x104d8, 0x104fb, -40],
  [0x10597, 0x105a1, -39],
  [0x105a3, 0x105b1, -39],
  [0x105b3, 0x105b9, -39],
  [0x105bb, 0x105bc, -39],
  [0x10cc0, 0x10cf2, -64],
  [0x10d70, 0x10d85, -32],
  [0x118c0, 0x118df, -32],
  [0x16e60, 0x16e7f, -32],
  [0x16ebb, 0x16ed3, -27],
  [0x1e922, 0x1e943, -34],
];

const GO_JSON_FOLD_ORBITS: Readonly<Partial<Record<number, number>>> = {
  0x0399: 0x0345,
  0x03b9: 0x0345,
  0x03f4: 0x0398,
  0x039c: 0x00b5,
  0x03bc: 0x00b5,
  0x1fbe: 0x0345,
  0x1fd3: 0x0390,
  0x1fe3: 0x03b0,
  0x2126: 0x03a9,
  0x212b: 0x00c5,
  0xa64a: 0x1c88,
  0xa64b: 0x1c88,
  0xfb06: 0xfb05,
};

/**
 * Returns JSON member identity under Go 1.27.3's Unicode 17 simple folding.
 * The ranges and exceptional orbits come from unicode/tables.go's CaseRanges and caseOrbit.
 * Lone UTF-16 surrogates become U+FFFD, as encoding/json decodes them.
 * ASCII identities use lowercase; zero-delta ranges alternate upper/lower pairs.
 */
export function goJsonMemberName(name: string): string {
  let folded = "";
  for (const character of name) {
    let point = character.codePointAt(0) ?? 0;
    if (point >= 0xd800 && point <= 0xdfff) point = 0xfffd;
    const orbit = GO_JSON_FOLD_ORBITS[point];
    if (orbit !== undefined) point = orbit;
    else if (point > 0x7f) {
      let lo = 0;
      let hi = GO_JSON_FOLD_RANGES.length;
      while (lo < hi) {
        const middle = (lo + hi) >>> 1;
        const range = GO_JSON_FOLD_RANGES[middle];
        if (range === undefined) break;
        const [first, last, delta] = range;
        if (point < first) hi = middle;
        else if (point > last) lo = middle + 1;
        else {
          point = delta === 0 ? first + ((point - first) & ~1) : point + delta;
          break;
        }
      }
    }
    if (point >= 0x41 && point <= 0x5a) point += 32;
    folded += String.fromCodePoint(point);
  }
  return folded;
}

export function ambiguousJsonMemberNames(
  names: Iterable<string>
): DispatchWriteLine["bodyIncomplete"] {
  const ascii = new Set<string>();
  const unicode: string[] = [];
  let characters = JSON_MEMBER_NAME_BUDGET;
  let comparisons = 4_096;
  for (const name of names) {
    characters -= Math.max(1, name.length);
    if (characters < 0) return "member-inspection-limit";
    const folded = goJsonMemberName(name);
    for (const seen of unicode) {
      if (comparisons-- === 0) return "member-inspection-limit";
      if (seen === folded) return "ambiguous-members";
    }
    if (/^\p{ASCII}*$/u.test(name)) {
      if (ascii.has(folded)) return "ambiguous-members";
      ascii.add(folded);
    } else {
      for (const seen of ascii) {
        if (comparisons-- === 0) return "member-inspection-limit";
        if (seen === folded) return "ambiguous-members";
      }
      unicode.push(folded);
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
const PARSER_GLUE_FORMS = [
  "writeHandlerError(w, r, err)",
  "writeHandlerError(w, err)",
  "WriteHandlerError(w, r, err)",
] as const;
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
});
export type LaunchRequest = z.infer<typeof LaunchRequest>;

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
  start: nonEmpty.optional(),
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

export type OwnerWalkForm = (typeof OWNER_WALK_FORMS)[number];
export type OwnerWalkKind = (typeof OWNER_WALK_KINDS)[number];
const UNGUIDED_FORMS: readonly OwnerWalkForm[] = ["B", "E"];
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

export type SeparatePodKind = (typeof SEPARATE_POD_KINDS)[number];
export const SeparatePodSource = z.enum(SEPARATE_POD_SOURCES);
export type SeparatePodSource = z.infer<typeof SeparatePodSource>;

export const SeparatePodWorld = z.strictObject({
  scenario: z.literal("separate-pod"),
  kind: z.enum(SEPARATE_POD_KINDS),
  source: SeparatePodSource.optional(),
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
  source: SeparatePodSource.optional(),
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
  credentialEvidence: z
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

export const RigDaemonReady = z
  .strictObject({
    daemonUrl: z.string(),
    claim: z.string(),
    session: z.string(),
    replaced: z.string().nullable(),
    generation: z.number(),
    head: commitId,
    task: nonEmpty.optional(),
    taskRun: z.uuid().optional(),
    architectTopic: nonEmpty.optional(),
    systemPrompt: z.string(),
    sessionDir: z.string(),
  })
  .refine(({ task, taskRun }) => (task === undefined) === (taskRun === undefined), {
    message: "task and taskRun come together",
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
  provenance: z.literal("controlled case").optional(),
  taskReport: z
    .strictObject({
      id: z.uuid(),
      run: z.uuid(),
      launch: positive,
      commit: z.union([commitId, z.literal("")]),
      summary: z.string(),
      verdict: z.string(),
      decision: z.string(),
      failedTasks: z.array(nonEmpty),
    })
    .optional(),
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
  total: z.number().int().optional(),
  finished_total: z.number().int().optional(),
});
export type RecordedPlans = z.infer<typeof RecordedPlans>;
