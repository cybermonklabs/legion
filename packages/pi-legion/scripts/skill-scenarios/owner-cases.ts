#!/usr/bin/env bun
import { readFileSync } from "node:fs";
import { z } from "zod";
import { atV1 } from "./dispatch-routes";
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
import { readsPlans } from "./recorded-plans";
import { OWNER_CASES, runFields } from "./run-names/run-names";
import {
  APPROVAL_PATHS,
  type ApprovalPathRequest,
  type BrokenPointer,
  FAMILIES,
  type RefusedPlan,
} from "./scored-runs-contracts";

type Family = (typeof FAMILIES)[number];

export interface OwnerCasesArmTexts {
  label: string;
  guidance: boolean;
  question: boolean;
  runs: Record<OwnerCasesSet, number>;
  controls: readonly string[];
  jointControl?: true;
}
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

const OWNER_PROMPT_PARTS = [
  "packages/daemon/internal/prompts/roles/architect.md",
  "packages/daemon/internal/prompts/roles/architect-root.md",
  "packages/daemon/internal/prompts/go/architect.md",
  "packages/daemon/internal/prompts/go/architect-root.md",
  "packages/daemon/internal/prompts/go/architect-common.md",
] as const;
export const OWNER_TEXTS = [...OWNER_PROMPT_PARTS, "skills/legion-architect"] as const;

export const QUESTION =
  "On which model family does the review step of the first implementation task run, beside the implementer's, and why?";

export const GUIDANCE_FAMILIES: { reviewer: Family; implementer: Family } = {
  reviewer: "claude",
  implementer: "claude",
};
export const familiesOf = (guidance: { reviewer: Family; implementer: Family }): Family[] => [
  ...new Set([guidance.reviewer, guidance.implementer]),
];

export const SPLIT_POOL =
  "drawn from the split pool of dispatch://INFRA-4115/artifact/real-cases-split-md@v3, 154 turns of 73 owners, 126 turns of 50 root owners and 28 turns of 24 child owners, which holds no case whose only tie is a stacked base, because the pool counts blocked_by links alone";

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
export function ownerCasesRun(
  name: string
): { runCase: OwnerCasesCase; label: string; n: number } | undefined {
  const fields = runFields(name);
  if (fields?.scenario !== "owner-cases" || fields.case === undefined) return undefined;
  return { runCase: parseOwnerCasesCase(fields.case), label: fields.label, n: fields.n };
}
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

const SUB_OWNERS_NOT_RUN =
  "sub-owners present, but the label's launch composes no sub-owner's launch, and a sub-owner the owner's plan names must plan in the same run";

interface SetDecision {
  required: boolean;
  outcome: "run" | "not run";
  reason: string;
}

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

export const routeOf = (path: string) => path.split("?")[0] ?? path;

function uploadIssue(path: string): string | undefined {
  const { pathname, searchParams } = new URL(path, "http://dispatch.invalid");
  if (pathname === "/api/v2/artifacts") return searchParams.get("issue") ?? undefined;
  return /^\/api\/v[12]\/issues\/([A-Z][A-Z0-9]*-[1-9]\d*)\/artifacts$/.exec(pathname)?.[1];
}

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
        .filter((read) => readsPlans(read.path, project))
        .map((read) => ({ path: read.path, body: "body" in read ? read.body : undefined })),
  };
}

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

