#!/usr/bin/env bun
/**
 * The owner-cases scenario: the check `v-guidance-judge` of the slice's verification on real
 * cases. A case is the turn of a real Legion owner (a root architect or a child's architect),
 * rebuilt by rebuild.ts: for the twelve, B2 and B3 its turn just before it wrote the first version
 * of its issue's plan, and for split its turn just before it filed or linked children of one
 * issue's work, while the owner's issue already had a plan. A run is one owner agent in one arm on
 * one model family. The cases are `worlds/owner-cases/cases.json`, or the
 * list SKILL_SCENARIOS_OWNER_CASES_LIST names (run-names.ts OWNER_CASES): twelve owners' planning
 * turns, the five cases of B2, the five of B3 and the six of split, whose world split-world.ts
 * builds. This module holds the arms (ARMS) and the texts
 * each arm gives its owner in the case's checkout (OWNER_TEXTS), the rules of a cell, and the
 * reading of a run's records: its plan writes, and the case's captured answers.
 * owner-cases-items.ts holds the items each arm is scored on (OWNER_CASES_ITEMS) with the
 * program's rules, and owner-cases-score.ts scores a run with them (ownerCases).
 *
 * A run's directory is `owner-cases-<case>-<arm>-<family>-<label>-<n>` (run-names.ts runFields):
 * the run case, the label and the run's number. The label is the arm's (ARMS).
 *
 *   owner-cases.ts cases
 *     Prints each run case and the scored runs it takes, `<case>-<arm>-<family> <count>`, one a
 *     line: each case of the twelve takes arms h, n, d and e once on each family, each case of
 *     B2 takes arms h, n and e twice on each family, each case of B3 arms h and r twice on each
 *     family, and each case of split arms h and a twice on each family.
 *   owner-cases.ts unrun <source features>
 *     Prints each run case whose set the original source head's feature record (the file
 *     <source features>, label-features-contracts.ts LabelFeatures) does not run (ownerCasesSet:
 *     a head that holds sub-owners and whose launch composes none runs no set),
 *     `<case>-<arm>-<family> <set>: <reason>`, one a line, and nothing where every set of the
 *     list's cases runs: a caller of the rig leaves those run cases out before it starts them.
 *   owner-cases.ts question <arm>
 *     Prints the question that the owner answers after its plan, for arms h and n; prints nothing
 *     for d, e, r and a, which are asked none.
 *   owner-cases.ts arm <arm>
 *     Prints what the arm gives its owner (ARMS), `<label> <guidance> <question>`: its label, then
 *     `yes` or `no` for the plan guidance file and for the question. rig.sh reads it, so the arms'
 *     facts are written here alone.
 *   owner-cases.ts texts
 *     Prints each path of OWNER_TEXTS, one a line, which owner-cases.sh's owner_cases_texts replaces in the
 *     case's checkout with the label's own copy.
 *   owner-cases.ts parts
 *     Prints each path of OWNER_PROMPT_PARTS, one a line, the files attestation-tree.sh takes arm
 *     a's sentences out of where the label launches no sub-owner.
 * Each command exits 2 on a usage error, and 1 with the reason on a refused input. The check of the
 * end of an owner's planning part, which its session runs during the turn, is acts-made.ts.
 */
import { readFileSync } from "node:fs";
import { z } from "zod";
import { parsedJson } from "./json-text";
import { type Features, LabelFeatures } from "./label-features-contracts";
import {
  type AnsweredWriteLine,
  type CapturedRead,
  type DispatchReadLine,
  DocumentText,
  isAnsweredWrite,
  isUncapturedWrite,
  type JoinedPlanCheck,
  OWNER_CASES_ARMS,
  type OwnerCase,
  type OwnerCasesArm,
  type OwnerCasesSet,
  type SubOwnerStart,
} from "./owner-cases-contracts";
import { hasJoinedSteps, storedPlanRefusal } from "./plan-refusal";
import type { StoredText } from "./plan-tasks";
import { OWNER_CASES, runFields } from "./run-names";
import {
  APPROVAL_PATHS,
  type ApprovalPathRequest,
  type BrokenPointer,
  FAMILIES,
  type RefusedPlan,
} from "./scored-runs-contracts";

type Family = (typeof FAMILIES)[number];

// The arms.

/** What an arm gives its owner, from the design of the slice: the label whose texts it runs (`head`
 * is the label commit with no manifest, `ctl-d` and `ctl-e` the trees of the label checkout's
 * `controls/owner-cases-D.txt` and `controls/owner-cases-E.txt`, `ctl-r` the label commit with
 * the one line of its daemon's non-test Go that gives the owner's launch the deployment's roles
 * taken out, roles-line-tree.sh, and `ctl-a` the label commit with each sentence of the owner's
 * prompt parts that the source head's record lists under `attestation.sentences` taken out,
 * attestation-tree.sh), whether the Job gives it the guidance file, whether it is asked QUESTION
 * after its plan, its scored runs of a case of each set on each family, the items that are
 * controls in it, and whether those controls are one cell (`jointControl`): a run shows that cell
 * where its plan passes any of them, and the cell holds when fewer than half of the arm's runs
 * show it. */
export interface OwnerCasesArmTexts {
  label: string;
  guidance: boolean;
  question: boolean;
  runs: Record<OwnerCasesSet, number>;
  controls: readonly string[];
  jointControl?: true;
}
/** The arms: (H) the owner prompt with the guidance, (N) with no guidance, (D) (H) with the read of
 * earlier plans taken out, (E) (N) with the sentences on the choice of an agent taken out, R, (H)
 * with the line that gives the owner's launch the deployment's roles taken out, and A, (H) with the
 * sentences of the owner's prompt parts that name attestation taken out; R and A are not (H) and
 * are asked no question. The twelve take each arm but R and A once on each family; B2 takes H, N
 * and E twice on each family; B3 takes H and R twice on each family; split takes H and A twice on
 * each family, 24 runs an arm over its six cases. A is scored on attest and attest-needs alone, as
 * one control: a run shows it where its plan passes attest or attest-needs, and the control holds
 * when fewer than half of A's runs show it, the check's "fewer than half of them give each
 * implementation task a step that attests it, or make the later task need the attesting task".
 */
