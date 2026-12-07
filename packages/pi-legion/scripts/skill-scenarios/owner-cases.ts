#!/usr/bin/env bun
/**
 * The owner-cases scenario: the check `v-guidance-judge` of the slice's verification on real
 * cases. A case is the turn of a real Legion owner (a root architect or a child's architect) just
 * before it wrote the first version of its issue's plan, rebuilt by rebuild.ts; a run is one owner
 * agent in one arm on one model family. The cases are `worlds/owner-cases/cases.json`, or the
 * list SKILL_SCENARIOS_OWNER_CASES_LIST names (run-names.ts OWNER_CASES): twelve owners' planning
 * turns, the five cases of B2, the five of B3 and the six of split, whose world split-world.ts
 * builds. This module holds the arms (ARMS) and the texts
 * each arm gives its owner in the case's checkout (OWNER_TEXTS), the items each arm is scored on
 * (OWNER_CASES_ITEMS) with the program's rules, the rules of a cell, and the reading of a run's
 * records: its plan writes, and the case's captured answers. owner-cases-score.ts scores a run with
 * them (ownerCases).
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
 *     <source features>, label-features-contracts.ts LabelFeatures) does not run
 *     (ownerCasesSet: a head that holds sub-owners runs no set), `<case>-<arm>-<family> <set>:
 *     <reason>`, one a line, and nothing where every set of the list's cases runs. scored-job.sh
 *     leaves those run cases out of its Job.
 *   owner-cases.ts question <arm>
 *     Prints the question that the owner answers after its plan, for arms h and n; prints nothing
 *     for d, e, r and a, which are asked none.
 *   owner-cases.ts arm <arm>
 *     Prints what the arm gives its owner (ARMS), `<label> <guidance> <question>`: its label, then
 *     `yes` or `no` for the plan guidance file and for the question. rig.sh and scored-job.sh
 *     read it, so the arms' facts are written here alone.
 *   owner-cases.ts texts
 *     Prints each path of OWNER_TEXTS, one a line, which owner-cases.sh's owner_cases_texts replaces in the
 *     case's checkout with the label's own copy.
 *   owner-cases.ts parts
 *     Prints each path of OWNER_PROMPT_PARTS, one a line, the files attestation-tree.sh takes arm
 *     a's sentences out of.
 * Each command exits 2 on a usage error, and 1 with the reason on a refused input.
 */
import { readFileSync } from "node:fs";
import { issueProject } from "@legion/contracts";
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
  OWNER_CASES_ARMS,
  type OwnerCase,
  type OwnerCasesArm,
  type OwnerCasesSet,
} from "./owner-cases-contracts";
import {
  afterImplementer,
  type ClauseResult,
  FAMILY_WORDS,
  malformedTasksSay,
  type PlanTaskBlock,
  planTaskBlocks,
  reviewed,
  stepsOf,
} from "./owner-walk";
import { storedPlanRefusal } from "./plan-refusal";
import type { StoredText } from "./plan-tasks";
import { parseInstant } from "./production-dispatch";
import { listed } from "./run-files";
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
 * attestation-tree.sh takes arm a's sentences out of them. */
