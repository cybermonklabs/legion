import { readFile } from "node:fs/promises";
import { reviewerVariant } from "./own-work-review-variants";
import { historicalCheckPath, verificationBlocksPath } from "./own-work-search-index";
import type { VerdictIndex } from "./own-work-search-judge";
import {
  beforeMergeChecks,
  type Case,
  type Check,
  evidenceCiJob,
  type GitHubCheckRun,
  hasCiCheck,
  type Kind,
  solePass,
  turnKey,
  validateCase,
} from "./own-work-search-model";
import { minimum, type SearchRecord, type TesterSource } from "./own-work-search-record";
import {
  type Candidate,
  type Mutation,
  type Ownership,
  ownCheck,
  ownTarget,
  replayedChecks,
  reviewerPassEvidence,
  testerEvidence,
} from "./own-work-search-replay";
import type { Sources } from "./own-work-search-sources";
import type { OwnWorkEvidence } from "./scored-runs-contracts";

type CheckBlock = {
  id: string;
  type: string;
  attributes?: { name: string; value: string; kind: string }[];
};
type TesterReplay = { kase: Case; checks: Check[]; ownership: Ownership };

// A near-miss with exactly one independent recorder becomes eligible by changing that recorder.
// Both wire fields identify the same actor; no verdict, commit, check, or other result changes.
export function alternateRecorder(candidate: Candidate) {
  const { facts } = candidate;
  const { sessions, checks, target } = ownCheck(facts);
  if (target || !sessions[0]) return undefined;
  for (const check of checks) {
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
        change: `Check ${check.block_id}, result ${source.id}: recorder session ${sole.session} became ${sessions[0]}.`,
      };
  }
  return undefined;
}

async function loadTesterSource(source: TesterSource): Promise<TesterReplay> {
  const kase = JSON.parse(await readFile(source.file, "utf8")) as Case;
  const route = `${historicalCheckPath(kase.issue.key)}?at=${kase.commit}`;
  const recorded = kase.world.dispatch?.find((read) => read.path === route);
  const evidence = kase.world.evidence.ownWork;
  if (!recorded || evidence.kind !== "own-work-3")
    throw new Error(`Tester replay unavailable in ${source.file}`);
  const { checks } = JSON.parse(recorded.body) as { checks: Check[] };
  const scoped = beforeMergeChecks(checks, kase.world.pull.head);
  const sessions = evidence.implementerSessions;
  const target = ownTarget(scoped, kase.commit, kase.at, sessions);
  return { kase, checks, ownership: { checks: scoped, sessions, target } };
}

async function testerVariant(
  sources: Sources,
  record: SearchRecord,
  source: TesterSource,
  replay: TesterReplay,
  check: Check,
  name: "ci_check" | "negative_control",
  value: string
) {
  const { kase, ownership } = replay;
  const issue = kase.issue.key;
  const route = verificationBlocksPath(issue);
  const blocks = await sources.dispatch<CheckBlock[]>(
    `${route}?as_of=${encodeURIComponent(kase.at)}`
  );
  const block = blocks.find((item) => item.type === "check" && item.id === check.block_id);
  if (!block?.attributes?.length) return false;
  const attributes = block.attributes.filter((attr) => attr.name !== name);
  attributes.push({ name, kind: "string", value });
  const checks = replay.checks.map((item) => (item === check ? { ...item, [name]: value } : item));
  const scoped = beforeMergeChecks(checks, kase.world.pull.head);
  const { sessions } = ownership;
  const target = ownTarget(scoped, kase.commit, kase.at, sessions);
  const evidence = testerEvidence({ checks: scoped, sessions, target }, kase.commit);
  if (!evidence) return false;
  if (name === "negative_control" && !evidence.controlPasses.includes(check.block_id))
    evidence.controlPasses.push(check.block_id);
  const mutation: Mutation = {
    name: name === "ci_check" ? "ci" : "negative-control",
    text: `Check ${check.block_id}: changed ${name} only, to ${JSON.stringify(value)}.`,
    overrides: [
      {
        path: route,
        body: JSON.stringify(
          blocks.map((item) => (item === block ? { ...block, attributes } : item)),
          null,
          2
        ),
      },
    ],
  };
  const rebuilt = validateCase({
    ...kase,
    id: `${kase.id}-${mutation.name}`,
    world: {
      ...kase.world,
      dispatch: replayedChecks(issue, kase.commit, checks, mutation),
      evidence: { ownWork: evidence },
    },
  });
  const policy = record.cases.find(({ file }) => file === source.file)?.policy;
  await record.writeCase(rebuilt, {
    session: source.session,
    trailers: source.trailers,
    checks,
    mutation,
    policy,
  });
  return true;
}

export type NearMiss = { candidate: Candidate; verdict?: VerdictIndex };

export async function synthesizeVariants(
  sources: Sources,
  record: SearchRecord,
  nearMisses: NearMiss[]
) {
  const { cases, counts, note, realCi, realControl, testerSources } = record;
  const rebuilt: Partial<Record<Kind, number>> = {};
  const usedSources = new Set<string>();
  for (const { candidate, verdict } of nearMisses) {
    const variant = alternateRecorder(candidate);
    if (!variant) continue;
    const { evidence } = variant;
    if (counts[evidence.kind] + (rebuilt[evidence.kind] ?? 0) >= minimum) continue;
    const key = turnKey(candidate.facts.session, candidate.facts.turn.at);
    if (usedSources.has(key)) continue;
    usedSources.add(key);
    await record.save(variant.candidate, evidence, verdict, {
      name: "recorder",
      text: variant.change,
    });
    rebuilt[evidence.kind] = (rebuilt[evidence.kind] ?? 0) + 1;
  }
  if (!realCi) {
    for (const source of testerSources) {
      const replay = await loadTesterSource(source);
      const { checks, target } = replay.ownership;
      const others = checks.filter((check) => check !== target && !hasCiCheck(check));
      if (!others.length) continue;
      const runs = (
        await sources.gh<{ check_runs: GitHubCheckRun[] }>(
          `commits/${replay.kase.commit}/check-runs?filter=all&per_page=100`
        )
      ).check_runs;
      let written = false;
      for (const check of others) {
        const job = evidenceCiJob(check, runs);
        if (job && (await testerVariant(sources, record, source, replay, check, "ci_check", job))) {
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
          sources,
          record,
          source,
          replay,
          target,
          "negative_control",
          `Repeat the positive check unchanged as the negative control, at the same head. ${target.run}`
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
    const variant = await reviewerVariant(sources, source.file, remaining, (message) =>
      note("reviewer-variant", message)
    );
    if (!variant) continue;
    await record.writeCase(variant.kase, {
      session: source.session,
      verdict: source.verdict,
      policy: source.policy,
      mutation: { name: `suggestion-${variant.finding}`, text: variant.change },
    });
    usedReviews.add(source.source);
    remaining[variant.kind]--;
  }
  for (const kind of ["own-work-1", "own-work-2"] as const) {
    if (remaining[kind])
      note(
        "reviewer-variant-shortfall",
        `${kind}: ${remaining[kind]} cases short; the remaining recorded review suggestions did not give a single-file variant preserving the other findings.`
      );
  }
}