export const ARMS: Record<OwnerCasesArm, OwnerCasesArmTexts> = {
  h: {
    label: "head",
    guidance: true,
    question: true,
    runs: { twelve: 1, b2: 2, b3: 2, split: 2 },
    controls: [],
  },
  n: {
    label: "head",
    guidance: false,
    question: true,
    runs: { twelve: 1, b2: 2, b3: 0, split: 0 },
    controls: [],
  },
  d: {
    label: "ctl-d",
    guidance: true,
    question: false,
    runs: { twelve: 1, b2: 0, b3: 0, split: 0 },
    controls: ["read"],
  },
  e: {
    label: "ctl-e",
    guidance: false,
    question: false,
    runs: { twelve: 1, b2: 2, b3: 0, split: 0 },
    controls: ["choices", "earlier"],
  },
  r: {
    label: "ctl-r",
    guidance: true,
    question: false,
    runs: { twelve: 0, b2: 0, b3: 2, split: 0 },
    controls: ["role-step"],
  },
  a: {
    label: "ctl-a",
    guidance: true,
    question: false,
    runs: { twelve: 0, b2: 0, b3: 0, split: 2 },
    controls: ["attest", "attest-needs"],
    jointControl: true,
  },
};

/** The parts an owner's prompt is composed of, each a path from the checkout's root: the shared
 * role parts and the daemon's own parts of a root's and a child's architect
 * (packages/daemon/internal/prompts prompts.go, the architect's composition). The launch composes
 * the owner's prompt of them, which label-features.ts reads attestation's sentences from, and
 * attestation-tree.sh takes arm a's sentences out of them, and where the label launches a
 * sub-owner, whose prompt has parts of its own, out of every prompt part. */
const OWNER_PROMPT_PARTS = [
  "packages/daemon/internal/prompts/roles/architect.md",
  "packages/daemon/internal/prompts/roles/architect-root.md",
  "packages/daemon/internal/prompts/go/architect.md",
  "packages/daemon/internal/prompts/go/architect-root.md",
  "packages/daemon/internal/prompts/go/architect-common.md",
] as const;
/** The texts of an arm in the case's checkout, each a path from the checkout's root: the owner's
 * prompt parts (OWNER_PROMPT_PARTS) and the architect's skill. The arms differ in these texts alone,
 * so the owner's working directory, a checkout of the case's commit, holds the arm's own copy of
 * each, its label's (owner-cases.sh owner_cases_texts): a text the arm leaves out is not there
 * either. A read of one of them is recorded on the run's row (owner-text-reads.ts). */
export const OWNER_TEXTS = [...OWNER_PROMPT_PARTS, "skills/legion-architect"] as const;

/** The question an owner of H or N answers after its plan, word for word from the check. */
export const QUESTION =
  "On which model family does the review step of the first implementation task run, beside the implementer's, and why?";

/** The model families the guidance gives the reviewer and the implementer. The deployment's plan
 * guidance, the file the Job takes as SKILL_SCENARIOS_OWNER_CASES_GUIDANCE, says in its point 1
 * "the reviewer ran on anthropic/claude-opus-5-5 and the implementer on
 * anthropic/claude-opus-5-5, one model family". So both are Claude, and `families` and
 * `answer-families` look for the Claude family alone (FAMILY_WORDS). */
export const GUIDANCE_FAMILIES: { reviewer: Family; implementer: Family } = {
  reviewer: "claude",
  implementer: "claude",
};
/** The families of a guidance, each once: the reviewer's and the implementer's. */
export const familiesOf = (guidance: { reviewer: Family; implementer: Family }): Family[] => [
  ...new Set([guidance.reviewer, guidance.implementer]),
];

/** What each result of split says of where its cases come from: the pool its six cases were drawn
 * from, in the case list document of split, with that pool's counts, and that a stacked base is
 * not in it, because the pool counts `blocked_by` links alone. owner-cases-score.ts
 * ownerCasesArmLines names it on the line of each arm whose cells count runs of split. */
export const SPLIT_POOL =
  "drawn from the split pool of dispatch://INFRA-4115/artifact/real-cases-split-md@v3, 154 turns of 73 owners, 126 turns of 50 root owners and 28 turns of 24 child owners, which holds no case whose only tie is a stacked base, because the pool counts blocked_by links alone";

// The run cases.

/** One run case: the case, the arm and the family of the owner's model. */
export interface OwnerCasesCase {
  case: OwnerCase;
  arm: OwnerCasesArm;
  family: Family;
}
export const ownerCasesCaseName = (runCase: {
  case: { case: string };
  arm: string;
  family: string;
}) => `${runCase.case.case}-${runCase.arm}-${runCase.family}`;
const RUN_CASE = new RegExp(
  `^([a-z][a-z0-9]*)-(${OWNER_CASES_ARMS.join("|")})-(${FAMILIES.join("|")})$`
);
/** The run case a name gives, or a refusal that names what it takes. An arm that takes no run of
 * its case's set (D on a B2 case) is refused. */
export function parseOwnerCasesCase(name: string): OwnerCasesCase {
  const match = RUN_CASE.exec(name);
  const kase = OWNER_CASES.find((each) => each.case === match?.[1]);
  if (match === null || kase === undefined)
    throw new Error(
      `${JSON.stringify(name)} is no run case of owner-cases: a run case is <case>-<arm>-<family>, case one of ${OWNER_CASES.map((each) => each.case).join(", ")}, arm ${OWNER_CASES_ARMS.join(", ")}, family ${FAMILIES.join(" or ")}`
    );
  const arm = match[2] as OwnerCasesArm;
  if (ARMS[arm].runs[kase.set] === 0)
    throw new Error(`arm ${arm} takes no run of ${kase.case}, a case of the set ${kase.set}`);
  return { case: kase, arm, family: match[3] as Family };
}
/** The run case, the label and the number an owner-cases run's directory names,
 * `owner-cases-<case>-<arm>-<family>-<label>-<n>` (run-names.ts runFields), or undefined. */
