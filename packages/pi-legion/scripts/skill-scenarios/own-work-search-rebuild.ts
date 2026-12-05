import { appendFile, mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import { SearchIndex } from "./own-work-search-index";
import { applyVerdict } from "./own-work-search-judge";
import {
  groupRecordedCases,
  type RecordedCase,
  type RecordedJudge,
} from "./own-work-search-manifest";
import type { Case } from "./own-work-search-model";
import { type CaseDetails, caseDetails, encodeCase, SearchRecord } from "./own-work-search-record";
import { type Candidate, type Note, Replay } from "./own-work-search-replay";
import type { Sources } from "./own-work-search-sources";
import { RecordedVariantCache, rebuildVariant } from "./own-work-search-variants";

type RecordedBuild = { kase: Case; details: CaseDetails };

/** An act whose review the record's `## Left the record` section lists, by that review. */
type LeftAct = { left: string };

/** What the record holds for this act: that it left the record, where its `## Left the record`
 * section lists the act's review; else the verdict on its case rows, else in its `## Judges`
 * section. An act with a verdict keeps it: it is not judged again, and the record's cases keep
 * their classification. An act that left is neither judged nor made a case. */
export function recordedVerdict(
  candidate: Candidate,
  prior: readonly RecordedCase[] | undefined,
  judges: ReadonlyMap<string, RecordedJudge>,
  left: ReadonlyMap<string, string>
): RecordedJudge | LeftAct | undefined {
  if (!candidate.review) return undefined;
  const id = `Review${candidate.review.id}`;
  if (left.has(id)) return { left: id };
  return prior?.find((row) => row.verdict?.id === id)?.verdict ?? judges.get(id);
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

/** Rebuild one act's listed cases, in the record's order, each with the recorded judge's indexes,
 * and give each case built to `write`. `find` gives the act's candidate. False where the act is not
 * found or its reads fail, which is noted as `recorded-read`; a row whose case fails to build or to
 * be written is noted as `recorded-case`. */
export async function rebuildListed(
  index: SearchIndex,
  replay: Replay,
  rows: readonly RecordedCase[],
  find: () => Promise<Candidate | undefined>,
  note: Note,
  write: (row: RecordedCase, build: RecordedBuild) => Promise<void> | void
): Promise<boolean> {
  let candidate: Candidate | undefined;
  try {
    candidate = await find();
    if (!candidate || !(await replay.reconstruct(candidate.facts))) return false;
  } catch (error) {
    note("recorded-read", `${rows[0]?.file}: ${String(error)}`);
    return false;
  }
  const cache = new RecordedVariantCache(candidate);
  for (const row of rows) {
    try {
      const build = await buildRecordedCase(index, candidate, row, cache, note);
      if (build) await write(row, build);
    } catch (error) {
      note("recorded-case", `${row.file}: ${String(error)}`);
    }
  }
  return true;
}

async function rebuildGroup(index: SearchIndex, replay: Replay, group: RecordedCase[], note: Note) {
  const first = group[0];
  if (!first) return [];
  const kases = new Map<RecordedCase, Case>();
  await rebuildListed(
    index,
    replay,
    group,
    () => replay.forRecorded(first, group.find((row) => row.verdict)?.verdict?.id),
    note,
    (row, { kase }) => {
      kases.set(row, kase);
    }
  );
  return group.map((row) => ({ row, kase: kases.get(row) }));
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
