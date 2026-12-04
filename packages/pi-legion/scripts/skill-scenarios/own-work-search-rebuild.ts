import { appendFile, mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import { SearchIndex } from "./own-work-search-index";
import { applyJudgment, type Judge, type Judgment, judgeCandidate } from "./own-work-search-judge";
import { groupRecordedCases, type RecordedCase } from "./own-work-search-manifest";
import type { Case } from "./own-work-search-model";
import { type CaseDetails, encodeCase, SearchRecord } from "./own-work-search-record";
import {
  type Candidate,
  caseFor,
  type Note,
  Replay,
  reviewerPassEvidence,
} from "./own-work-search-replay";
import type { Sources } from "./own-work-search-sources";
import { rebuildVariant } from "./own-work-search-variants";

type RecordedBuild = { kase: Case; details: CaseDetails };

export async function judgeRefreshCandidate(
  judge: Judge,
  candidate: Candidate,
  prior: readonly RecordedCase[] | undefined
): Promise<Judgment | undefined> {
  if (!prior) return judgeCandidate(judge, candidate);
  const { review } = candidate;
  if (!review) return undefined;
  const id = `Review${review.id}`;
  const reviewKind = prior.find(
    (row) =>
      !row.mutation &&
      (row.kind === "own-work-1" || row.kind === "own-work-2") &&
      row.verdict?.id === id
  );
  const ownPass = prior.find(
    (row) => !row.mutation && row.kind === "own-pass" && row.verdict?.id === id
  );
  if (reviewKind?.verdict && !ownPass && reviewerPassEvidence(candidate.facts))
    return judgeCandidate(judge, candidate, { only: "own-pass", keep: reviewKind.verdict });
  if (
    ownPass?.verdict &&
    !reviewKind &&
    review.state === "CHANGES_REQUESTED" &&
    candidate.findings?.length
  )
    return judgeCandidate(judge, candidate, { only: "review", keep: ownPass.verdict });
  return undefined;
}

/** Use exactly the recorded judge's indexes; no evaluator runs even if the evidence changed. */
export async function buildRecordedCase(
  sources: Sources,
  candidate: Candidate,
  row: RecordedCase,
  note: Note
): Promise<RecordedBuild | undefined> {
  const classified = { ...candidate, evidence: candidate.evidence.slice() };
  const { verdict } = row;
  if (verdict) {
    if (!candidate.review || `Review${candidate.review.id}` !== verdict.id) return undefined;
    applyJudgment(
      classified,
      {
        status: "fulfilled",
        value: {
          name: verdict.id,
          verdict: {
            review: verdict.review,
            ownPass: verdict.ownPass,
            behaviorFindings: verdict.behaviorFindings,
            reviewEvidence: "Recorded verdict",
            ownPassEvidence: "Recorded verdict",
          },
        },
      },
      () => {}
    );
  }
  const { facts, review } = classified;
  const details: CaseDetails = {
    session: facts.session,
    trailers: facts.trailers,
    checks: facts.checks,
    verdict,
    policy: facts.policy,
    review,
  };
  const kind = row.mutation?.startsWith("suggestion-")
    ? verdict?.review === "behavior"
      ? "own-work-2"
      : "own-work-1"
    : row.kind;
  const evidence = classified.evidence.find((item) => item.kind === kind);
  if (!row.mutation) {
    if (!evidence) return undefined;
    return { kase: caseFor(classified, evidence), details };
  }
  const variant = await rebuildVariant(sources, classified, row, evidence, (message) =>
    note("reviewer-variant", message)
  );
  if (!variant) return undefined;
  return {
    kase: variant.kase,
    details: { ...details, checks: variant.checks, mutation: variant.mutation },
  };
}

/** Rebuild every named case at its exact cut. Only hash matches go in the runnable directory. */
export async function rebuildFromRecord(
  dir: string,
  sources: Sources,
  cases: readonly RecordedCase[]
) {
  const record = new SearchRecord(dir);
  const replay = new Replay(new SearchIndex(sources), record.note);
  const report = path.join(dir, "rebuild-check.jsonl");
  const runnable = path.join(dir, "cases");
  const rejected = path.join(dir, "not-to-run");
  await writeFile(report, "", { flag: "wx", mode: 0o600 });
  await mkdir(runnable, { mode: 0o700 });
  await mkdir(rejected, { mode: 0o700 });
  type Check = {
    file: string;
    recordedSha256: string;
    rebuiltSha256?: string;
    status: "match" | "mismatch" | "unavailable";
    run: boolean;
  };
  const results: Check[] = [];
  for (const group of groupRecordedCases(cases).values()) {
    const first = group[0];
    if (!first) continue;
    let candidate: Candidate | undefined;
    try {
      candidate = await replay.forRecorded(first, group.find((row) => row.verdict)?.verdict?.id);
      if (candidate && !(await replay.reconstruct(candidate.facts))) candidate = undefined;
    } catch (error) {
      record.note("recorded-read", `${first.file}: ${String(error)}`);
      candidate = undefined;
    }
    for (const row of group) {
      let result: Check = {
        file: row.file,
        recordedSha256: row.sha256,
        status: "unavailable",
        run: false,
      };
      if (candidate) {
        let rebuilt: RecordedBuild | undefined;
        try {
          rebuilt = await buildRecordedCase(sources, candidate, row, record.note);
        } catch (error) {
          record.note("recorded-case", `${row.file}: ${String(error)}`);
        }
        if (rebuilt?.kase.id.concat(".json") === row.file) {
          const { bytes, sha256 } = encodeCase(rebuilt.kase);
          const run = sha256 === row.sha256;
          result = { ...result, rebuiltSha256: sha256, status: run ? "match" : "mismatch", run };
          // fixture-secret-next-line: a private case, not a provisioned credential.
          await writeFile(path.join(run ? runnable : rejected, row.file), bytes, {
            flag: "wx",
            mode: 0o600,
          });
        }
      }
      await appendFile(report, `${JSON.stringify(result)}\n`, { mode: 0o600 });
      results.push(result);
    }
  }
  return results;
}