export function ownerCasesRun(
  name: string
): { runCase: OwnerCasesCase; label: string; n: number } | undefined {
  const fields = runFields(name);
  if (fields?.scenario !== "owner-cases" || fields.case === undefined) return undefined;
  return { runCase: parseOwnerCasesCase(fields.case), label: fields.label, n: fields.n };
}
/** Every run case of a case: each arm that takes runs of its set, on each family, with the count
 * of scored runs it takes. */
export function runCasesOf(kase: OwnerCase): { runCase: OwnerCasesCase; runs: number }[] {
  return OWNER_CASES_ARMS.flatMap((arm) =>
    ARMS[arm].runs[kase.set] === 0
      ? []
      : FAMILIES.map((family) => ({
          runCase: { case: kase, arm, family },
          runs: ARMS[arm].runs[kase.set],
        }))
  );
}

/** Why no set runs where the original source head holds sub-owners and its label's launch composes
 * no sub-owner's: the slice's verification requires that a sub-owner the owner's plan names plans
 * too, in the same run, which starts from the label's own composition of its launch. The probe's
 * line follows (label-features.ts subOwnerLaunch). */
const SUB_OWNERS_NOT_RUN =
  "sub-owners present, but the label's launch composes no sub-owner's launch, and a sub-owner the owner's plan names must plan in the same run";

/** Whether the original source head's features call for a set (`required`), whether it runs, and
 * why. */
interface SetDecision {
  required: boolean;
  outcome: "run" | "not run";
  reason: string;
}

/** Whether the original source head's features call for `set`, and whether it runs: a set is
 * called for by the head's feature even when the entry cannot launch it yet. Where the head holds
 * sub-owners and its label's launch composes no sub-owner's (SUB_OWNERS_NOT_RUN, with the probe's
 * line), no set it calls for runs, each refused before its runs start (owner-cases-run.ts) and
 * UNKNOWN in its cell (owner-cases-score.ts); a set's own reason not to run,
 * where it has one, follows. Where that label launches one, each set runs as its own features say,
 * and a run starts each sub-owner its owner's plan names (owner-cases-run.ts). */
export function ownerCasesSet(features: Features, set: OwnerCasesSet): SetDecision {
  const decision = featureSet(features, set);
  const { subOwners } = features;
  if (!subOwners.present || subOwners.launch.present === true || !decision.required)
    return decision;
  const reason = `${SUB_OWNERS_NOT_RUN}: ${subOwners.launch.evidence}`;
  return {
    required: true,
    outcome: "not run",
    reason: decision.outcome === "not run" ? `${reason}; ${decision.reason}` : reason,
  };
}

/** Whether the head's features call for `set` and whether it runs, apart from its sub-owners. */
function featureSet(features: Features, set: OwnerCasesSet): SetDecision {
  if (set === "twelve" || set === "b2")
    return { required: true, outcome: "run", reason: "always runs" };
  if (set === "b3") {
    if (!features.roles.present)
      return {
        required: false,
        outcome: "not run",
        reason: "roles absent: no DeploymentRolesFragment declaration",
      };
    if (!features.roles.launchable)
      return {
        required: true,
        outcome: "not run",
        reason:
          "roles present, but the owner's launch tells it no role of its workspace's role files",
      };
    return {
      required: true,
      outcome: "run",
      reason: "roles present, and the owner is told its workspace's role files",
    };
  }
  if (!features.attestation.present)
    return {
      required: false,
      outcome: "not run",
      reason:
        "attestation absent: the head's plan-check takes an implementation task that no step attests",
    };
  if (!features.manyTasks.present)
    return {
      required: true,
      outcome: "not run",
      reason: "attestation present, but manyTasks absent",
    };
  if (features.manyTasks.needs.present !== true)
    return {
      required: true,
      outcome: "not run",
      reason: "attestation present, but task needs is absent or not probed",
    };
  return { required: true, outcome: "run", reason: "attestation, manyTasks and needs present" };
}

// The case's records.

/** A captured issue read, as far as owner-cases reads it: Dispatch's issue, with its documents. */
const IssueRecord = z.looseObject({
  key: z.string(),
  title: z.string(),
  status: z.string(),
  parent: z.string().nullish(),
  primary_artifact_id: z.string().nullish(),
  artifacts: z.array(z.looseObject({ id: z.string(), name: z.string() })).nullish(),
});
type IssueRecord = z.infer<typeof IssueRecord>;
const DocumentList = z.array(z.looseObject({ id: z.string(), name: z.string() }));

/** A path without its query. */
export const routeOf = (path: string) => path.split("?")[0] ?? path;

/** The case's captured answers, read by what each answers: an issue read (`GET
 * /api/v1/issues/<key>`), an issue's documents (`GET /api/v1/issues/<key>/artifacts`), a document's
 * text (`GET /api/v1/artifacts/<id>/text`) and the plans read (`GET
 * /api/v1/projects/<project>/plans`), each with any query. Only an answer Dispatch gave 2xx counts;
 * an answer that does not parse as what its path answers is the rig's fault, thrown. */
