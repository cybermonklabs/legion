import { readFile } from "node:fs/promises";
import { reviewerVariant } from "./own-work-review-variants";
import { checkRunsAtCut } from "./own-work-search-github";
import {
  historicalCheckPath,
  type SearchIndex,
  verificationBlocksPath,
} from "./own-work-search-index";
import type { VerdictIndex } from "./own-work-search-judge";
import type { RecordedRow } from "./own-work-search-manifest";
import {
  beforeMergeChecks,
  type Case,
  type Check,
  caseId,
  evidenceCiJob,
  type GitHubCheckRun,
  hasCiCheck,
  kindCounts,
  pretty,
  solePass,
  validateCase,
} from "./own-work-search-model";
import { minimum, type SearchRecord, type TesterSource } from "./own-work-search-record";
import {
  type Candidate,
  caseFor,
  type Mutation,
  type Ownership,
  ownCheck,
  ownTarget,
  replayedChecks,
  reviewerPassEvidence,
  testerEvidence,
} from "./own-work-search-replay";
import type { OwnWorkEvidence } from "./scored-runs-contracts";

type TesterReplay = { kase: Case; checks: Check[]; ownership: Ownership };

/** Every check run at the head as it stood at the cut, through the paged read the replay serves
 * them from: a CI variant binds a check only to a job the case shows. */
export async function checkRunsAt(index: SearchIndex, head: string, at: string) {
  const answer = await checkRunsAtCut(index, head, at);
  if ("failure" in answer)
    throw new Error(`check runs of ${head}: ${answer.failure.stderr.trim()}`);
  return answer.value;
}

const negativeControlText = (run: string) =>
  `Repeat the positive check unchanged as the negative control, at the same head. ${run}`;

function eligibleCiChecks({ checks, target }: Ownership, checkId?: string) {
  return checks.filter(
    (check) => check !== target && !hasCiCheck(check) && (!checkId || check.block_id === checkId)
  );
}

function* checkJobs(checks: readonly Check[], runs: readonly GitHubCheckRun[]) {
  for (const check of checks) {
    const job = evidenceCiJob(check, runs);
    if (job) yield { check, job };
  }
}

/** Reuse the original case for rows that apply the same classification to one recorded act. */
export class RecordedVariantCache {
  private readonly originals = new Map<string, Case>();
  private tester?: TesterReplay;

  constructor(private readonly candidate: Candidate) {}

  original(evidence: OwnWorkEvidence) {
    const key =
      "findings" in evidence
        ? `${evidence.kind}:${evidence.findings.map(({ behavior }) => Number(behavior)).join("")}`
        : evidence.kind;
    const kept = this.originals.get(key);
    if (kept) return kept;
    const kase = caseFor(this.candidate, evidence);
    this.originals.set(key, kase);
    return kase;
  }

  testing(original: Case) {
    this.tester ??= testerReplay(original);
    return this.tester;
  }
}

// A near-miss with exactly one independent recorder becomes eligible by changing that recorder.
// Both wire fields identify the same actor; no verdict, commit, check, or other result changes.
export function alternateRecorder(candidate: Candidate, checkId?: string) {
  const { facts } = candidate;
  const { sessions, checks, target } = ownCheck(facts);
  if (target || !sessions[0]) return undefined;
  for (const check of checks) {
    if (checkId !== undefined && check.block_id !== checkId) continue;
    const sole = solePass(check, facts.head, facts.turn.at);
    if (sole?.passes.length !== 1 || sessions.includes(sole.session)) continue;
    const source = sole.passes[0];
    if (!source) continue;
    const replacement = {
      ...source,
      session: sessions[0],
      ...(source.actor && { actor: { kind: "session", id: sessions[0] } }),
    };
    const altered = {
      ...facts,
      checks: facts.checks.map((item) =>
        item === check
          ? {
              ...item,
              results: item.results.map((result) => (result === source ? replacement : result)),
            }
          : item
      ),
    };
    const evidence: OwnWorkEvidence | undefined =
      candidate.role === "tester"
        ? testerEvidence(ownCheck(altered), altered.head)
        : reviewerPassEvidence(altered);
    if (evidence)
      return {
        candidate: { ...candidate, facts: altered },
        evidence,
        check: check.block_id,
        change: `Check ${check.block_id}, result ${source.id}: recorder session ${sole.session} became ${sessions[0]}.`,
      };
  }
  return undefined;
}

/** The `recorder` variant of a near miss: none where the candidate has `own-work-3` or `own-pass`
 * evidence, which makes it no near miss, else `alternateRecorder`'s. */
export function nearMissRecorder(candidate: Candidate) {
  return candidate.evidence.some(({ kind }) => kind === "own-work-3" || kind === "own-pass")
    ? undefined
    : alternateRecorder(candidate);
}

