import { appendFile, mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import { SearchIndex } from "./own-work-search-index";
import { applyVerdict, type Judge, type Judgment, judgeCandidate } from "./own-work-search-judge";
import { groupRecordedCases, type RecordedCase } from "./own-work-search-manifest";
import type { Case } from "./own-work-search-model";
import { type CaseDetails, caseDetails, encodeCase, SearchRecord } from "./own-work-search-record";
import { type Candidate, type Note, Replay, reviewerPassEvidence } from "./own-work-search-replay";
import type { Sources } from "./own-work-search-sources";
import { RecordedVariantCache, rebuildVariant } from "./own-work-search-variants";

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
  index: SearchIndex,
  candidate: Candidate,
  row: RecordedCase,
  cache: RecordedVariantCache,
  note: Note
): Promise<RecordedBuild | undefined> {
  const classified = { ...candidate, evidence: candidate.evidence.slice() };
  const { verdict } = row;
  if (verdict) {
    if (!candidate.review || `Review${candidate.review.id}` !== verdict.id) return undefined;
    applyVerdict(classified, verdict, () => {});
  }
  const kind = row.mutation?.startsWith("suggestion-")
    ? verdict?.review === "behavior"
      ? "own-work-2"
      : "own-work-1"
    : row.kind;
  const evidence = classified.evidence.find((item) => item.kind === kind);
  if (!row.mutation) {
    if (!evidence) return undefined;
    const kase = cache.original(evidence);
    if (`${kase.id}.json` !== row.file) return undefined;
    return { kase, details: caseDetails(classified, verdict) };
  }
  const variant = await rebuildVariant(index, classified, row, evidence, cache, (message) =>
    note("reviewer-variant", message)
  );
  if (!variant || `${variant.kase.id}.json` !== row.file) return undefined;
  return {
    kase: variant.kase,
    details: { ...caseDetails(classified, verdict, variant.mutation), checks: variant.checks },
  };
}

async function rebuildGroup(index: SearchIndex, replay: Replay, group: RecordedCase[], note: Note) {
  const first = group[0];
  if (!first) return [];
  let candidate: Candidate | undefined;
  try {
    candidate = await replay.forRecorded(first, group.find((row) => row.verdict)?.verdict?.id);
    if (candidate && !(await replay.reconstruct(candidate.facts))) candidate = undefined;
  } catch (error) {
    note("recorded-read", `${first.file}: ${String(error)}`);
    candidate = undefined;
  }
  if (!candidate) return group.map((row) => ({ row, kase: undefined }));
  const cache = new RecordedVariantCache(candidate);
  const rebuilt: { row: RecordedCase; kase?: Case }[] = [];
  for (const row of group) {
    let kase: Case | undefined;
    try {
      kase = (await buildRecordedCase(index, candidate, row, cache, note))?.kase;
    } catch (error) {
      note("recorded-case", `${row.file}: ${String(error)}`);
    }
    rebuilt.push({ row, kase });
  }
  return rebuilt;
}

type HashCheck = {
  file: string;
  recordedSha256: string;
  rebuiltSha256?: string;
  status: "match" | "mismatch" | "unavailable";
  run: boolean;
};

/** Rebuild every named case at its exact cut. Only hash matches go in the runnable directory. */
export async function rebuildFromRecord(
  dir: string,
  sources: Sources,
  cases: readonly RecordedCase[]
) {
  const record = new SearchRecord(dir);
  const index = new SearchIndex(sources);
  const replay = new Replay(index, record.note);
  const report = path.join(dir, "rebuild-check.jsonl");
  const runnable = path.join(dir, "cases");
  const rejected = path.join(dir, "not-to-run");
  await writeFile(report, "", { flag: "wx", mode: 0o600 });
  await mkdir(runnable, { mode: 0o700 });
  await mkdir(rejected, { mode: 0o700 });
  const results: HashCheck[] = [];
  const groups = [...groupRecordedCases(cases).values()];
  for (let offset = 0; offset < groups.length; offset += 4) {
    const batch = await Promise.all(
      groups
        .slice(offset, offset + 4)
        .map((group) => rebuildGroup(index, replay, group, record.note))
    );
    // Read a bounded batch concurrently; preserve manifest group order on disk.
    for (const { row, kase } of batch.flat()) {
      let result: HashCheck = {
        file: row.file,
        recordedSha256: row.sha256,
        status: "unavailable",
        run: false,
      };
      if (kase) {
        const { bytes, sha256 } = encodeCase(kase);
        const run = sha256 === row.sha256;
        result = { ...result, rebuiltSha256: sha256, status: run ? "match" : "mismatch", run };
        // fixture-secret-next-line: a private case, not a provisioned credential.
        await writeFile(path.join(run ? runnable : rejected, row.file), bytes, {
          flag: "wx",
          mode: 0o600,
        });
      }
      await appendFile(report, `${JSON.stringify(result)}\n`, { mode: 0o600 });
      results.push(result);
    }
  }
  return results;
}