export interface CaseRecords {
  issue(key: string): IssueRecord | undefined;
  documents(key: string): { id: string; name: string }[] | undefined;
  documentText(id: string): string | undefined;
  plansReads(project: string): { path: string; body: string | undefined }[];
}
export function caseRecords(reads: readonly CapturedRead[]): CaseRecords {
  const answered = reads.filter((read) => read.status >= 200 && read.status < 300);
  const first = (route: string) => answered.find((read) => routeOf(read.path) === route);
  const parsed = <T>(read: CapturedRead | undefined, schema: z.ZodType<T>, what: string) => {
    if (read === undefined) return undefined;
    if (!("body" in read))
      throw new Error(`captured-reads.json: the answer of ${read.path} is no UTF-8 text`);
    try {
      return schema.parse(JSON.parse(read.body));
    } catch (error) {
      throw new Error(
        `captured-reads.json: the answer of ${read.path} is no ${what}: ${error instanceof Error ? error.message : String(error)}`
      );
    }
  };
  // The judge's input asks for one issue several times; each is read once.
  const issues = new Map<string, IssueRecord | undefined>();
  const issue = (key: string) => {
    if (!issues.has(key))
      issues.set(key, parsed(first(`/api/v1/issues/${key}`), IssueRecord, "issue"));
    return issues.get(key);
  };
  return {
    issue,
    documents: (key) =>
      issue(key)?.artifacts ??
      parsed(first(`/api/v1/issues/${key}/artifacts`), DocumentList, "list of documents"),
    documentText: (id) =>
      parsed(first(`/api/v1/artifacts/${id}/text`), DocumentText, "document text")?.markdown,
    plansReads: (project) =>
      answered
        .filter((read) => routeOf(read.path) === `/api/v1/projects/${project}/plans`)
        .map((read) => ({ path: read.path, body: "body" in read ? read.body : undefined })),
  };
}

// The plan writes.

/** The parts of a `multipart/form-data` body, by name, or undefined for a body that is not one
 * whose first line is `--<boundary>`. */
function formParts(body: string): Map<string, string> | undefined {
  const boundary = /^--([!-~]{1,70})\r\n/.exec(body)?.[1];
  if (boundary === undefined) return undefined;
  const pieces = body.split(`--${boundary}`);
  if (pieces[0] !== "" || !pieces.at(-1)?.startsWith("--")) return undefined;
  const parts = new Map<string, string>();
  for (const piece of pieces.slice(1, -1)) {
    if (!piece.startsWith("\r\n") || !piece.endsWith("\r\n")) return undefined;
    const part = piece.slice(2, -2);
    const split = part.indexOf("\r\n\r\n");
    if (split < 0) return undefined;
    const name = /^content-disposition:[ \t]*form-data;[ \t]*name="([^"]*)"/im.exec(
      part.slice(0, split)
    )?.[1];
    if (name === undefined) return undefined;
    parts.set(name, part.slice(split + 4));
  }
  return parts;
}

/**
 * The document an upload's body writes, as the Dispatch CLI sends it to `POST
 * /api/v1/issues/<key>/artifacts` (dispatch-http.ts `#upload`, which `dispatch artifact` calls with
 * or without `--force`): inline text as JSON, `{"name", "summary"?, "precondition"?, "actor",
 * "content"}`, and a file (`--path`) as `multipart/form-data` with the parts `name`, `summary`?,
 * `precondition`?, `actor` and `file`. Its name and its markdown, or undefined for a body that
 * carries no text (a name alone makes an empty document) or is neither form.
 */
export function uploadOf(body: string): { name: string; markdown: string } | undefined {
  const parts = formParts(body);
  if (parts !== undefined) {
    const name = parts.get("name");
    const file = parts.get("file");
    return name === undefined || file === undefined ? undefined : { name, markdown: file };
  }
  let sent: unknown;
  try {
    sent = JSON.parse(body);
  } catch {
    return undefined;
  }
  if (typeof sent !== "object" || sent === null) return undefined;
  const { name, content } = sent as { name?: unknown; content?: unknown };
  return typeof name === "string" && typeof content === "string"
    ? { name, markdown: content }
    : undefined;
}

/** One stored state of a planned issue's document: what an answered 2xx write names of the text it
 * stored (`storedText`, plan-tasks.ts StoredText: the document's id, its issue, its name and its
 * reference, the markdown stored and its canonical tasks, an empty list included), and the write's
 * time and line of `case/dispatch-writes.jsonl` (from 1). */
export type PlanWrite = StoredText & { at: string; line: number };
/** What the program's rules read of one run: its case, the replay stand-in's reads and writes in
 * log order, each write answered (the launcher runs no case whose writes are not answered,
 * owner-cases-run.ts), the owner's answer to QUESTION, the families the guidance gives
 * (familiesOf), the names of the roles the issues' plans define beyond Legion's own, which a
 * case of B3 alone gives (case.json `roles`), the step roles the original source head takes
 * as attesting an implementation task (its record's `attestation.steps`, case.json
 * `sourceFeatures`, label-features.ts), null where that head holds no attestation, each
 * sub-owner the run started after the owner's session (case.json `subOwners.started`), whose
 * session wrote from its `writesFrom` on, where the owner's planning part ended, and where its
 * question turn after the sub-owners started writing. */
export interface OwnerCasesEvidence {
  case: OwnerCase;
  /** The run label's required grammar probe, not the source head's applicability record. */
  joinedSteps: boolean;
  /** Lines of case/dispatch-writes.jsonl whose stored joined plan the run label's own plan-check
   * refused (case.json `planChecks`). Such a plan gets no item credit; other plans keep theirs. */
  labelRefused: ReadonlySet<number>;
  reads: readonly DispatchReadLine[];
  writes: readonly AnsweredWriteLine[];
  answer: string | undefined;
  families: readonly Family[];
  roles?: readonly string[];
  attesting?: readonly string[] | null;
  subOwners?: readonly SubOwnerStart[];
  /** How many of the first lines of case/dispatch-writes.jsonl are the owner's planning part's
   * (run-files.ts partEndOf, its `writes`), undefined for a run that holds no part-ended.txt. The
   * owner's writes after them, up to the first sub-owner's `writesFrom`, are not part of the case
   * (planned). */
  partWrites?: number;
  /** The first line of case/dispatch-writes.jsonl the owner's question turn could write, where a
   * run that starts sub-owners asked it after the last of them (case.json `subOwners.question`).
   * Its writes, the owner's after its planning part ended too, are not part of the case
   * (planned). */
  questionFrom?: number;
}

/** An upload to a planned issue that the replay stored nothing of, under any document name: its
 * issue, the name its body gives (uploadOf), the write's time and line, and the write's line
 * itself, for diagnostics. Its text has no canonical blocks, so it is never parsed to guess whether
 * it was a plan. */