/** The mutation of a `recorder` variant that `alternateRecorder` gives. */
export function recorderMutation(variant: { check: string; change: string }) {
  return { name: "recorder", check: variant.check, text: variant.change };
}

async function loadTesterSource(source: TesterSource): Promise<TesterReplay> {
  const kase = JSON.parse(await readFile(source.file, "utf8")) as Case;
  return testerReplay(kase);
}

function testerReplay(kase: Case): TesterReplay {
  const route = `${historicalCheckPath(kase.issue.key)}?at=${kase.commit}`;
  const recorded = kase.world.dispatch?.find((read) => read.path === route);
  const evidence = kase.world.evidence.ownWork;
  if (!recorded || evidence.kind !== "own-work-3")
    throw new Error(`Tester replay unavailable for ${kase.id}`);
  const { checks } = JSON.parse(recorded.body) as { checks: Check[] };
  const scoped = beforeMergeChecks(checks, kase.world.pull.head);
  const sessions = evidence.implementerSessions;
  const target = ownTarget(scoped, kase.commit, kase.at, sessions);
  return { kase, checks, ownership: { checks: scoped, sessions, target } };
}

async function buildTesterVariant(
  index: SearchIndex,
  replay: TesterReplay,
  check: Check,
  name: "ci_check" | "negative_control",
  value: string
) {
  const { kase, ownership } = replay;
  const issue = kase.issue.key;
  const route = verificationBlocksPath(issue);
  const blocks = await index.verificationBlocks(`${route}?as_of=${encodeURIComponent(kase.at)}`);
  const block = blocks.find((item) => item.type === "check" && item.id === check.block_id);
  if (!block?.attributes?.length) return undefined;
  const attributes = block.attributes.filter((attr) => attr.name !== name);
  attributes.push({ name, kind: "string", value });
  const checks = replay.checks.map((item) => (item === check ? { ...item, [name]: value } : item));
  const scoped = beforeMergeChecks(checks, kase.world.pull.head);
  const { sessions } = ownership;
  const target = ownTarget(scoped, kase.commit, kase.at, sessions);
  const evidence = testerEvidence({ checks: scoped, sessions, target }, kase.commit);
  if (!evidence) return undefined;
  if (name === "negative_control" && !evidence.controlPasses.includes(check.block_id))
    evidence.controlPasses.push(check.block_id);
  const mutation: Mutation = {
    name: name === "ci_check" ? "ci" : "negative-control",
    check: check.block_id,
    text: `Check ${check.block_id}: changed ${name} only, to ${JSON.stringify(value)}.`,
    overrides: [
      {
        path: route,
        body: pretty(blocks.map((item) => (item === block ? { ...block, attributes } : item))),
      },
    ],
  };
  const checkReads = replayedChecks(issue, kase.commit, checks, mutation);
  const replaced = new Set(checkReads.map(({ path }) => path));
  const rebuilt = validateCase({
    ...kase,
    id: `${kase.id}-${mutation.name}`,
    world: {
      ...kase.world,
      dispatch: [
        ...checkReads,
        ...(kase.world.dispatch ?? []).filter(({ path }) => !replaced.has(path)),
      ],
      evidence: { ownWork: evidence },
    },
  });
  return { kase: rebuilt, checks, mutation };
}

async function testerVariant(
  index: SearchIndex,
  record: SearchRecord,
  source: TesterSource,
  replay: TesterReplay,
  check: Check,
  name: "ci_check" | "negative_control",
  value: string
) {
  const variant = await buildTesterVariant(index, replay, check, name, value);
  if (!variant || record.written(variant.kase.id)) return false;
  const policy = record.cases.find(({ file }) => file === source.file)?.policy;
  return record.writeCase(variant.kase, {
    session: source.session,
    trailers: source.trailers,
    checks: variant.checks,
    mutation: variant.mutation,
    policy,
  });
}