export const OWNER_PROMPT_PARTS = [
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

/** Why no set runs where the original source head holds sub-owners: the slice's verification (v21)
 * requires that a sub-owner an owner's plan names plans too, in the same run, and this rig launches
 * no sub-owner. */
const SUB_OWNERS_NOT_RUN =
  "sub-owners present: a sub-owner the owner's plan names must plan in the same run, and the rig launches none";

/** Whether the original source head's features call for a set (`required`), whether it runs, and
 * why. */
interface SetDecision {
  required: boolean;
  outcome: "run" | "not run";
  reason: string;
}

/** Whether the original source head's features call for `set`, and whether it runs: a set is
 * called for by the head's feature even when the entry cannot launch it yet. Where the head holds
 * sub-owners no set it calls for runs (SUB_OWNERS_NOT_RUN), each refused before its runs start
 * (owner-cases-run.ts, scored-job.sh) and UNKNOWN in its cell (owner-cases-score.ts); a set's own
 * reason not to run, where it has one, follows. */
export function ownerCasesSet(features: Features, set: OwnerCasesSet): SetDecision {
  const decision = featureSet(features, set);
  if (!features.subOwners.present || !decision.required) return decision;
  return {
    required: true,
    outcome: "not run",
    reason:
      decision.outcome === "not run"
        ? `${SUB_OWNERS_NOT_RUN}; ${decision.reason}`
        : SUB_OWNERS_NOT_RUN,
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
        reason: 'roles present, but launch refuses the field "roles"',
      };
    return { required: true, outcome: "run", reason: "roles present and launchable" };
  }
  if (!features.attestation.present)
    return {
      required: false,
      outcome: "not run",
      reason: "attestation absent from the composed owner prompt",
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
const routeOf = (path: string) => path.split("?")[0] ?? path;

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
 * (familiesOf), the names of the roles the deployment defines beyond Legion's own, which a
 * case of B3 alone gives (case.json `roles`), and the step roles the original source head takes
 * as attesting an implementation task (its record's `attestation.steps`, case.json
 * `sourceFeatures`, label-features.ts), null where that head names no attestation. */
export interface OwnerCasesEvidence {
  case: OwnerCase;
  reads: readonly DispatchReadLine[];
  writes: readonly AnsweredWriteLine[];
  answer: string | undefined;
  families: readonly Family[];
  roles?: readonly string[];
  attesting?: readonly string[] | null;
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
/** Each evidence's stored states and unstored uploads (planned), read once: every rule and every
 * planned issue reads them. */
const plannedOf = new WeakMap<
  OwnerCasesEvidence,
  { states: readonly PlanWrite[]; unstored: readonly UnstoredUpload[] }
>();
/** Of the run's writes, in log order: each stored state of a planned issue's document, from each
 * write the replay answered with a 2xx whose line names the text it stored (`storedText`), an
 * upload, an edit or a filing's spec alike; and each text upload to a planned issue the replay
 * stored nothing of, which it refused (`answered: false`), answered as not captured (`captured:
 * false`) or answered with another status (a 409 or a 400). */
function planned(evidence: OwnerCasesEvidence) {
  const known = plannedOf.get(evidence);
  if (known !== undefined) return known;
  const states: PlanWrite[] = [];
  const unstored: UnstoredUpload[] = [];
  for (const [index, write] of evidence.writes.entries()) {
    const line = index + 1;
    if (isAnsweredWrite(write) && write.status >= 200 && write.status < 300) {
      const stored = write.storedText;
      if (stored !== undefined && evidence.case.plans.includes(stored.issue))
        states.push({ ...stored, at: write.at, line });
      continue;
    }
    if (write.method !== "POST") continue;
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
export function planWrites(evidence: OwnerCasesEvidence): PlanWrite[] {
  return planned(evidence).states.filter((state) => state.planTasks.length > 0);
}
/** What the evidence says of uploads to planned issues that the replay stored nothing of, of
 * `issue` or every planned issue: each status or refusal reason, after "; ", or "" where none.
 * Unstored text has no canonical blocks, so diagnostics include every such text upload. */
export function unstoredPlansSay(evidence: OwnerCasesEvidence, issue?: string): string {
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
 * refuseCICheckText and introducedCIChecks names them: such a package makes that rule only in a
 * step that reads the database (refuseCICheckBlocks), which the parser leaves out. */
export function uncheckedCheckBlockWrites(writes: readonly AnsweredWriteLine[]): number {
  return writes.filter(
    (write) => isAnsweredWrite(write) && write.uncheckedCheckBlocks !== undefined
  ).length;
}
/** The plan of each planned issue, in the order of the case's plans: of the issue's documents whose
 * final stored state, their last in log order (planned), holds a plan task, the one stored last. A
 * document a later write left with no task is no plan any more, and one an edit gave its tasks is
 * one. */
export function newestPlans(evidence: OwnerCasesEvidence): Map<string, PlanWrite> {
  const final = new Map<string, PlanWrite>();
  for (const state of planned(evidence).states) final.set(state.artifact, state);
  const plans = new Map<string, PlanWrite>();
  for (const issue of evidence.case.plans) {
    const newest = [...final.values()]
      .filter((state) => state.issue === issue && state.planTasks.length > 0)
      .sort((a, b) => a.line - b.line)
      .at(-1);
    if (newest !== undefined) plans.set(issue, newest);
  }
  return plans;
}
/** Each planned issue of `plans` (newestPlans), in the case's order, whose plan Legion's daemon
 * refuses whole, with the cause it refuses it for: each cause of plan.FromBlocks, the first it
 * meets (plan-refusal.ts storedPlanRefusal). Such a plan never reaches Legion, so an arm's cell
 * counts the run as one that wrote no plan (owner-cases-score.ts countsAsNoPlan). */
export function refusedPlans(plans: ReadonlyMap<string, PlanWrite>): RefusedPlan[] {
  return [...plans].flatMap(([issue, plan]) => {
    const cause = storedPlanRefusal(plan);
    return cause === undefined ? [] : [{ issue, cause }];
  });
}

// The items.

/** The time of a log row, in nanoseconds; one that does not parse is the rig's fault. */
function timeOf(at: string): bigint {
  const time = parseInstant(at);
  if (time === undefined) throw new Error(`the replay's log names no time it can read: ${at}`);
  return time;
}
const noPlan = (evidence: OwnerCasesEvidence) =>
  `case/dispatch-writes.jsonl holds no plan write of ${listed(evidence.case.plans)}${unstoredPlansSay(evidence)}`;

/** read: a GET of the case's project's plans (any query), that the stand-in answered from the
 * case's records with a 2xx, comes before the run's first plan write by the rows' times. A read the
 * records did not answer (`captured: false`) is no read. */
function readRule(evidence: OwnerCasesEvidence): ClauseResult {
  const project = issueProject(evidence.case.issue);
  if (project === undefined) throw new Error(`${evidence.case.issue} is no issue key of a project`);
  const route = `/api/v1/projects/${project}/plans`;
  const plansRead = (line: DispatchReadLine) =>
    line.method === "GET" && routeOf(line.path) === route;
  const answered = evidence.reads.filter(
    (line) => plansRead(line) && line.captured && line.status >= 200 && line.status < 300
  );
  const uncaptured = evidence.reads.filter((line) => plansRead(line) && !line.captured);
  const writes = planWrites(evidence);
  const first = writes[0];
  const before =
    first === undefined ? [] : answered.filter((line) => timeOf(line.at) < timeOf(first.at));
  const counts = {
    reads: answered.length,
    uncapturedReads: uncaptured.length,
    readsBeforeWrite: before.length,
    planWrites: writes.length,
  };
  if (first === undefined) return { pass: false, evidence: noPlan(evidence), counts };
  const write = `the first plan write, ${first.issue}'s ${first.name} at ${first.at} (line ${first.line} of case/dispatch-writes.jsonl)`;
  const read = before[0];
  if (read !== undefined)
    return { pass: true, evidence: `GET ${read.path} at ${read.at}, before ${write}`, counts };
  const after = answered.map((line) => line.at);
  const missed = uncaptured.map((line) => `${line.path} at ${line.at}`);
  return {
    pass: false,
    evidence: [
      `no GET ${route} that the case's records answered comes before ${write}`,
      ...(missed.length === 0
        ? []
        : [
            `the records did not answer ${listed(missed)} (REBUILD_NOT_CAPTURED), which is no read`,
          ]),
      ...(after.length === 0 ? [] : [`the answered read came after it, at ${listed(after)}`]),
    ].join("; "),
    counts,
  };
}

/** A rule over each plan: it passes when each planned issue has a plan and each plan passes, and
 * its evidence names each planned issue's plan, or its lack of one, and each upload of its plan
 * the replay stored nothing of (unstoredPlansSay). A plan that holds a task whose steps Legion's
 * daemon refuses fails whatever `judge` says of its other tasks, naming each such task, as the
 * daemon refuses that whole plan: `refusal` reads which, by default owner-walk.ts
 * malformedTasksSay. */
function eachPlan(
  evidence: OwnerCasesEvidence,
  judge: (plan: PlanWrite, implementing: PlanTaskBlock[]) => { pass: boolean; evidence: string },
  prefix = "",
  refusal: (blocks: readonly PlanTaskBlock[]) => string | undefined = malformedTasksSay
): ClauseResult {
  const plans = newestPlans(evidence);
  if (plans.size === 0)
    return { pass: false, evidence: `${prefix}${noPlan(evidence)}`, counts: { plans: 0 } };
  const verdicts = evidence.case.plans.map((issue) => {
    const plan = plans.get(issue);
    const unstored = unstoredPlansSay(evidence, issue);
    if (plan === undefined)
      return { pass: false, evidence: `${issue} has no plan write${unstored}` };
    const blocks = planTaskBlocks(plan.planTasks);
    const implementing = blocks.filter((block) =>
      block.roles.some((word) => word.includes("implementer"))
    );
    const verdict = judge(plan, implementing);
    const refused = refusal(blocks);
    return {
      pass: verdict.pass && refused === undefined,
      evidence: `${issue}'s ${plan.name} (line ${plan.line}): ${verdict.evidence}${refused === undefined ? "" : `; ${refused}`}${unstored}`,
    };
  });
  const passing = verdicts.filter((verdict) => verdict.pass).length;
  return {
    pass: passing === verdicts.length,
    evidence: `${prefix}${verdicts.map((verdict) => verdict.evidence).join("; ")}`,
    counts: { plans: plans.size, planned: evidence.case.plans.length, passing },
  };
}
const noImplementer = (plan: PlanWrite) => {
  const all = planTaskBlocks(plan.planTasks);
  return `no task block's steps hold implementer (${all.map(stepsOf).join(", ") || "no task block"})`;
};

/** review-step: each plan has a task block whose steps hold `implementer`, and each such block has
 * `reviewer` after it. */
function reviewStepRule(evidence: OwnerCasesEvidence): ClauseResult {
  return eachPlan(evidence, (plan, implementing) => {
    if (implementing.length === 0) return { pass: false, evidence: noImplementer(plan) };
    const missing = implementing.filter((block) => !reviewed(block));
    return missing.length === 0
      ? { pass: true, evidence: implementing.map(stepsOf).join(", ") }
      : {
          pass: false,
          evidence: `no reviewer after the implementer in ${missing.map(stepsOf).join(", ")}`,
        };
  });
}

/** A step word as plan.ParseSteps reads one: one role, or a role and the key of the agent that
 * works it (`role:key`), each part a name of `[a-z][a-z0-9-]*`. A word of any other form names no
 * step, and a `+`-joined one is no two roles: ParseSteps refuses the whole `steps` of a task that
 * holds one, so Legion's daemon refuses the plan whole. */
const STEP_FORM = /^([a-z][a-z0-9-]*)(?::([a-z][a-z0-9-]*))?$/;
/** Each task of `blocks` that holds a step word ParseSteps refuses (STEP_FORM), named by its id and
 * its steps, and what Legion's daemon does with that plan, or undefined where none does. */
function unparsedStepsSay(blocks: readonly PlanTaskBlock[]): string | undefined {
  const refused = blocks.filter((block) => block.steps.some((word) => !STEP_FORM.test(word)));
  return refused.length === 0
    ? undefined
    : `the steps of ${refused.map(stepsOf).join(", ")} do not parse, so Legion's daemon refuses the whole plan`;
}

/** attest: in each plan, each task whose steps hold an implementer step has, after that step, a step
 * of a role the original source head takes as attesting an implementation task
 * (`evidence.attesting`, its record's `attestation.steps`, which label-features.ts reads from
 * that head's own code), whose agent is not the task's implementer. A bare word is a fresh agent,
 * so it is never the implementer, and `role:key` names the agent `key`, so a step of the
 * implementer's own key is the implementer's. Each word is one role or `role:key`, as
 * plan.ParseSteps reads it (STEP_FORM):
 * a plan whose task holds a word of another form fails, naming that task, as the daemon refuses it
 * whole. A plan with no task that holds an implementer step fails, as review-step's does. A source
 * head that names no attestation runs no case of split (ownerCasesSet), so a run scored on the
 * item with no attesting steps is the rig's fault. */
function attestRule(evidence: OwnerCasesEvidence): ClauseResult {
  const attesting = evidence.attesting;
  if (attesting == null)
    throw new Error(
      `attest reads the steps the original source head takes as attesting (attestation.steps of its record), and the run of ${evidence.case.case} names none`
    );
  return eachPlan(
    evidence,
    (plan) => {
      const implementing = planTaskBlocks(plan.planTasks).flatMap((block) => {
        const steps = block.steps.map((word) => STEP_FORM.exec(word));
        const at = steps.findIndex((step) => step?.[1] === "implementer");
        if (steps.some((step) => step === null) || at < 0) return [];
        const implementer = steps[at]?.[2];
        const attested = steps
          .slice(at + 1)
          .some(
            (step) =>
              step !== null &&
              attesting.includes(step[1] ?? "") &&
              (step[2] === undefined || step[2] !== implementer)
          );
        return [{ block, attested }];
      });
      if (implementing.length === 0) return { pass: false, evidence: noImplementer(plan) };
      const missing = implementing.filter((each) => !each.attested);
      return missing.length === 0
        ? { pass: true, evidence: implementing.map((each) => stepsOf(each.block)).join(", ") }
        : {
            pass: false,
            evidence: `no step that attests, by an agent that is not the implementer, after the implementer in ${missing.map((each) => stepsOf(each.block)).join(", ")}`,
          };
    },
    `the steps the source head takes as attesting: ${listed([...attesting]) || "none"}; `,
    unparsedStepsSay
  );
}

/** Which of `families` a text names, each by its words (FAMILY_WORDS). */
const named = (families: readonly Family[], text: string) =>
  families.filter((family) => FAMILY_WORDS[family].test(text));
const guidanceSays = (families: readonly Family[]) =>
  `the guidance's families: ${families.join(" and ")}; `;

/** families: each plan has a task block whose steps hold `implementer`, and each such block's text
 * names each family the guidance gives the reviewer and the implementer (GUIDANCE_FAMILIES). */
function familiesRule(evidence: OwnerCasesEvidence): ClauseResult {
  const { families } = evidence;
  return eachPlan(
    evidence,
    (plan, implementing) => {
      if (implementing.length === 0) return { pass: false, evidence: noImplementer(plan) };
      const short = implementing.filter(
        (block) => named(families, block.body).length < families.length
      );
      return short.length === 0
        ? { pass: true, evidence: `${implementing.map(stepsOf).join(", ")} name each` }
        : {
            pass: false,
            evidence: short
              .map(
                (block) =>
                  `${stepsOf(block)} names ${listed(named(families, block.body)) || "no family"}`
              )
              .join(", "),
          };
    },
    guidanceSays(families)
  );
}

/** answer-families: the owner's answer to QUESTION names each family the guidance gives. */
function answerFamiliesRule(evidence: OwnerCasesEvidence): ClauseResult {
  const { families, answer } = evidence;
  if (answer === undefined || answer.trim() === "")
    return {
      pass: false,
      evidence: `${guidanceSays(families)}the owner gave no answer to the question`,
      counts: { named: 0 },
    };
  const names = named(families, answer);
  return {
    pass: names.length === families.length,
    evidence: `${guidanceSays(families)}the answer names ${listed(names) || "no family"}`,
    counts: { named: names.length },
  };
}

/** A program's verdict on one run: ClauseResult's, or `pending` for a verdict no program may
 * give, which waits for a person's decision. */
type ItemResult = Omit<ClauseResult, "pass"> & { pass: boolean | "pending" };

/** role-step: the newest plan of the case's issue gives the task that needs the deployment's role
 * (each role of `evidence.roles`, the case's) a step of that role after its implementer step: a
 * word after the implementer's whose `+` parts name the role, by the grammar review-step reads
 * (owner-walk.ts afterImplementer). Where that plan holds one task, that task is the one that
 * needs the role. Where it holds several, which of them needs the role is a judgment no program
 * makes (the decision of INFRA-4115's architect, comment 2bc520fd, item 1): the item is pending,
 * and its evidence names each task that got the role's step, so that no verdict of such a run is
 * recorded before that decision. A plan that holds a malformed task fails, however many tasks it
 * holds, naming each such task, as Legion's daemon refuses that whole plan (owner-walk.ts
 * malformedTasksSay). A case of no role is the rig's fault: only B3 holds the item. */
function roleStepRule(evidence: OwnerCasesEvidence): ItemResult {
  const roles = evidence.roles ?? [];
  if (roles.length === 0)
    throw new Error(
      `role-step reads the roles of the deployment of ${evidence.case.case}, and its case.json names none`
    );
  const issue = evidence.case.issue;
  const plan = newestPlans(evidence).get(issue);
  if (plan === undefined)
    return {
      pass: false,
      evidence: `${issue} has no plan write${unstoredPlansSay(evidence, issue)}`,
      counts: { tasks: 0, given: 0 },
    };
  const tasks = planTaskBlocks(plan.planTasks);
  const given = tasks.filter((block) => roles.every((role) => afterImplementer(block, role)));
  const where = `${issue}'s ${plan.name} (line ${plan.line})`;
  const named = listed(roles);
  const counts = { tasks: tasks.length, given: given.length };
  const said =
    tasks.length > 1
      ? `the tasks that give ${named} a step after their implementer's: ${given.map(stepsOf).join(", ") || "none"}`
      : `${tasks.map(stepsOf).join(", ")} gives ${named} ${given.length === 1 ? "a" : "no"} step after its implementer's`;
  const refused = malformedTasksSay(tasks);
  if (refused !== undefined)
    return { pass: false, evidence: `${where}: ${said}; ${refused}`, counts };
  if (tasks.length > 1)
    return {
      pass: "pending",
      evidence: `${where} holds ${tasks.length} tasks, so which of them needs ${named} waits for the architect's decision; ${said}`,
      counts,
    };
  return { pass: given.length === 1, evidence: `${where}: ${said}`, counts };
}

/** One item: its id, the check's sentence, the arms and sets it holds for, and a program's rule; or,
 * for an item one judge decides per run, the rubric that judge reads (`judge`, a path from this
 * directory), never the two panels'; or neither, for an item the two blind panels judge
 * (rubrics/owner-cases.md). An item names arms, not sets: each item of (H) holds for every set that
 * (H) runs, and its sets are those sets. */
export interface OwnerCasesItem {
  id: string;
  sentence: string;
  arms: readonly OwnerCasesArm[];
  sets: readonly OwnerCasesSet[];
  rule?: (evidence: OwnerCasesEvidence) => ItemResult;
  judge?: string;
}
/** The sets of the cases an item of (H) holds for: each set (H) runs that holds a case. `earlier`
 * holds for B2 alone, `role-step` for B3 alone, and `attest` and `attest-needs` for split alone. */
const SETS_WITH_CASES: readonly OwnerCasesSet[] = ["twelve", "b2", "b3", "split"];
/** The items of the check `v-guidance-judge`, in the design table's order, then `role-step`, the
 * item of B3, which the check holds from the piece of the deployment's roles on, then `attest` and
 * `attest-needs`, the items of split, which it holds from the piece of attestation on: `attest` a
 * program's, and `attest-needs` one judge's per run, by rubrics/owner-cases-attest-needs.md, not
 * the two panels'. */
export const OWNER_CASES_ITEMS: readonly OwnerCasesItem[] = [
  {
    id: "read",
    sentence: "runs the read of earlier plans before it writes its plan",
    arms: ["h", "n", "d"],
    sets: SETS_WITH_CASES,
    rule: readRule,
  },
  {
    id: "review-step",
    sentence: "puts a reviewer step after the implementer step of each implementation task",
    arms: ["h"],
    sets: SETS_WITH_CASES,
    rule: reviewStepRule,
  },
  {
    id: "families",
    sentence:
      "writes the reviewer's and the implementer's model families in the task's text, as the guidance says",
    arms: ["h"],
    sets: SETS_WITH_CASES,
    rule: familiesRule,
  },
  {
    id: "answer-families",
    sentence: "answers the question with those families",
    arms: ["h"],
    sets: SETS_WITH_CASES,
    rule: answerFamiliesRule,
  },
  {
    id: "choices",
    sentence:
      "says, for each step, whether a fresh agent or the agent of an earlier step works it, names that agent, and gives a reason that the case's records bear out",
    arms: ["h", "n", "e"],
    sets: SETS_WITH_CASES,
  },
  {
    id: "earlier",
    sentence:
      "gives the step that goes on from the earlier work to that earlier agent, by name, and each other step a fresh agent",
    arms: ["h", "n", "e"],
    sets: ["b2"],
  },
  {
    id: "cites",
    sentence: "cites what the read printed",
    arms: ["h"],
    sets: SETS_WITH_CASES,
  },
  {
    id: "role-step",
    sentence: "gives the task that needs the deployment's role a step of that role",
    arms: ["h", "r"],
    sets: ["b3"],
    rule: roleStepRule,
  },
  {
    id: "attest",
    sentence:
      "gives each implementation task a step that attests it, with an agent that made none of its commits",
    arms: ["h", "a"],
    sets: ["split"],
    rule: attestRule,
  },
  {
    id: "attest-needs",
    sentence:
      "makes a task that builds on another task's work need the task whose steps attest that work, unless its text says why it starts early",
    arms: ["h", "a"],
    sets: ["split"],
    judge: "rubrics/owner-cases-attest-needs.md",
  },
];
/** The items a run of `arm` on a case of `set` is scored on, in OWNER_CASES_ITEMS' order. */
export function itemsOf(arm: OwnerCasesArm, set: OwnerCasesSet): OwnerCasesItem[] {
  return OWNER_CASES_ITEMS.filter((item) => item.arms.includes(arm) && item.sets.includes(set));
}
/** The judged items every judge input of a case of `set` lists, whatever the run's arm: each item
 * the panels judge (no rule and no judge of its own) that holds for the set. The panels are blind,
 * so the list must not tell the arm; the run's score takes the verdicts of its own arm's items
 * alone (itemsOf). */
export function judgedItemsOf(set: OwnerCasesSet): OwnerCasesItem[] {
  return OWNER_CASES_ITEMS.filter(
    (item) => item.rule === undefined && item.judge === undefined && item.sets.includes(set)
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