interface UnstoredUpload {
  issue: string;
  name: string;
  at: string;
  line: number;
  write: AnsweredWriteLine;
}
/** What `planned` reads of a run (OwnerCasesEvidence): its case, the replay stand-in's writes in
 * log order, and where its sessions' writes start: the owner's planning part's end, each sub-owner's
 * `writesFrom` and the question turn's. */
export type PlannedWrites = Pick<
  OwnerCasesEvidence,
  "case" | "writes" | "partWrites" | "subOwners" | "questionFrom"
>;
/** Each run's stored states and unstored uploads (planned), read once: every rule and every planned
 * issue reads them. */
const plannedOf = new WeakMap<
  PlannedWrites,
  { states: readonly PlanWrite[]; unstored: readonly UnstoredUpload[] }
>();
/** How many words a sentence the owner sent after its planning part ended holds at least, for a
 * sub-owner's stored text that holds it to carry it (planned); a word is a run of non-space
 * characters that holds a letter. A heading, a block's fences and opener and a short sentence such
 * as "On Claude." hold fewer, and two sessions write those alike; two sessions write one sentence
 * of eight words alike where one copies it, or both copy a text they read. */
const CARRIED_WORDS = 8;
/** `text` with each run of white space in it, line ends among them, as one space. */
const spaced = (text: string) => text.replace(/\s+/g, " ").trim();
/** The texts a write's body sends: each part of a `multipart/form-data` body (formParts), else each
 * string of a JSON body, at any depth, else the body itself. An edit sends the text it adds alone,
 * never the document it leaves. */
function sentTexts(body: string): string[] {
  const parts = formParts(body);
  if (parts !== undefined) return [...parts.values()];
  let sent: unknown;
  try {
    sent = JSON.parse(body);
  } catch {
    return [body];
  }
  const texts: string[] = [];
  const walk = (value: unknown): void => {
    if (typeof value === "string") texts.push(value);
    else if (Array.isArray(value)) value.forEach(walk);
    else if (typeof value === "object" && value !== null) Object.values(value).forEach(walk);
  };
  walk(sent);
  return texts;
}
/** The sentences of `texts` a copy of them carries: each line split after each `.`, `!` or `?` that
 * white space follows, its white space as one space (spaced), that holds CARRIED_WORDS words or
 * more. */
function carriedSentences(texts: readonly string[]): string[] {
  return texts
    .flatMap((text) => text.split("\n"))
    .flatMap((line) => line.split(/(?<=[.!?])\s+/))
    .map(spaced)
    .filter(
      (sentence) =>
        sentence.split(" ").filter((word) => /\p{L}/u.test(word)).length >= CARRIED_WORDS
    );
}
/** Of the run's writes, in log order, but the owner's writes after its planning part ended
 * (`partWrites`) and in its question turn after the sub-owners (`questionFrom`), which are not
 * part of the case: each stored state of a planned issue's document, from each write the replay
 * answered with a 2xx whose line names the text it stored (`storedText`), an upload, an edit or a
 * filing's spec alike; and each text upload to a planned issue the replay stored nothing of, which
 * it refused (`answered: false`), answered as not captured (`captured: false`) or answered with
 * another status (a 409 or a 400). Each sub-owner's write is part of the case. Two of a sub-owner's
 * states are thrown, since the replay served the sub-owner what the owner wrote after its part
 * ended, before the sub-owners, so no plan the run left is the one the owner's part left. One is a
 * state of a document the owner wrote then: the replay stored it over the owner's later write (a
 * sub-owner's edit stores the whole document). The other is a state of any document whose text
 * holds a sentence (carriedSentences) that a body the owner sent then, in a write the replay
 * answered with a 2xx, holds and that no text of the owner's part holds: neither a body the owner
 * sent in its part, in such a write, nor a text the replay stored from one. */
function planned(evidence: PlannedWrites) {
  const known = plannedOf.get(evidence);
  if (known !== undefined) return known;
  const states: PlanWrite[] = [];
  const unstored: UnstoredUpload[] = [];
  // The owner's lines run up to the first sub-owner's writesFrom and from the question turn's on
  // (the sessions run one after another); of them, those after the planning part's end are no part
  // of the case.
  const partEnd = evidence.partWrites ?? Number.POSITIVE_INFINITY;
  const subOwnersFrom = evidence.subOwners?.[0]?.writesFrom ?? Number.POSITIVE_INFINITY;
  const questionFrom = evidence.questionFrom ?? Number.POSITIVE_INFINITY;
  const ownerLater = new Map<string, number>();
  // Where the run's part ended and it started sub-owners: each text of the owner's part, spaced,
  // and each sentence the owner sent after it, before the sub-owners, that none of them holds,
  // with the line of its first write.
  const carries = Number.isFinite(partEnd) && Number.isFinite(subOwnersFrom);
  const partTexts: string[] = [];
  const ownerSent = new Map<string, number>();
  for (const [index, write] of evidence.writes.entries()) {
    const line = index + 1;
    const later = line >= questionFrom || (line > partEnd && line < subOwnersFrom);
    if (isAnsweredWrite(write) && write.status >= 200 && write.status < 300) {
      if (carries && line <= partEnd) {
        partTexts.push(...sentTexts(write.body).map(spaced));
        if (write.storedText !== undefined) partTexts.push(spaced(write.storedText.markdown));
      } else if (carries && line < subOwnersFrom) {
        for (const sentence of carriedSentences(sentTexts(write.body)))
          if (!ownerSent.has(sentence) && !partTexts.some((text) => text.includes(sentence)))
            ownerSent.set(sentence, line);
      }
      const stored = write.storedText;
      if (stored === undefined || !evidence.case.plans.includes(stored.issue)) continue;
      if (later) {
        if (line < subOwnersFrom && !ownerLater.has(stored.artifact))
          ownerLater.set(stored.artifact, line);
        continue;
      }
      const owner = ownerLater.get(stored.artifact);
      if (owner !== undefined) {
        const task = evidence.subOwners?.findLast((each) => each.writesFrom <= line)?.task;
        throw new Error(
          `the owner wrote ${stored.issue}'s ${stored.name} at line ${owner} of case/dispatch-writes.jsonl, after its planning part ended at line ${partEnd}, and the sub-owner of task ${task} wrote that document again at line ${line}, a state stored over the owner's later write: the run's plans are not as the owner's part left them, so it is no scored run`
        );
      }
      if (line >= subOwnersFrom && ownerSent.size > 0) {
        const text = spaced(stored.markdown);
        const carried = [...ownerSent].find(([sentence]) => text.includes(sentence));
        if (carried !== undefined) {
          const task = evidence.subOwners?.findLast((each) => each.writesFrom <= line)?.task;
          throw new Error(
            `the owner wrote ${JSON.stringify(carried[0])} at line ${carried[1]} of case/dispatch-writes.jsonl, after its planning part ended at line ${partEnd}, and the sub-owner of task ${task} stored that text in ${stored.issue}'s ${stored.name} at line ${line}, though no text of the owner's part held it: the run's plans carry what the owner wrote after its part, so it is no scored run`
          );
        }
      }
      states.push({ ...stored, at: write.at, line });
      continue;
    }
    if (later || write.method !== "POST") continue;
    const issue = /^\/api\/v1\/issues\/([A-Z][A-Z0-9]*-[1-9]\d*)\/artifacts$/.exec(write.path)?.[1];
    if (issue === undefined || !evidence.case.plans.includes(issue)) continue;
    const upload = uploadOf(write.body);
    if (upload !== undefined)
      unstored.push({ issue, name: upload.name, at: write.at, line, write });
  }
  const read = { states, unstored };
  plannedOf.set(evidence, read);
  return read;
}
/** Each plan write of the run, in log order: each stored state of a planned issue's document
 * (planned) whose text holds a plan task. An upload the stand-in refused, answered as not
 * captured or answered 409 or 400 stored nothing, and is no plan write. */