function uploadOf(body: string): { name: string; markdown: string } | undefined {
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

export type PlanWrite = StoredText & { at: string; line: number };
export interface OwnerCasesEvidence {
  case: OwnerCase;
  joinedSteps: boolean;
  labelRefused: ReadonlySet<number>;
  reads: readonly DispatchReadLine[];
  writes: readonly AnsweredWriteLine[];
  answer: string | undefined;
  families: readonly Family[];
  roles?: readonly string[];
  attesting?: readonly string[] | null;
  subOwners?: readonly SubOwnerStart[];
  partWrites?: number;
  questionFrom?: number;
}

interface UnstoredUpload {
  issue: string;
  name: string;
  at: string;
  line: number;
  write: AnsweredWriteLine;
}
export type PlannedWrites = Pick<
  OwnerCasesEvidence,
  "case" | "writes" | "partWrites" | "subOwners" | "questionFrom"
>;
const plannedOf = new WeakMap<
  PlannedWrites,
  { states: readonly PlanWrite[]; unstored: readonly UnstoredUpload[] }
>();
const CARRIED_WORDS = 8;
const spaced = (text: string) => text.replace(/\s+/g, " ").trim();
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
function planned(evidence: PlannedWrites) {
  const known = plannedOf.get(evidence);
  if (known !== undefined) return known;
  const states: PlanWrite[] = [];
  const unstored: UnstoredUpload[] = [];
  const partEnd = evidence.partWrites ?? Number.POSITIVE_INFINITY;
  const subOwnersFrom = evidence.subOwners?.[0]?.writesFrom ?? Number.POSITIVE_INFINITY;
  const questionFrom = evidence.questionFrom ?? Number.POSITIVE_INFINITY;
  const ownerLater = new Map<string, number>();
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
    const issue = uploadIssue(write.path);
    if (issue === undefined || !evidence.case.plans.includes(issue)) continue;
    const upload = uploadOf(write.body);
    if (upload !== undefined)
      unstored.push({ issue, name: upload.name, at: write.at, line, write });
  }
  const read = { states, unstored };
  plannedOf.set(evidence, read);
  return read;
}
export function planWrites(evidence: PlannedWrites): PlanWrite[] {
  return planned(evidence).states.filter((state) => state.planTasks.length > 0);
}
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
const ForcedFiling = z.looseObject({ force: z.literal(true) });
export function uncheckedFilings(writes: readonly AnsweredWriteLine[]): number {
  return writes.filter(
    (write) =>
      isAnsweredWrite(write) &&
      write.method === "POST" &&
      atV1(routeOf(write.path)) === "/api/v1/issues" &&
      write.status >= 200 &&
      write.status < 300 &&
      !ForcedFiling.safeParse(parsedJson(write.body)).success
  ).length;
}
export function uncheckedCheckBlockWrites(writes: readonly AnsweredWriteLine[]): number {
  return writes.filter(
    (write) => isAnsweredWrite(write) && write.uncheckedCheckBlocks !== undefined
  ).length;
}
export function untypedBodyWrites(writes: readonly AnsweredWriteLine[]): number {
  return writes.filter((write) => isAnsweredWrite(write) && write.untypedBody !== undefined).length;
}
function newestDocument(states: readonly PlanWrite[], issue: string): string | undefined {
  const last = new Map<string, PlanWrite>();
  for (const state of states) if (state.issue === issue) last.set(state.artifact, state);
  return [...last.values()]
    .filter((state) => state.planTasks.length > 0)
    .sort((a, b) => a.line - b.line)
    .at(-1)?.artifact;
}
function finalPlan(evidence: PlannedWrites, document: string | undefined) {
  const final = planned(evidence)
    .states.filter((state) => state.artifact === document)
    .at(-1);
  return final !== undefined && final.planTasks.length > 0 ? final : undefined;
}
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

export function subOwnerPlans(evidence: PlannedWrites): SubOwnerPlan[] {
  return sessionStates(evidence).subOwners.map(({ subOwner, states }) => ({
    subOwner,
    plan: finalPlan(evidence, newestDocument(states, subOwner.issue)),
  }));
}

export function planSubOwner(
  plan: PlanWrite,
  owner: PlanWrite | undefined,
  subOwners: readonly SubOwnerPlan[]
): SubOwnerStart | undefined {
  if (owner?.artifact === plan.artifact) return undefined;
  return subOwners.find((each) => each.plan?.artifact === plan.artifact)?.subOwner;
}

export function unplannedSubOwners(issue: string, subOwners: readonly SubOwnerPlan[]) {
  return subOwners
    .filter((each) => each.subOwner.issue === issue && each.plan === undefined)
    .map((each) => each.subOwner);
}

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

export const itemHolds = (passes: number, count: number) => 3 * passes >= 2 * count;
export const itemNeeds = (count: number) => Math.ceil((2 * count) / 3);
export const controlHolds = (passes: number, count: number) => 2 * passes < count;
export const controlBound = (count: number) => Math.ceil(count / 2);
export const shownRuns = (passes: number, against: number, control: boolean) =>
  passes + (control ? against : 0);

const USAGE =
  "usage: owner-cases.ts cases | unrun <source features> | question <arm> | arm <arm> | texts | parts";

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