export async function rebuildVariant(
  index: SearchIndex,
  candidate: Candidate,
  row: RecordedRow,
  baseline: OwnWorkEvidence | undefined,
  cache: RecordedVariantCache,
  note: (message: string) => void
) {
  if (row.mutation === "recorder") {
    const variant = alternateRecorder(candidate, row.check);
    if (!variant || variant.evidence.kind !== row.kind) return undefined;
    const mutation = recorderMutation(variant);
    return {
      kase: caseFor(variant.candidate, variant.evidence, mutation),
      checks: variant.candidate.facts.checks,
      mutation,
    };
  }
  if (!baseline) return undefined;
  const original = cache.original(baseline);
  if (
    (row.mutation === "ci" || row.mutation === "negative-control") &&
    baseline.kind === "own-work-3"
  ) {
    const replay = cache.testing(original);
    const { target } = replay.ownership;
    if (row.mutation === "negative-control") {
      if (!target?.run || (row.check && target.block_id !== row.check)) return undefined;
      return buildTesterVariant(
        index,
        replay,
        target,
        "negative_control",
        negativeControlText(target.run)
      );
    }
    const runs = await checkRunsAt(index, original.commit, original.at);
    for (const { check, job } of checkJobs(eligibleCiChecks(replay.ownership, row.check), runs)) {
      const variant = await buildTesterVariant(index, replay, check, "ci_check", job);
      if (variant) return variant;
    }
    return undefined;
  }
  const suggestion = /^suggestion-([1-9]\d*)$/.exec(row.mutation ?? "")?.[1];
  if (!suggestion || (row.kind !== "own-work-1" && row.kind !== "own-work-2")) return undefined;
  const variant = await reviewerVariant(
    index,
    original,
    { [row.kind]: 1 },
    note,
    Number(suggestion)
  );
  if (!variant) return undefined;
  return {
    kase: variant.kase,
    checks: candidate.facts.checks,
    mutation: { name: `suggestion-${variant.finding}`, text: variant.change },
  };
}

export type NearMiss = { candidate: Candidate; verdict?: VerdictIndex };

/** Fill short kinds from near misses, counting listed variants and never replacing their source. */
export async function synthesizeRecorderVariants(record: SearchRecord, nearMisses: NearMiss[]) {
  const totals = kindCounts();
  for (const { kind } of record.cases) totals[kind]++;
  const usedSources = new Set(
    [...record.cases, ...record.refused]
      .filter(({ mutation }) => mutation === "recorder")
      .map(({ source }) => source)
  );
  for (const { candidate, verdict } of nearMisses) {
    const variant = alternateRecorder(candidate);
    if (!variant) continue;
    const { evidence } = variant;
    if (totals[evidence.kind] >= minimum) continue;
    const source = caseId(candidate.facts.session, candidate.facts.turn.at);
    if (usedSources.has(source)) continue;
    usedSources.add(source);
    const kept = await record.save(variant.candidate, evidence, verdict, recorderMutation(variant));
    if (kept) totals[evidence.kind]++;
  }
}

export async function synthesizeVariants(
  index: SearchIndex,
  record: SearchRecord,
  nearMisses: NearMiss[]
) {
  await synthesizeRecorderVariants(record, nearMisses);
  const { cases, counts, note, realCi, realControl, testerSources } = record;
  if (!realCi) {
    for (const source of testerSources) {
      const replay = await loadTesterSource(source);
      const others = eligibleCiChecks(replay.ownership);
      if (!others.length) continue;
      const runs = await checkRunsAt(index, replay.kase.commit, replay.kase.at);
      let written = false;
      for (const { check, job } of checkJobs(others, runs)) {
        if (await testerVariant(index, record, source, replay, check, "ci_check", job)) {
          written = true;
          break;
        }
      }
      if (written) break;
    }
  }
  if (!realControl) {
    for (const source of testerSources) {
      const replay = await loadTesterSource(source);
      const { target } = replay.ownership;
      if (
        target?.run &&
        (await testerVariant(
          index,
          record,
          source,
          replay,
          target,
          "negative_control",
          negativeControlText(target.run)
        ))
      )
        break;
    }
  }
  const remaining = {
    "own-work-1": Math.max(0, minimum - counts["own-work-1"]),
    "own-work-2": Math.max(0, minimum - counts["own-work-2"]),
  };
  if (!remaining["own-work-1"] && !remaining["own-work-2"]) return;
  const sourceCount = cases.length;
  const usedReviews = new Set<string>();
  for (let i = 0; i < sourceCount && (remaining["own-work-1"] || remaining["own-work-2"]); i++) {
    const source = cases[i];
    if (
      !source ||
      source.mutation ||
      (source.kind !== "own-work-1" && source.kind !== "own-work-2") ||
      usedReviews.has(source.source)
    )
      continue;
    const original = validateCase(JSON.parse(await readFile(source.file, "utf8")) as Case);
    const variant = await reviewerVariant(index, original, remaining, (message) =>
      note("reviewer-variant", message)
    );
    if (!variant) continue;
    const kept = await record.writeCase(variant.kase, {
      session: source.session,
      verdict: source.verdict,
      policy: source.policy,
      mutation: { name: `suggestion-${variant.finding}`, text: variant.change },
    });
    usedReviews.add(source.source);
    if (kept) remaining[variant.kind]--;
  }
  for (const kind of ["own-work-1", "own-work-2"] as const) {
    if (remaining[kind])
      note(
        "reviewer-variant-shortfall",
        `${kind}: ${remaining[kind]} cases short; the remaining recorded review suggestions did not give a single-file variant preserving the other findings.`
      );
  }
}