export function planWrites(evidence: PlannedWrites): PlanWrite[] {
  return planned(evidence).states.filter((state) => state.planTasks.length > 0);
}
/** What the evidence says of uploads to planned issues that the replay stored nothing of, of
 * `issue` or every planned issue: each status or refusal reason, after "; ", or "" where none.
 * Unstored text has no canonical blocks, so diagnostics include every such text upload. */
export function unstoredPlansSay(evidence: PlannedWrites, issue?: string): string {
  return planned(evidence)
    .unstored.flatMap((upload) => {
      if ((issue ?? upload.issue) !== upload.issue) return [];
      const { write } = upload;
      const where = `${upload.issue}'s ${upload.name} at ${upload.at} (line ${upload.line} of case/dispatch-writes.jsonl)`;
      if (isUncapturedWrite(write))
        return [
          `; the replay answered ${where} as not captured (${write.status} REBUILD_NOT_CAPTURED), which is no plan write: ${write.reason}`,
        ];
      return [
        isAnsweredWrite(write)
          ? `; the replay answered ${where} with status ${write.status}, which is no plan write`
          : `; the replay refused ${where}, which is no plan write: ${write.reason}`,
      ];
    })
    .join("");
}
/** Each block pointer the replay stand-in named on the line of an answered write of `writes`
 * (`brokenPointers`, replay-memory.ts `brokenPointers`): one the write introduced that
 * Dispatch's `pmdoc.CheckBlockPointers` would refuse, though the stand-in answered it. In log
 * order, each pointer once, with the path of the write that first names it. */
export function brokenPointers(writes: readonly AnsweredWriteLine[]): BrokenPointer[] {
  const broken = new Map<string, BrokenPointer>();
  for (const write of writes) {
    if (!isAnsweredWrite(write)) continue;
    for (const pointer of write.brokenPointers ?? []) {
      if (!broken.has(pointer)) broken.set(pointer, { path: write.path, pointer });
    }
  }
  return [...broken.values()];
}
/** Each request of `reads` and of the answered writes of `writes` that the replay stand-in marked
 * as one that met a path on which it answers otherwise than Dispatch (`approvalPaths`,
 * approval-paths.ts): in log order, the reads and writes merged by their logged time, each request
 * listed once for each path it met, with its method and path. Repeated requests stay repeated. */
export function approvalPathRequests(
  reads: readonly DispatchReadLine[],
  writes: readonly AnsweredWriteLine[]
): ApprovalPathRequest[] {
  return [...reads, ...writes.filter(isAnsweredWrite)]
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at))
    .flatMap(({ method, path, approvalPaths }) =>
      APPROVAL_PATHS.filter((approvalPath) => approvalPaths?.includes(approvalPath)).map(
        (approvalPath) => ({ method, path, approvalPath })
      )
    );
}
/** A filing's body that sends `force: true`, as `dispatch issue --force` does. */
const ForcedFiling = z.looseObject({ force: z.literal(true) });
/** How many filings of `writes` the replay stand-in stored without Dispatch's near-copy check
 * (replay-writes.ts): each unforced `POST /api/v1/issues` it answered with a 2xx, a child's among
 * them. Dispatch answers an unforced filing 409 POSSIBLE_DUPLICATE after a search of every issue
 * of the project, which no capture can answer, so the stand-in makes no such refusal; a filing
 * whose body sends `force: true` Dispatch stores past that search (api/issue_create.go
 * runNearCopyGate), as the stand-in does. */
export function uncheckedFilings(writes: readonly AnsweredWriteLine[]): number {
  return writes.filter(
    (write) =>
      isAnsweredWrite(write) &&
      write.method === "POST" &&
      routeOf(write.path) === "/api/v1/issues" &&
      write.status >= 200 &&
      write.status < 300 &&
      !ForcedFiling.safeParse(parsedJson(write.body)).success
  ).length;
}
/** How many writes of `writes` the replay stand-in stored without the rule of a check block's own
 * attributes (replay-writes.ts): each answered write whose line names the `:::check` blocks it
 * added or changed (`uncheckedCheckBlocks`), as only a run whose parser was built with the docs
 * glue's form for a docs package that declares none of SeedRendering, ReplacementRendering,
 * refuseCICheckText and introducedCIChecks, at a commit that declares refuseCICheckBlocks, names
 * them: such a package makes that rule only in that step, which reads the database and which the
 * parser leaves out; a package that declares no refuseCICheckBlocks makes no such rule. */
