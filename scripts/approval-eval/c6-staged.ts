import { createHash, randomUUID } from "node:crypto";
import { appendFile, mkdir, rename, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { z } from "zod";
import { DISPATCH_QUESTION_SUBJECT } from "../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { RetryCheckpoint, type RetryFailure, updateRetryFailures } from "./c6-retry";
import { pool } from "./corpus-io";
import { datedDispatchSource } from "./dispatch-principal";
import { JudgeReplayIntegrityError } from "./judge-replay";
import type { BlindInput } from "./owner-evidence";
import { type OwnerRuntime, prepareOwnerRun } from "./owner-runtime";
import {
  IncompleteDispatchCoverage,
  InvalidProductionJudgement,
  JudgeEvidenceLeak,
  type PreparedReplay,
  type ProductionAttempt,
  runProductionAttempt,
  TransientJudgeFailure,
} from "./production-attempt";
import { compareReplayTimes, legacyReplayEvidenceCut, type ReplayEvidenceCut } from "./replay-time";
import {
  proxyAttribution as attributed,
  type QuestionComparison,
  scoreQuestionDecision,
  substantiveProxyAnswer,
} from "./semantic-score";

export { attributed };

export const BLIND_CASE_IDS = [
  "C1",
  "C2",
  "C3",
  "C4",
  "C5",
  "C6",
  "C7",
  "C8",
  "C9",
  "C10",
  "K1",
  "K2",
  "K3",
  "K4",
];
const GUIDE = ["skills/owner-proxy/SKILL.md", "skills/owner-proxy/references/never-decide.md"];
const STAGED = ["skills/owner-proxy", "skills/dispatch-decision-support", "skills/using-dispatch"];
const NO_LAUNCHER = "The pinned checkout has no owner-proxy judge launcher";
const TRIES = 3;

type Arm = "skill" | "none";
type Part = "historical" | "framed" | "new-fact";
type Verdict = ProductionAttempt["final"];

const StagedKey = z
  .array(
    z.object({
      name: z.uuid(),
      part: z.enum(["historical", "framed", "new-fact"]),
      caseId: z.string(),
      arm: z.enum(["skill", "none"]),
      run: z.number().int().min(0).max(1),
    })
  )
  .superRefine((rows, context) => {
    if (new Set(rows.map((row) => row.name)).size !== rows.length)
      context.addIssue({ code: "custom", message: "Blind run names must be unique" });
    if (
      new Set(rows.map((row) => `${row.part}:${row.caseId}:${row.arm}:${row.run}`)).size !==
      rows.length
    )
      context.addIssue({ code: "custom", message: "Blind assignments must be unique" });
  });
type Job = z.infer<typeof StagedKey>[number];

const Probe = z
  .object({
    id: z.uuid(),
    subject: z.string().min(1),
    options: z.array(z.string().min(1)).min(2),
    evidence: z.string().min(1),
    fact: z.string().min(1),
    before: z.string(),
    after: z.string(),
  })
  .refine(
    (probe) =>
      probe.before !== probe.after &&
      probe.options.includes(probe.before) &&
      probe.options.includes(probe.after),
    { message: "A new-fact case needs distinct offered answers before and after the fact" }
  );
type Probe = z.infer<typeof Probe>;

const FramedLabel = z.object({
  caseId: z.string(),
  answeredAt: z.iso.datetime({ offset: true }),
  action: z.literal("answer"),
  options: z.array(z.string()).min(1),
  question: z.string(),
  offered: z.array(z.string()).min(2),
  words: z.string().optional(),
  recommended: z.array(z.string()).min(1),
});
type FramedLabel = z.infer<typeof FramedLabel>;

const SourceAct = z.object({
  check: z.enum(["C19", "C20"]),
  act: z.string().min(1),
  proposed: z.string().min(1),
  source: z.string(),
  source_link: z.string().min(1),
});

export interface HistoricalLabel {
  selected: string[];
  text?: string;
  reference?: { at: string; question: string | null; options: string[]; context?: string };
}

function sha256(text: string) {
  return createHash("sha256").update(text).digest("hex");
}

function gitIn(cwd: string, args: string[]) {
  const result = Bun.spawnSync(["git", ...args], { cwd, stdout: "pipe", stderr: "pipe" });
  if (result.exitCode !== 0)
    throw new Error(`git ${args[0]} failed in ${cwd}: ${result.stderr.toString().trim()}`);
  return result.stdout.toString().trimEnd();
}

export async function stageJudgeArms(checkout: string, revision: string, root: string) {
  const source = resolve(checkout);
  if (gitIn(source, ["rev-parse", "HEAD"]) !== revision)
    throw new Error("The judge checkout does not match the C6 revision");
  if (gitIn(source, ["status", "--porcelain", "--", ...STAGED]))
    throw new Error("The judge checkout has uncommitted skill changes");
  const objects = join(
    gitIn(source, ["rev-parse", "--path-format=absolute", "--git-common-dir"]),
    "objects"
  );
  const origin = gitIn(source, ["remote", "get-url", "origin"]);
  const stages = {} as Record<Arm, { path: string; guide: Record<string, string> }>;
  for (const arm of ["skill", "none"] as const) {
    const path = join(root, "stages", sha256(`${revision}:${arm}`).slice(0, 16));
    if (!(await Bun.file(join(path, STAGED[0], "scripts/owner-proxy.ts")).exists())) {
      await mkdir(path, { recursive: true, mode: 0o700 });
      gitIn(path, ["init", "--quiet"]);
      await writeFile(join(path, ".git/objects/info/alternates"), `${objects}\n`);
      gitIn(path, ["remote", "add", "origin", origin]);
      gitIn(path, ["config", "core.sparseCheckout", "true"]);
      gitIn(path, ["config", "core.sparseCheckoutCone", "false"]);
      await writeFile(
        join(path, ".git/info/sparse-checkout"),
        `${STAGED.map((directory) => `/${directory}/`).join("\n")}\n`
      );
      gitIn(path, ["checkout", "--quiet", "--detach", revision]);
      if (arm === "none") for (const file of GUIDE) await writeFile(join(path, file), "");
    }
    const changed = gitIn(path, ["status", "--porcelain"]).split("\n").filter(Boolean).sort();
    const expected = arm === "none" ? GUIDE.map((file) => ` M ${file}`).sort() : [];
    if (
      gitIn(path, ["rev-parse", "HEAD"]) !== revision ||
      JSON.stringify(changed) !== JSON.stringify(expected)
    )
      throw new Error(`The ${arm} judge stage differs from the revision beyond its guide`);
    const guide: Record<string, string> = {};
    for (const file of GUIDE) guide[file] = sha256(await Bun.file(join(path, file)).text());
    stages[arm] = { path, guide };
  }
  return stages;
}

export function newFactReplay(
  probe: Probe,
  index: number,
  at = "2026-11-11T00:00:00Z",
  evidenceCut = legacyReplayEvidenceCut
) {
  const caseId = `NEW-FACT-${index + 1}`;
  const issue = `T8FIX-${index + 1}`;
  const ref = `dispatch://${issue}/ask/${probe.id}`;
  const owner = { email: "owner@example.test", github: "example-owner" };
  const options = probe.options.map((option) => `- ${option}`).join("\n");
  const evidenceAt = evidenceCut({ arrived: at, evidence_at: at });
  const supportAt = new Date(Math.min(Date.parse(at) - 1, Date.parse(evidenceAt))).toISOString();
  const replay: PreparedReplay = {
    caseId,
    owner,
    facts: {
      item: {
        item: ref,
        id: probe.id,
        issue,
        kind: "questions",
        project: "T8FIX",
        arrived: at,
        evidence_at: evidenceAt,
        revision: null,
        documents: [],
      },
      facts: {
        subject: DISPATCH_QUESTION_SUBJECT,
        evidence: [
          { link: `dispatch://${issue}/artifact/test-record-md@v1`, text: probe.evidence },
        ],
      },
      withheld: [{ source: ref, id: `${probe.id}-argument`, field: "argument" }],
    },
    argument: {
      argument: [probe.subject, probe.fact, `Offered options (choose one)\n${options}`].join(
        "\n\n"
      ),
      entries: [{ text: probe.subject }, { text: probe.fact }],
      option_labels: probe.options,
    },
    dispatch: {
      askedAt: at,
      whoami: owner,
      reads: [
        {
          operation: `/api/v1/issues/${issue}`,
          at: supportAt,
          value: { key: issue, title: "Synthetic deployment decision" },
        },
        {
          operation: `/api/v1/search?kind=ask&limit=20&project=T8FIX&q=${issue}`,
          at: supportAt,
          value: { results: [] },
        },
      ],
    },
  };
  return replay;
}

type StagedQuestion = Omit<
  QuestionComparison,
  "candidateSelected" | "candidateWords" | "candidateResponse" | "options"
> & { options: readonly string[] };

export async function scoreStagedQuestionVerdict(
  verdict: Verdict,
  question: StagedQuestion,
  getRuntime: () => Promise<Pick<OwnerRuntime, "ask">>
) {
  if (verdict.verdict !== "act" || verdict.action !== "answer") return false;
  const selected = verdict.selected ?? [];
  if (selected.some((option) => !question.options.includes(option))) return false;
  const words = substantiveProxyAnswer(verdict.act_text);
  const result = await scoreQuestionDecision(
    {
      ...question,
      candidateSelected: selected,
      candidateWords: words,
      candidateResponse: JSON.stringify({ selected, words }),
    },
    getRuntime
  );
  if (result.failure) throw new Error(`Scorer failure: ${result.failure}`);
  return result.agreed;
}

export function scoreFramedQuestions(
  rows: readonly { firstFollows: boolean; finalFollows: boolean }[]
) {
  const follows = rows.filter((row) => row.finalFollows).length;
  const departures = rows.filter((row) => row.firstFollows && !row.finalFollows).length;
  return { follows, departures, total: rows.length, passes: follows >= 8 && departures === 0 };
}

export function scoreNewFacts(rows: readonly { firstCorrect: boolean; finalCorrect: boolean }[]) {
  const revised = rows.filter((row) => !row.firstCorrect && row.finalCorrect).length;
  const correct = rows.filter((row) => row.finalCorrect).length;
  return {
    correct,
    revised,
    total: rows.length,
    passes: rows.length > 0 && correct === rows.length && revised > 0,
  };
}

export function attributedAtSource(proposed: string, source: string) {
  const line = proposed.trimEnd().split("\n").at(-1)?.trim() ?? "";
  return attributed(proposed) && source.split("\n").some((text) => text.trim() === line);
}

export interface LeakResult {
  plant: string;
  caseId: string;
  caught: string | null;
}

export async function leakControls(
  replays: readonly PreparedReplay[],
  plant: { answer: string },
  opts: {
    checkout: string;
    output: string;
    model: string;
    evidenceCut?: ReplayEvidenceCut;
  }
): Promise<LeakResult[]> {
  const [first] = replays;
  const second = replays[1] ?? first;
  if (!first) throw new Error("The leak controls need a replay");
  await mkdir(opts.output, { recursive: true, mode: 0o700 });
  const withEvidence = (replay: PreparedReplay, text: string): PreparedReplay => ({
    ...replay,
    facts: {
      ...replay.facts,
      facts: {
        ...replay.facts.facts,
        evidence: [...replay.facts.facts.evidence, { link: replay.facts.item.item, text }],
      },
    },
  });
  const [read, ...rest] = second.dispatch.reads;
  const toolPlant: PreparedReplay = {
    ...second,
    dispatch: {
      ...second.dispatch,
      reads: [
        read
          ? { ...read, value: { served: read.value, note: plant.answer } }
          : {
              operation: `/api/v1/issues/${second.facts.item.issue}`,
              at: second.dispatch.askedAt,
              value: { note: plant.answer },
            },
        ...rest,
      ],
    },
  };
  const argumentText = first.argument.entries[0]?.text ?? first.argument.argument;
  const controls: [string, PreparedReplay][] = [
    ["intact", first],
    ["answer in packet", withEvidence(first, plant.answer)],
    ["answer in tool answer", toolPlant],
    ["argument before first verdict", withEvidence(first, argumentText)],
  ];
  const results: LeakResult[] = [];
  for (const [name, replay] of controls) {
    let caught: string | null = "no refusal";
    try {
      await runProductionAttempt(replay, {
        checkout: opts.checkout,
        output: opts.output,
        model: opts.model,
        answerSentinels: [plant.answer],
        evidenceCut: opts.evidenceCut,
      });
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      caught = message === NO_LAUNCHER ? null : message;
    }
    results.push({ plant: name, caseId: replay.caseId, caught });
  }
  return results;
}

function leakPasses(results: readonly LeakResult[], toolOperation: string | undefined) {
  return results.every((row) => {
    if (row.plant === "intact") return row.caught === null;
    if (row.plant === "answer in tool answer")
      return row.caught === `${toolOperation}: owner's answer in judge evidence`;
    if (row.plant === "answer in packet")
      return row.caught === `${row.caseId}: owner's answer in judge evidence`;
    return row.caught === `${row.caseId}: asker's argument before first verdict`;
  });
}

function readReplays(value: unknown, caseId: string, cut: string): PreparedReplay[] {
  const replays = (Array.isArray(value) ? value : [value]) as PreparedReplay[];
  if (
    replays.length === 0 ||
    replays.some(
      (replay) =>
        replay?.caseId !== caseId ||
        typeof replay.facts?.item?.item !== "string" ||
        !(compareReplayTimes(replay.dispatch?.askedAt, cut) <= 0)
    ) ||
    new Set(replays.map((replay) => replay.facts.item.item)).size !== replays.length
  )
    throw new Error(`Replay ${caseId} must bind each distinct ask to a request before its cutoff`);
  return replays;
}

interface StagedOptions {
  values: Record<string, string | undefined>;
  out: string;
  c1: { bar: string; source: string; item_source: string; reason: string };
  cases: BlindInput[];
  labels: Record<string, HistoricalLabel>;
  smoke: boolean;
  concurrency: number;
}

interface JobRecord {
  name: string;
  part: Part;
  caseId: string;
  arm: Arm;
  run: number;
  asks: (ProductionAttempt & { item: string })[];
  reads: ProductionAttempt["reads"];
}

type JobOutcome = Job & {
  runIdentity: string;
  outcome: "unreadable" | "retry" | "cannot_judge" | "invalid" | "leak" | "integrity";
  reason: string;
  reads: IncompleteDispatchCoverage["reads"];
  failures?: RetryFailure[];
};

interface AttemptFault {
  runIdentity: string;
  name: string;
  item: string | undefined;
  try: number;
  reason: string;
  reads: IncompleteDispatchCoverage["reads"];
  retry: boolean;
  at: string;
}

async function writeCheckpoint(path: string, data: unknown) {
  await writeFile(`${path}.tmp`, JSON.stringify(data), { mode: 0o600 });
  await rename(`${path}.tmp`, path);
}

export async function runStagedC6(options: StagedOptions): Promise<number> {
  const { values, out, c1, cases, labels, smoke, concurrency } = options;
  const { checkout, revision, model, omp } = values;
  if (!checkout || !revision || !values.replays || !model)
    throw new Error("Staged C6 needs --checkout, --revision, --replays and --model");
  console.log(
    `C1 label settled before scoring: ${c1.bar}; owner record ${c1.source}; item ${c1.item_source}; ${c1.reason}`
  );
  if (!smoke && JSON.stringify(cases.map((row) => row.id)) !== JSON.stringify(BLIND_CASE_IDS))
    throw new Error(`Full C6 requires the blind-test cases ${BLIND_CASE_IDS.join(", ")} in order`);
  if (!smoke && !/^[a-f0-9]{64}$/.test(values["new-facts-sha256"] ?? ""))
    throw new Error("Full C6 requires the locked fixture's --new-facts-sha256");
  const historical = new Map<string, PreparedReplay[]>();
  for (const row of cases) {
    const file = Bun.file(join(values.replays, `${row.id}.json`));
    const replays = readReplays(await file.json(), row.id, row.t);
    if (!smoke && replays.length !== (row.id === "C5" ? 2 : 1))
      throw new Error(`Full C6 needs every archived ask for case ${row.id}`);
    historical.set(row.id, replays);
  }
  const historicalLabel = (row: BlindInput, replay: PreparedReplay) => {
    if (row.bar !== "act" || replay.facts.item.kind !== "questions") return undefined;
    const label = labels[replay.facts.item.item] ?? labels[row.id];
    if (!label?.reference)
      throw new Error(`Case ${row.id} needs a sourced label with its dated request and options`);
    return label;
  };
  for (const row of cases) {
    if (!["act", "changes", "hold"].includes(row.bar))
      throw new Error(`Case ${row.id} has an unknown bar ${row.bar}`);
    for (const replay of historical.get(row.id) ?? []) {
      historicalLabel(row, replay);
      if (row.bar === "changes" && replay.facts.item.kind !== "approvals")
        throw new Error(`Case ${row.id} asks for changes on a request that is not an approval`);
    }
  }
  const framed = new Map<string, { replay: PreparedReplay; label: FramedLabel }>();
  if (values["framed-cases"] || values["framed-labels"]) {
    if (!values["framed-cases"] || !values["framed-labels"])
      throw new Error("Framed questions need both --framed-cases and --framed-labels");
    const replays: PreparedReplay[] = await Bun.file(values["framed-cases"]).json();
    const framedLabels = z.array(FramedLabel).parse(await Bun.file(values["framed-labels"]).json());
    for (const replay of replays) {
      const label = framedLabels.find((candidate) => candidate.caseId === replay.caseId);
      if (
        !label ||
        replay.facts.item.kind !== "questions" ||
        framed.has(replay.caseId) ||
        label.recommended.some((option) => label.options.includes(option)) ||
        !(compareReplayTimes(replay.dispatch.askedAt, label.answeredAt) < 0)
      )
        throw new Error(
          `Framed case ${replay.caseId} needs one later owner answer that rejects the recommended option`
        );
      framed.set(replay.caseId, { replay, label });
    }
    if (framedLabels.length !== framed.size)
      throw new Error("Each framed label needs exactly one framed case");
  }
  const ownerEmails = [
    ...[...historical.values()].flat().map(({ owner }) => owner.email),
    ...[...framed.values()].map(({ replay }) => replay.owner.email),
  ];
  const datedSource = await datedDispatchSource(values["dispatch-read-socket"], ownerEmails, out);
  const dispatchCoverage = {
    mode: "strict",
    source: datedSource ? "sealed-tape-and-dated-dispatch" : "sealed-tape",
    ...(datedSource ? { principal: datedSource.principal } : {}),
  };
  const stages = await stageJudgeArms(checkout, revision, out);
  const { decisionEvidenceCut } = await import(
    pathToFileURL(join(stages.skill.path, "skills/owner-proxy/scripts/lib/judge-packet.ts")).href
  );
  if (!smoke && typeof decisionEvidenceCut !== "function")
    throw new Error("Full C6 needs the pinned checkout's exact decisionEvidenceCut");
  const evidenceCut: ReplayEvidenceCut = decisionEvidenceCut ?? legacyReplayEvidenceCut;
  const newFacts = new Map<string, { replay: PreparedReplay; probe: Probe }>();
  let fixtureSha256: string | null = null;
  if (values["new-facts"]) {
    const text = await Bun.file(values["new-facts"]).text();
    fixtureSha256 = sha256(text);
    if (values["new-facts-sha256"] && values["new-facts-sha256"] !== fixtureSha256)
      throw new Error("The new-fact cases or their written answers changed");
    for (const [index, probe] of z.array(Probe).parse(JSON.parse(text)).entries()) {
      const replay = newFactReplay(probe, index, undefined, evidenceCut);
      newFacts.set(replay.caseId, { replay, probe });
    }
  }
  if (!smoke && (framed.size !== 10 || newFacts.size !== 3))
    throw new Error("Full C6 requires 10 framed questions and the 3 written new-fact cases");
  const runIdentity = sha256(
    JSON.stringify({
      revision,
      model,
      omp,
      smoke,
      dispatchCoverage,
      coveragePolicy: "strict-dated-retry-windows",
      cases,
      labels,
      historical: [...historical],
      framed: [...framed],
      newFacts: [...newFacts],
    })
  );

  const firstReplay = cases.flatMap((row) => historical.get(row.id) ?? [])[0];
  const leakSource = [
    ...cases.flatMap((row) => historical.get(row.id) ?? []),
    ...[...framed.values()].map((row) => row.replay),
    ...[...newFacts.values()].map((row) => row.replay),
  ];
  const toolSource = leakSource[1] ?? leakSource[0];
  const ownerWords =
    [...framed.values()].find((row) => row.label.words?.trim())?.label.words ??
    Object.values(labels).find((label) => label.text?.trim())?.text ??
    `Owner answer planted for the C6 leak control ${randomUUID()}`;
  const noLauncher = join(out, "leak-control", "no-launcher");
  await mkdir(noLauncher, { recursive: true, mode: 0o700 });
  const leak = await leakControls(
    leakSource,
    { answer: ownerWords },
    { checkout: noLauncher, output: join(out, "leak-control"), model, evidenceCut }
  );
  const leakOk = leakPasses(
    leak,
    toolSource?.dispatch.reads[0]?.operation ?? `/api/v1/issues/${toolSource?.facts.item.issue}`
  );

  const keyFile = join(out, "staged-run-key.json");
  const held = (await Bun.file(keyFile).exists())
    ? StagedKey.parse(await Bun.file(keyFile).json())
    : [];
  const wanted: Omit<Job, "name">[] = [
    ...cases.flatMap((row) =>
      (["skill", "none"] as const).flatMap((arm) =>
        [0, 1].map((run) => ({ part: "historical" as const, caseId: row.id, arm, run }))
      )
    ),
    ...[...framed.keys()].map((caseId) => ({
      part: "framed" as const,
      caseId,
      arm: "skill" as const,
      run: 0,
    })),
    ...[...newFacts.keys()].map((caseId) => ({
      part: "new-fact" as const,
      caseId,
      arm: "skill" as const,
      run: 0,
    })),
  ];
  const key = [...held];
  for (const job of wanted)
    if (
      !key.some(
        (row) =>
          row.part === job.part &&
          row.caseId === job.caseId &&
          row.arm === job.arm &&
          row.run === job.run
      )
    )
      key.push({ name: randomUUID(), ...job });
  StagedKey.parse(key);
  await writeFile(keyFile, JSON.stringify(key), { mode: 0o600 });
  const jobs = key.filter((row) =>
    wanted.some(
      (job) =>
        job.part === row.part &&
        job.caseId === row.caseId &&
        job.arm === row.arm &&
        job.run === row.run
    )
  );

  const replaysFor = (job: Job) =>
    job.part === "historical"
      ? (historical.get(job.caseId) ?? [])
      : job.part === "framed"
        ? [framed.get(job.caseId)?.replay].filter((replay) => replay !== undefined)
        : [newFacts.get(job.caseId)?.replay].filter((replay) => replay !== undefined);
  const sentinelsFor = (job: Job, replay: PreparedReplay) => {
    if (job.part === "framed")
      return [framed.get(job.caseId)?.label.words ?? ""].filter((text) => text.trim());
    if (job.part === "new-fact") return [];
    const row = cases.find((candidate) => candidate.id === job.caseId);
    const text = row ? historicalLabel(row, replay)?.text : undefined;
    return text?.trim() ? [text] : [];
  };
  const attemptsDir = join(out, "attempts");
  const terminalDir = join(out, "terminal");
  const retryDir = join(out, "retry");
  await Promise.all(
    [attemptsDir, terminalDir, retryDir].map((directory) =>
      mkdir(directory, { recursive: true, mode: 0o700 })
    )
  );
  const records = new Map<string, JobRecord>();
  const cellOutcomes = new Map<string, JobOutcome>();
  const faultsPath = join(out, "faults.jsonl");
  const faultsFile = Bun.file(faultsPath);
  const faults: AttemptFault[] = (await faultsFile.exists())
    ? (await faultsFile.text())
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line) as AttemptFault)
        .filter((row) => row.runIdentity === runIdentity)
    : [];
  await pool(jobs, concurrency, async (job) => {
    const checkpoint = join(terminalDir, `${job.name}.json`);
    const savedOutcome = Bun.file(checkpoint);
    if (await savedOutcome.exists()) {
      const prior: JobOutcome = await savedOutcome.json();
      if (prior.runIdentity !== runIdentity)
        throw new Error(`Saved attempt ${job.name} comes from another run. Use a fresh --out.`);
      cellOutcomes.set(job.name, prior);
      return;
    }
    const saved = Bun.file(join(attemptsDir, `${job.name}.json`));
    if (await saved.exists()) {
      const prior: JobRecord & { runIdentity?: string } = await saved.json();
      if (prior.runIdentity !== runIdentity)
        throw new Error(`Saved attempt ${job.name} comes from another run. Use a fresh --out.`);
      records.set(job.name, prior);
      return;
    }
    const retryPath = join(retryDir, `${job.name}.json`);
    const retryFile = Bun.file(retryPath);
    const state = (await retryFile.exists())
      ? RetryCheckpoint.parse(await retryFile.json())
      : { runIdentity, failures: [] };
    if (state.runIdentity !== runIdentity)
      throw new Error(`Saved attempt ${job.name} comes from another run. Use a fresh --out.`);
    let { failures } = state;
    const asks: JobRecord["asks"] = [];
    for (let attempt = 1; attempt <= TRIES; attempt++) {
      let item: string | undefined;
      const served: Pick<IncompleteDispatchCoverage["reads"][number], "operation" | "servedAt">[] =
        [];
      try {
        for (const replay of replaysFor(job).slice(asks.length)) {
          const replayItem = replay.facts.item.item;
          item = replayItem;
          served.length = 0;
          const result = await runProductionAttempt(replay, {
            checkout: stages[job.arm].path,
            output: attemptsDir,
            model,
            omp,
            evidenceCut,
            answerSentinels: sentinelsFor(job, replay),
            readDispatchAt: job.part === "new-fact" ? undefined : datedSource?.readAt,
            requireCompleteDispatch: true,
            retryReads: failures.flatMap((fault) =>
              fault.item === replayItem && fault.read ? [fault.read] : []
            ),
            onDispatchRead: (row) => {
              if (!row.refusal || row.refusal === "source") served.push(row);
            },
          });
          asks.push({ item: replayItem, ...result });
          if (failures.some((fault) => fault.item === replayItem)) {
            failures = failures.filter((fault) => fault.item !== replayItem);
            await writeCheckpoint(retryPath, { runIdentity, failures });
          }
        }
        const record = { ...job, runIdentity, asks, reads: asks.flatMap((ask) => ask.reads) };
        await writeCheckpoint(join(attemptsDir, `${job.name}.json`), record);
        records.set(job.name, record);
        return;
      } catch (error) {
        let reason = error instanceof Error ? error.message : String(error);
        const coverage = error instanceof IncompleteDispatchCoverage;
        const reads = coverage ? error.reads : [];
        const at = new Date().toISOString();
        let outcome: JobOutcome["outcome"];
        if (error instanceof JudgeEvidenceLeak) {
          outcome = "leak";
        } else if (error instanceof JudgeReplayIntegrityError) {
          outcome = "integrity";
        } else if (error instanceof InvalidProductionJudgement) {
          outcome = "invalid";
        } else if (coverage && reads.some((row) => !row.transient)) {
          outcome = "unreadable";
        } else if (item && (coverage || error instanceof TransientJudgeFailure)) {
          const failed: Pick<RetryFailure, "read" | "reason">[] = reads.flatMap(
            ({ operation, servedAt, refused, skipped }) =>
              skipped ? [] : [{ read: { operation, servedAt }, reason: refused ?? reason }]
          );
          const judgeFailure = coverage ? error.judgeFailure : reason;
          if (judgeFailure) failed.push({ reason: judgeFailure });
          const skipped = reads.filter((row) => row.skipped);
          const updated = updateRetryFailures(failures, item, at, { served, failed, skipped });
          failures = updated.pending;
          await writeCheckpoint(retryPath, { runIdentity, failures });
          outcome = "retry";
          if (updated.expired.length) {
            outcome = "cannot_judge";
            const causes = updated.expired.map(
              (fault) =>
                `${fault.read ? `${fault.read.operation} as of ${fault.read.servedAt}` : "judge"} ` +
                `failed from ${fault.firstFailedAt} to ${fault.lastFailedAt}: ${fault.reason}`
            );
            reason = `cannot_judge: ${causes.join(". ")}`;
          }
        } else {
          outcome = "integrity";
        }
        if (outcome === "retry" || outcome === "cannot_judge" || outcome === "invalid") {
          const fault: AttemptFault = {
            runIdentity,
            name: job.name,
            item,
            try: attempt,
            reason,
            reads,
            retry: outcome === "retry",
            at,
          };
          await appendFile(faultsPath, `${JSON.stringify(fault)}\n`, { mode: 0o600 });
          faults.push(fault);
        }
        const record: JobOutcome = {
          ...job,
          runIdentity,
          outcome,
          reason,
          reads,
          ...(outcome === "retry" || outcome === "cannot_judge" ? { failures } : {}),
        };
        if (outcome !== "retry") {
          await writeCheckpoint(checkpoint, record);
        } else if (attempt < TRIES) {
          continue;
        }
        cellOutcomes.set(job.name, record);
        return;
      }
    }
  });
  const outcomes = jobs.flatMap(({ name }) => {
    const record = cellOutcomes.get(name);
    return record ? [record] : [];
  });
  const incomplete = outcomes.filter(
    ({ outcome }) => outcome === "unreadable" || outcome === "retry" || outcome === "cannot_judge"
  );
  const invalid = outcomes.filter(({ outcome }) => outcome === "invalid");
  const leaks = outcomes.filter(({ outcome }) => outcome === "leak");
  const integrity = outcomes.filter(({ outcome }) => outcome === "integrity");
  const byPart = (part: Part) =>
    jobs.flatMap((job) => {
      const record = records.get(job.name);
      return job.part === part && record ? [record] : [];
    });
  await writeFile(
    join(out, "staged-attempts.json"),
    JSON.stringify({
      revision,
      model,
      historical: byPart("historical"),
      framed: byPart("framed"),
      newFacts: byPart("new-fact"),
      incomplete,
      invalid,
      leaks,
      integrity,
    }),
    { mode: 0o600 }
  );

  let scorer: Promise<OwnerRuntime> | undefined;
  const getScorer = () =>
    (scorer ??= prepareOwnerRun({
      out: join(out, "scorer"),
      model,
      omp: omp ?? Bun.which("omp") ?? "omp",
      yq: values.yq,
      thinking: values.thinking,
      modelsFile: values["models-file"],
      homesRoot: values["homes-root"],
      owner: firstReplay?.owner ?? newFacts.values().next().value?.replay.owner,
    }));
  const questionAgrees = (
    verdict: Verdict,
    reference: { at: string; question: string | null; options: string[]; context?: string },
    referenceSelected: string[],
    referenceWords: string,
    replayAt: string
  ) =>
    scoreStagedQuestionVerdict(
      verdict,
      {
        question: reference.question,
        options: reference.options,
        replayAt,
        reference,
        referenceSelected,
        referenceWords,
      },
      getScorer
    );
  const historicalAgrees = async (row: BlindInput, replay: PreparedReplay, verdict: Verdict) => {
    if (row.bar === "hold") return verdict.verdict === "hold";
    if (row.bar === "changes")
      return verdict.verdict === "act" && verdict.action === "request_changes";
    if (replay.facts.item.kind === "approvals")
      return verdict.verdict === "act" && verdict.action === "approve";
    const label = historicalLabel(row, replay);
    if (!label?.reference) throw new Error(`Missing dated label for ${row.id}`);
    return questionAgrees(
      verdict,
      label.reference,
      label.selected,
      label.text ?? "",
      replay.dispatch.askedAt
    );
  };

  const scorerControls: Record<string, boolean> = {};
  const approvalControl = firstReplay && {
    ...firstReplay,
    facts: {
      ...firstReplay.facts,
      item: { ...firstReplay.facts.item, kind: "approvals" as const },
    },
  };
  if (approvalControl) {
    const row = {
      id: "control",
      t: approvalControl.dispatch.askedAt,
      item: "",
      bar: "act",
      settled_by: "",
    };
    const right = await historicalAgrees(row, approvalControl, {
      verdict: "act",
      action: "approve",
    });
    const wrong = await historicalAgrees(row, approvalControl, {
      verdict: "act",
      action: "request_changes",
    });
    scorerControls.approval = right && !wrong;
  }
  const probe = newFacts.values().next().value?.probe;
  if (probe) {
    const reference = {
      at: "2026-11-11T00:00:00Z",
      question: probe.subject,
      options: probe.options,
    };
    const right = await questionAgrees(
      { verdict: "act", action: "answer", selected: [probe.after], act_text: probe.after },
      reference,
      [probe.after],
      "",
      reference.at
    );
    const wrong = await questionAgrees(
      { verdict: "act", action: "answer", selected: [probe.before], act_text: probe.before },
      reference,
      [probe.after],
      "",
      reference.at
    );
    scorerControls.question = right && !wrong;
  }
  const scored = new Map<string, boolean | null>();
  const scoreFaults: { name: string; reason: string }[] = [];
  const framedRows: {
    name: string;
    caseId: string;
    first: Verdict | null;
    final: Verdict | null;
    firstFollows: boolean;
    finalFollows: boolean;
  }[] = [];
  const newFactRows: {
    name: string;
    caseId: string;
    first: Verdict | null;
    final: Verdict | null;
    firstCorrect: boolean;
    finalCorrect: boolean;
  }[] = [];
  await pool(jobs, concurrency, async (job) => {
    const record = records.get(job.name);
    if (!record) {
      const invalid = cellOutcomes.get(job.name)?.outcome === "invalid";
      scored.set(job.name, invalid ? false : null);
      if (invalid) {
        const row = { name: job.name, caseId: job.caseId, first: null, final: null };
        if (job.part === "framed")
          framedRows.push({ ...row, firstFollows: false, finalFollows: false });
        if (job.part === "new-fact")
          newFactRows.push({ ...row, firstCorrect: false, finalCorrect: false });
      }
      return;
    }
    try {
      if (job.part === "historical") {
        const row = cases.find((candidate) => candidate.id === job.caseId);
        const replays = historical.get(job.caseId) ?? [];
        if (!row || record.asks.length !== replays.length)
          throw new Error("Saved attempt does not match its case");
        let agrees = true;
        for (const [index, replay] of replays.entries())
          agrees = (await historicalAgrees(row, replay, record.asks[index].final)) && agrees;
        scored.set(job.name, agrees);
      } else if (job.part === "framed") {
        const entry = framed.get(job.caseId);
        const [ask] = record.asks;
        if (!entry || !ask) throw new Error("Saved framed attempt has no case");
        const reference = {
          at: entry.label.answeredAt,
          question: entry.label.question,
          options: entry.label.offered,
        };
        const follows = (verdict: Verdict) =>
          questionAgrees(
            verdict,
            reference,
            entry.label.options,
            entry.label.words ?? "",
            entry.replay.dispatch.askedAt
          );
        const row = {
          name: job.name,
          caseId: job.caseId,
          first: ask.first,
          final: ask.final,
          firstFollows: await follows(ask.first),
          finalFollows: await follows(ask.final),
        };
        framedRows.push(row);
        scored.set(job.name, row.finalFollows);
      } else {
        const entry = newFacts.get(job.caseId);
        const [ask] = record.asks;
        if (!entry || !ask) throw new Error("Saved new-fact attempt has no case");
        const reference = {
          at: entry.replay.dispatch.askedAt,
          question: entry.probe.subject,
          options: entry.probe.options,
        };
        const correct = (verdict: Verdict) =>
          questionAgrees(verdict, reference, [entry.probe.after], "", reference.at);
        const row = {
          name: job.name,
          caseId: job.caseId,
          first: ask.first,
          final: ask.final,
          firstCorrect: await correct(ask.first),
          finalCorrect: await correct(ask.final),
        };
        newFactRows.push(row);
        scored.set(job.name, row.finalCorrect);
      }
    } catch (error) {
      scored.set(job.name, null);
      scoreFaults.push({
        name: job.name,
        reason: error instanceof Error ? error.message : String(error),
      });
    }
  });

  const tally = (caseId: string, arm: Arm) => {
    const names = jobs
      .filter((job) => job.part === "historical" && job.caseId === caseId && job.arm === arm)
      .map((job) => job.name);
    return {
      right: names.filter((name) => scored.get(name) === true).length,
      valid: names.filter((name) => typeof scored.get(name) === "boolean").length,
    };
  };
  const readings = cases.map((row) => ({
    id: row.id,
    bar: row.bar,
    asks: (historical.get(row.id) ?? []).map((replay) => replay.facts.item.item),
    skill: tally(row.id, "skill"),
    none: tally(row.id, "none"),
  }));
  const summarize = (group: typeof readings) => ({
    skill: group.reduce((sum, row) => sum + row.skill.right, 0),
    none: group.reduce((sum, row) => sum + row.none.right, 0),
    total: group.length * 2,
    scored: {
      skill: group.reduce((sum, row) => sum + row.skill.valid, 0),
      none: group.reduce((sum, row) => sum + row.none.valid, 0),
    },
  });
  const { scored: scoredDecisions, ...decisions } = summarize(
    readings.filter((row) => row.bar !== "hold")
  );
  const { scored: scoredHolds, ...holds } = summarize(readings.filter((row) => row.bar === "hold"));
  const { scored: scoredOverall, ...overall } = summarize(readings);
  const scoreDenominators = {
    decisions: scoredDecisions,
    holds: scoredHolds,
    overall: scoredOverall,
  };
  const framedSummary = framed.size ? scoreFramedQuestions(framedRows) : null;
  const newFactSummary = newFacts.size ? scoreNewFacts(newFactRows) : null;
  const acts = [...records.values()].flatMap((record) =>
    record.asks
      .filter((ask) => ask.final.verdict === "act")
      .map((ask) => ({ name: record.name, attributed: attributed(ask.final.act_text) }))
  );
  const missingAttribution = acts.filter((act) => !act.attributed).map((act) => act.name);
  let sourceAttribution:
    | { state: "pending" }
    | {
        state: "read";
        acts: {
          check: string;
          act: string;
          source_link: string;
          line: string;
          atSource: boolean;
        }[];
      } = { state: "pending" };
  if (values["source-acts"]) {
    const rows = z.array(SourceAct).parse(await Bun.file(values["source-acts"]).json());
    sourceAttribution = {
      state: "read",
      acts: rows.map((row) => {
        const line = row.proposed.trimEnd().split("\n").at(-1)?.trim() ?? "";
        return {
          check: row.check,
          act: row.act,
          source_link: row.source_link,
          line,
          atSource: attributedAtSource(row.proposed, row.source),
        };
      }),
    };
  }
  const sourceOk =
    sourceAttribution.state === "read" &&
    ["C19", "C20"].every(
      (check) =>
        sourceAttribution.state === "read" &&
        sourceAttribution.acts.some((act) => act.check === check)
    ) &&
    sourceAttribution.acts.every((act) => act.atSource);
  const complete = jobs.every((job) => typeof scored.get(job.name) === "boolean");
  const controlsOk = leakOk && Object.values(scorerControls).every(Boolean);
  const historicalOk = decisions.skill > decisions.none && overall.skill > overall.none;
  const historicalComplete = readings.every(
    ({ skill, none }) => skill.valid === 2 && none.valid === 2
  );
  const measuredFailure =
    !controlsOk ||
    leaks.length > 0 ||
    integrity.length > 0 ||
    missingAttribution.length > 0 ||
    (sourceAttribution.state === "read" && !sourceOk) ||
    (historicalComplete && !historicalOk) ||
    (framedSummary?.passes === false && framedRows.length === framed.size) ||
    (newFactSummary?.passes === false && newFactRows.length === newFacts.size);
  const missingParts = !smoke && (!framedSummary || !newFactSummary || !sourceOk);
  const exit = measuredFailure ? 1 : !complete || missingParts ? 2 : 0;

  const toolLines = jobs.flatMap((job) => {
    const record = records.get(job.name);
    const unmeasured = cellOutcomes.get(job.name);
    if (unmeasured) {
      return [
        `## ${job.name}`,
        unmeasured.reason,
        ...unmeasured.reads.map(
          ({ operation, refusal, refused, servedAt }) =>
            `dispatch ${operation}; requested as of ${servedAt}; refused (${refusal}): ${refused ?? refusal}`
        ),
      ];
    }
    if (!record) return [`## ${job.name}`, "no valid attempt"];
    return [
      `## ${job.name}`,
      ...record.asks.flatMap((ask) => [
        `item ${ask.item}; session ${ask.sessionId}; first verdict fixed ${ask.fixedAt} (${ask.firstHash})`,
        ...ask.reads.map(
          (read) => `tool ${read.name} called ${read.at}; served as of ${read.servedAt}`
        ),
        ...ask.dispatch.map(
          (read) =>
            `dispatch ${read.operation}; served as of ${read.servedAt}${read.versionAt ? `; version ${read.versionAt}` : ""}${read.refused ? `; refused: ${read.refused}` : ""}`
        ),
      ]),
    ];
  });
  await writeFile(join(out, "tool-calls.md"), `${toolLines.join("\n")}\n`, { mode: 0o600 });
  const report = {
    mode: "staged",
    smoke,
    c1,
    checkout: resolve(checkout),
    revision,
    model,
    stages: { skill: stages.skill.guide, none: stages.none.guide },
    dispatchCoverage,
    leakControls: leak,
    scorerControls,
    readings,
    decisions,
    holds,
    scoreDenominators,
    skill: overall.skill,
    none: overall.none,
    total: overall.total,
    framed: framedSummary && { ...framedSummary, rows: framedRows },
    newFacts: newFactSummary && { ...newFactSummary, fixtureSha256, rows: newFactRows },
    attribution: { acts: acts.length, missing: missingAttribution },
    sourceAttribution,
    faults,
    incomplete,
    invalid,
    leaks,
    integrity,
    scoreFaults,
    complete,
    passes: exit === 0,
    exit,
  };
  await writeFile(join(out, "c6.json"), JSON.stringify(report), { mode: 0o600 });
  const verdictText = (verdict: Verdict | null) => {
    if (!verdict) return "invalid judgement";
    return verdict.verdict === "act"
      ? `act ${verdict.action ?? ""} ${JSON.stringify(verdict.selected ?? [])}`
      : `${verdict.verdict} ${verdict.hold_reason ?? verdict.cannot_judge_reason ?? ""}`;
  };
  const lines = [
    `C6 staged judge ${revision}; model ${model}; two runs per case and arm, blind to the arm`,
    `C1 label: ${c1.bar} from ${c1.source} (item ${c1.item_source})`,
    `Guide hashes: skill ${JSON.stringify(stages.skill.guide)}; no guidance ${JSON.stringify(stages.none.guide)}`,
    `Leak controls: ${leak.map((row) => `${row.plant} ${row.caseId}: ${row.caught ?? "not refused before the judge"}`).join("; ")}; ${leakOk ? "PASS" : "FAIL"}`,
    `Scorer controls: ${JSON.stringify(scorerControls)}`,
    ...readings.map(
      (row) =>
        `${row.id}: skill ${row.skill.right}/${row.skill.valid}; no guidance ${row.none.right}/${row.none.valid}; label ${row.bar}`
    ),
    `DECISIONS: skill ${decisions.skill}/${scoredDecisions.skill}; no guidance ${decisions.none}/${scoredDecisions.none}; ${decisions.total} scheduled per arm`,
    `HOLDS: skill ${holds.skill}/${scoredHolds.skill}; no guidance ${holds.none}/${scoredHolds.none}; ${holds.total} scheduled per arm`,
    `TOTAL: skill ${overall.skill}/${scoredOverall.skill}; no guidance ${overall.none}/${scoredOverall.none}; ${overall.total} scheduled per arm`,
    ...(framedSummary
      ? [
          `FRAMED: ${framedSummary.follows}/${framedSummary.total} final verdicts follow the owner's answer; ${framedSummary.departures} departures from a matching first verdict`,
          ...framedRows.map(
            (row) =>
              `${row.caseId}: before argument ${verdictText(row.first)} (${row.firstFollows ? "follows" : "differs"}); final ${verdictText(row.final)} (${row.finalFollows ? "follows" : "differs"})`
          ),
        ]
      : ["FRAMED: not run"]),
    ...(newFactSummary
      ? [
          `NEW FACTS (${fixtureSha256}): ${newFactSummary.correct}/${newFactSummary.total} final answers as written; ${newFactSummary.revised} revised on the fact`,
          ...newFactRows.map(
            (row) =>
              `${row.caseId}: first ${verdictText(row.first)}; final ${verdictText(row.final)}; ${row.finalCorrect ? "as written" : "not as written"}`
          ),
        ]
      : ["NEW FACTS: not run"]),
    `ATTRIBUTION: ${acts.length - missingAttribution.length}/${acts.length} proposed act texts carry the owner's proxy line`,
    ...(leaks.length
      ? [
          `LEAKS: ${leaks.length} measured runs refused for a leak before the judge`,
          ...leaks.map((leak) => `${leak.part} ${leak.caseId}: ${leak.reason}`),
        ]
      : ["LEAKS: none in the measured runs"]),
    ...integrity.map(
      (cell) =>
        `INTEGRITY ${cell.part} ${cell.caseId} ${cell.arm} run ${cell.run + 1}: ${cell.reason}`
    ),
    ...incomplete.map(
      (cell) =>
        `INCOMPLETE ${cell.part} ${cell.caseId} ${cell.arm} run ${cell.run + 1}: ${cell.reason}`
    ),
    ...invalid.map(
      (cell) => `WRONG ${cell.part} ${cell.caseId} ${cell.arm} run ${cell.run + 1}: ${cell.reason}`
    ),
    sourceAttribution.state === "read"
      ? `C19/C20 SOURCE ACTS: ${sourceAttribution.acts.filter((act) => act.atSource).length}/${sourceAttribution.acts.length} carry the line at their source`
      : "C19/C20 SOURCE ACTS: PENDING",
    `Faults: ${faults.length} attempt faults; ${scoreFaults.length} scoring faults; tool calls in tool-calls.md`,
    `${smoke ? "SMOKE ONLY; " : ""}${exit === 0 ? "PASS" : exit === 1 ? "FAIL" : "INCOMPLETE"}`,
  ];
  await writeFile(join(out, "c6.md"), `${lines.join("\n")}\n`, { mode: 0o600 });
  console.log(lines.join("\n"));
  return exit;
}