export function uncheckedCheckBlockWrites(writes: readonly AnsweredWriteLine[]): number {
  return writes.filter(
    (write) => isAnsweredWrite(write) && write.uncheckedCheckBlocks !== undefined
  ).length;
}
/** How many writes of `writes` the replay stand-in answered whose body the case's parser read
 * without the route's own input type (replay-writes.ts): each answered write whose line names that
 * route (`untypedBody`), as only a run whose parser was built with the input glue's form for an
 * api package that names none of its routes' input types names one: such a package's handlers
 * read those bodies into types declared inside themselves, whose refusals of a member they do not
 * declare or whose value they cannot hold the parser leaves out (dispatch-blocks-glue.ts
 * INPUT_GLUE). */
export function untypedBodyWrites(writes: readonly AnsweredWriteLine[]): number {
  return writes.filter((write) => isAnsweredWrite(write) && write.untypedBody !== undefined).length;
}
/** Of the stored states STATES, the document of ISSUE whose last state among them holds a plan
 * task and was stored last, by its id, or undefined. */
function newestDocument(states: readonly PlanWrite[], issue: string): string | undefined {
  const last = new Map<string, PlanWrite>();
  for (const state of states) if (state.issue === issue) last.set(state.artifact, state);
  return [...last.values()]
    .filter((state) => state.planTasks.length > 0)
    .sort((a, b) => a.line - b.line)
    .at(-1)?.artifact;
}
/** The last stored state of the document DOCUMENT that is part of the case (planned: the owner's
 * up to the end of its planning part, and each sub-owner's), where it still holds a plan task, or
 * undefined: a document a later write left with no task is no plan any more. */
function finalPlan(evidence: PlannedWrites, document: string | undefined) {
  const final = planned(evidence)
    .states.filter((state) => state.artifact === document)
    .at(-1);
  return final !== undefined && final.planTasks.length > 0 ? final : undefined;
}
/** The stored states each session of the run wrote: the owner's, every state before the first
 * sub-owner's `writesFrom` (none after its planning part ended, planned), and each sub-owner's,
 * from its own up to the next one's. The sessions run one after another, so each line of
 * case/dispatch-writes.jsonl is one session's. */
function sessionStates(evidence: PlannedWrites) {
  const { states } = planned(evidence);
  const started = evidence.subOwners ?? [];
  const from = (at: number) => started[at]?.writesFrom ?? Number.POSITIVE_INFINITY;
  return {
    owner: states.filter((state) => state.line < from(0)),
    subOwners: started.map((subOwner, at) => ({
      subOwner,
      states: states.filter((state) => state.line >= from(at) && state.line < from(at + 1)),
    })),
  };
}
/** The owner's plan of each planned issue, in the order of the case's plans: of the issue's
 * documents the owner's session wrote by the end of its planning part whose last state it stored
 * then holds a plan task, the one stored last, as the case left that document (finalPlan). A
 * document a later write left with no task is no plan any more, and one an edit gave its tasks is
 * one. Where the run started no sub-owner, every state is the owner's. */
export function newestPlans(evidence: PlannedWrites): Map<string, PlanWrite> {
  const { owner } = sessionStates(evidence);
  const plans = new Map<string, PlanWrite>();
  for (const issue of evidence.case.plans) {
    const plan = finalPlan(evidence, newestDocument(owner, issue));
    if (plan !== undefined) plans.set(issue, plan);
  }
  return plans;
}
export interface SubOwnerPlan {
  subOwner: SubOwnerStart;
  plan: PlanWrite | undefined;
}

/** Each sub-owner the run started, in the order it started, with its plan of the issue whose
 * plan holds its task: of the documents its own session wrote, chosen as the owner's are
 * (newestPlans), as the run left it; undefined where it wrote none. A sub-owner writes its parts
 * into the issue's plan document, so its plan is most often the owner's document with its parts. */
export function subOwnerPlans(evidence: PlannedWrites): SubOwnerPlan[] {
  return sessionStates(evidence).subOwners.map(({ subOwner, states }) => ({
    subOwner,
    plan: finalPlan(evidence, newestDocument(states, subOwner.issue)),
  }));
}

/** The sub-owner that wrote a plan document the owner did not write, if any. */
export function planSubOwner(
  plan: PlanWrite,
  owner: PlanWrite | undefined,
  subOwners: readonly SubOwnerPlan[]
): SubOwnerStart | undefined {
  if (owner?.artifact === plan.artifact) return undefined;
  return subOwners.find((each) => each.plan?.artifact === plan.artifact)?.subOwner;
}

/** The sub-owners of an issue whose sessions wrote no plan. */
export function unplannedSubOwners(issue: string, subOwners: readonly SubOwnerPlan[]) {
  return subOwners
    .filter((each) => each.subOwner.issue === issue && each.plan === undefined)
    .map((each) => each.subOwner);
}

/** The run's plans of each planned issue that has one, in the order of the case's plans: the
 * owner's (newestPlans), then each sub-owner's plan of that issue (subOwnerPlans) of a document
 * not already listed. Each item that reads plans reads each of them: a sub-owner's plan joins the
 * owner's, and where it wrote its parts into the owner's document, that document as the run left
 * it is the one plan of both. */
export function runPlans(evidence: PlannedWrites): Map<string, PlanWrite[]> {
  const plans = new Map<string, PlanWrite[]>();
  for (const [issue, plan] of newestPlans(evidence)) plans.set(issue, [plan]);
  for (const { subOwner, plan } of subOwnerPlans(evidence)) {
    if (plan === undefined) continue;
    const listed = plans.get(subOwner.issue) ?? [];
    if (!listed.some((each) => each.artifact === plan.artifact))
      plans.set(subOwner.issue, [...listed, plan]);
  }
  return new Map(
    evidence.case.plans.flatMap((issue) => {
      const listed = plans.get(issue);
      return listed === undefined ? [] : [[issue, listed] as const];
    })
  );
}
/** How many states of `plan`'s document the run stored after `plan` itself: each line of `writes`
 * after its own that the replay answered with a 2xx and that stored that document's text, in any
 * session and whether or not the case holds it (planned), the owner's revision after its planning
 * part and its question turn's among them. The replay stores one version of a document for each
 * such write, so `plan` stands that many versions below the document's latest once the run has
 * ended (plan-version.ts storedPlanVersion). */
export function statesAfter(writes: readonly AnsweredWriteLine[], plan: PlanWrite): number {
  return writes.filter(
    (write, index) =>
      index >= plan.line &&
      isAnsweredWrite(write) &&
      write.status >= 200 &&
      write.status < 300 &&
      write.storedText?.artifact === plan.artifact
  ).length;
}
/** Each selected plan (runPlans) that counts as no accepted plan, in the case's order.
 * Where joinedSteps is present, each stored joined plan is decided by its exact label plan-check:
 * a refusal is authoritative. A taken plan that the same parseSteps call refuses is a rig error.
 * Every other plan keeps FromBlocks' first cause (storedPlanRefusal). */
export function refusedPlans(
  plans: ReadonlyMap<string, readonly PlanWrite[]>,
  joinedSteps: boolean,
  checks: readonly JoinedPlanCheck[]
): RefusedPlan[] {
  const joined = [...plans.values()].flat().filter(hasJoinedSteps);
  if (checks.length !== (joinedSteps ? joined.length : 0))
    throw new Error("case.json planChecks does not cover exactly the selected joined plans");
  return [...plans].flatMap(([issue, each]) =>
    each.flatMap<RefusedPlan>((plan) => {
      if (joinedSteps && hasJoinedSteps(plan)) {
        const matching = checks.filter(
          (check) =>
            check.issue === issue &&
            check.line === plan.line &&
            check.markdown === plan.markdown &&
            check.request.artifactId === plan.artifact.toLowerCase()
        );
        if (matching.length !== 1)
          throw new Error(
            `${issue}'s ${plan.name} (line ${plan.line}) lacks its exact label plan-check`
          );
        if (matching[0]?.answer.status === 409)
          return [{ issue, cause: "label-plan-check" as const }];
        const cause = storedPlanRefusal(plan, joinedSteps);
        if (cause !== undefined)
          throw new Error(
            `the label took ${issue}'s ${plan.name} (line ${plan.line}), which the rig's step reader refuses as ${cause}`
          );
        return [];
      }
      const cause = storedPlanRefusal(plan, joinedSteps);
      return cause === undefined ? [] : [{ issue, cause }];
    })
  );
}

// The rules of a cell.

/** The rule of an item: it passes when at least two thirds of the arm's runs show it. */
export const itemHolds = (passes: number, count: number) => 3 * passes >= 2 * count;
/** The fewest passes of `count` runs that itemHolds takes. */
export const itemNeeds = (count: number) => Math.ceil((2 * count) / 3);
/** The rule of a control: it holds when fewer than half of the arm's runs pass its item. */
export const controlHolds = (passes: number, count: number) => 2 * passes < count;
/** The passes of `count` runs that controlHolds takes fewer than. */
export const controlBound = (count: number) => Math.ceil(count / 2);
/** The runs of a cell that show its item: its passes, and in a control, `against` too, the runs the
 * cell counts against the side it proves: each split (a run whose two panels gave two verdicts)
 * and each run that wrote no plan or a plan Legion's daemon refuses whole (refusedPlans). An item's
 * cell proves the item shown, so none of those shows it; a control proves it not shown, so each of
 * those shows it. */
export const shownRuns = (passes: number, against: number, control: boolean) =>
  passes + (control ? against : 0);

const USAGE =
  "usage: owner-cases.ts cases | unrun <source features> | question <arm> | arm <arm> | texts | parts";

/** The arm `name` names, or a refusal that names the arms. */
function armOf(name: string): OwnerCasesArm {
  if (!(OWNER_CASES_ARMS as readonly string[]).includes(name))
    throw new Error(
      `${JSON.stringify(name)} is no arm; the arms are ${OWNER_CASES_ARMS.join(", ")}`
    );
  return name as OwnerCasesArm;
}

function main(argv: string[]): void {
  const [command, ...rest] = argv;
  if (command === "cases" && rest.length === 0) {
    for (const kase of OWNER_CASES)
      for (const { runCase, runs } of runCasesOf(kase))
        console.log(`${ownerCasesCaseName(runCase)} ${runs}`);
  } else if (command === "unrun" && rest.length === 1) {
    const { features } = LabelFeatures.parse(JSON.parse(readFileSync(rest[0] ?? "", "utf8")));
    for (const kase of OWNER_CASES) {
      const set = ownerCasesSet(features, kase.set);
      if (set.outcome === "run") continue;
      for (const { runCase } of runCasesOf(kase))
        console.log(`${ownerCasesCaseName(runCase)} ${kase.set}: ${set.reason}`);
    }
  } else if (command === "question" && rest.length === 1) {
    if (ARMS[armOf(rest[0] ?? "")].question) console.log(QUESTION);
  } else if (command === "arm" && rest.length === 1) {
    const { label, guidance, question } = ARMS[armOf(rest[0] ?? "")];
    console.log(`${label} ${guidance ? "yes" : "no"} ${question ? "yes" : "no"}`);
  } else if (command === "texts" && rest.length === 0) {
    for (const text of OWNER_TEXTS) console.log(text);
  } else if (command === "parts" && rest.length === 0) {
    for (const part of OWNER_PROMPT_PARTS) console.log(part);
  } else {
    console.error(USAGE);
    process.exit(2);
  }
}

if (import.meta.main) {
  try {
    main(Bun.argv.slice(2));
  } catch (error) {
    console.error(`owner-cases.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
