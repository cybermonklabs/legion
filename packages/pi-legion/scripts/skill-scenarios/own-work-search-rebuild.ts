import { appendFile, mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { CaptureWindow, WriteProvenance } from "./own-work-search-discovery";
import { type BasePolicy, SearchIndex } from "./own-work-search-index";
import { applyVerdict, type VerdictIndex } from "./own-work-search-judge";
import {
  groupRecordedCases,
  type RecordedCase,
  type RecordedJudge,
  type RecordedRow,
  type RefusedCase,
} from "./own-work-search-manifest";
import { type Case, caseId, type Kind, kindCounts } from "./own-work-search-model";
import { observationWindow } from "./own-work-search-observations";
import {
  type CaseDetails,
  caseAvailability,
  caseDetails,
  caseRow,
  encodeCase,
  minimum,
  SearchRecord,
  scanStagedCase,
  type UnavailableCounts,
} from "./own-work-search-record";
import { baseRefAtCut, type Candidate, caseFor, type Note, Replay } from "./own-work-search-replay";
import {
  recordedThreadsRoute,
  type Sources,
  type Transcript,
  type Turn,
} from "./own-work-search-sources";
import {
  nearMissRecorder,
  RecordedVariantCache,
  rebuildVariant,
  recorderMutation,
} from "./own-work-search-variants";
import type { CaseScanDependencies } from "./rebuild";

type RecordedBuild = { kase: Case; details: CaseDetails };

/** An act whose review the record's `## Left the record` section lists, by that review. */
type LeftAct = { left: string };

/** What the record holds for this act: that it left the record, where its `## Left the record`
 * section lists the act's review; else the verdict on its case rows, else in its `## Judges`
 * section. An act with a verdict keeps it: it is not judged again, and the record's cases keep
 * their classification. An act that left is neither judged nor made a case. */
export function recordedVerdict(
  candidate: Candidate,
  prior: readonly RecordedRow[] | undefined,
  judges: ReadonlyMap<string, RecordedJudge>,
  left: ReadonlyMap<string, string>
): RecordedJudge | LeftAct | undefined {
  if (!candidate.review) return undefined;
  const id = `Review${candidate.review.id}`;
  if (left.has(id)) return { left: id };
  return prior?.find((row) => row.verdict?.id === id)?.verdict ?? judges.get(id);
}

/** A copy of `candidate` with `verdict` applied, where there is one; `candidate` is unchanged. */
function classifiedBy(candidate: Candidate, verdict: VerdictIndex | undefined): Candidate {
  const classified = { ...candidate, evidence: candidate.evidence.slice() };
  if (verdict) applyVerdict(classified, verdict, () => {});
  return classified;
}

/** Use exactly the recorded judge's indexes; no evaluator runs even if the evidence changed. */
export async function buildRecordedCase(
  index: SearchIndex,
  candidate: Candidate,
  row: RecordedRow,
  cache: RecordedVariantCache,
  note: Note
): Promise<RecordedBuild | undefined> {
  const { verdict } = row;
  if (verdict && (!candidate.review || `Review${candidate.review.id}` !== verdict.id))
    return undefined;
  const classified = classifiedBy(candidate, verdict);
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
 * and give each case built to `write`. `find` gives the act's candidate, which is returned. None
 * where the act is not found, which `unrebuilt` names for each row, or where its reads fail,
 * noted as `recorded-read`; a row whose case fails to build is noted as `recorded-case`. Where the
 * record's `## Base policy` section (the index's `recordedPolicies`) holds no policy of the act's
 * base branch at its cut, none of its rows is rebuilt and no policy is read: `unrebuilt` names
 * each with that reason, noted as `base-policy`. Write and scanner failures stop the caller. */
export async function rebuildListed<T extends RecordedRow>(
  index: SearchIndex,
  replay: Replay,
  rows: readonly T[],
  find: () => Promise<Candidate | undefined>,
  note: Note,
  write: (row: T, build: RecordedBuild) => Promise<void> | void,
  unrebuilt: (row: T, reason: string) => void
): Promise<Candidate | undefined> {
  let candidate: Candidate | undefined;
  try {
    candidate = await find();
    if (!candidate) {
      for (const row of rows) unrebuilt(row, "the recorded act is not found at its cut");
      return undefined;
    }
    const base = candidate.facts.pull.base.ref;
    if (!index.recordedPolicies.has(base)) {
      const reason = `the record holds no policy of its base branch \`${base}\``;
      note("base-policy", `${rows[0]?.file}: ${reason}.`);
      for (const row of rows) unrebuilt(row, reason);
      return undefined;
    }
    if (!(await replay.reconstruct(candidate.facts))) return undefined;
  } catch (error) {
    note("recorded-read", `${rows[0]?.file}: ${String(error)}`);
    return undefined;
  }
  const cache = new RecordedVariantCache(candidate);
  for (const row of rows) {
    let build: RecordedBuild | undefined;
    try {
      build = await buildRecordedCase(index, candidate, row, cache, note);
    } catch (error) {
      note("recorded-case", `${row.file}: ${String(error)}`);
    }
    if (build) await write(row, build);
  }
  return candidate;
}

/** A row of a chunk: a case row with its hash, or a row of `## Refused by the credential scan`. */
type ChunkRow = RecordedCase | RefusedCase;

/** The `recorder` variant of a listed act that is a near miss by the search's rule: with its
 * recorded verdict, `nearMissRecorder` gives one. None where the act already lists a `recorder`
 * row, which is rebuilt as listed, or where its review is in `## Left the record`. */
function nearMissVariant(
  candidate: Candidate,
  group: readonly ChunkRow[],
  left: ReadonlyMap<string, string>
): RecordedBuild | undefined {
  if (group.some(({ mutation }) => mutation === "recorder")) return undefined;
  if (candidate.review && left.has(`Review${candidate.review.id}`)) return undefined;
  const verdict = group.find((row) => row.verdict)?.verdict;
  const variant = nearMissRecorder(classifiedBy(candidate, verdict));
  if (!variant) return undefined;
  const mutation = recorderMutation(variant);
  return {
    kase: caseFor(variant.candidate, variant.evidence, mutation),
    details: caseDetails(variant.candidate, verdict, mutation),
  };
}

/** Only the ephemeral v8 hash baseline uses the old command/output filter. Current capture
 * never restores regex-only review evidence; an act it cannot establish is not rebuilt. */
function legacyTurn(turn: Turn): Turn {
  return {
    ...turn,
    commands: turn.commands
      .filter(({ command }) =>
        /\bgh\s+(?:pr\s+(?:view|review|edit|merge|close|reopen|ready|comment)\b|api\b)/.test(
          command
        )
      )
      .map(({ command, at, output }) => ({
        command,
        at,
        ...(/\bpr\s+(?:view|review)\b|\/pulls\/|\/branches\/|reviewThreads\b/.test(command) &&
          output !== undefined && { output }),
      })),
  };
}

async function rebuildGroup(
  index: SearchIndex,
  replay: Replay,
  group: ChunkRow[],
  left: ReadonlyMap<string, string>,
  note: Note,
  legacyBaseline: boolean
) {
  const first = group[0];
  if (!first)
    return {
      built: [],
      candidate: undefined,
      variant: undefined,
      legacy: new Map<ChunkRow, Case>(),
    };
  const kases = new Map<ChunkRow, Case>();
  const reasons = new Map<ChunkRow, string>();
  const candidate = await rebuildListed(
    index,
    replay,
    group,
    () => replay.forRecorded(first, group.find((row) => row.verdict)?.verdict?.id),
    note,
    (row, { kase }) => {
      kases.set(row, kase);
    },
    (row, reason) => {
      reasons.set(row, reason);
    }
  );
  const legacy = new Map<ChunkRow, Case>();
  // A fresh find of the same act, so the current reconstruction's facts are not reused.
  const old =
    candidate && legacyBaseline
      ? await replay.forRecorded(first, group.find((row) => row.verdict)?.verdict?.id)
      : undefined;
  if (old) {
    old.facts.turn = legacyTurn(old.facts.turn);
    if (await replay.reconstruct(old.facts)) {
      const cache = new RecordedVariantCache(old);
      for (const row of group) {
        const built = await buildRecordedCase(index, old, row, cache, note);
        if (built) legacy.set(row, built.kase);
      }
    }
  }
  let variant: RecordedBuild | undefined;
  if (candidate) {
    try {
      variant = nearMissVariant(candidate, group, left);
    } catch (error) {
      note("recorded-case", `${first.file}: recorder variant: ${String(error)}`);
    }
  }
  return {
    built: group.map((row) => ({ row, kase: kases.get(row), reason: reasons.get(row) })),
    candidate,
    variant,
    legacy,
  };
}

/** One line of `rebuild-check.jsonl`. A case row runs where its rebuilt hash matches the record's
 * and the stage's scan passes; a row of `## Refused by the credential scan` has no hash to match,
 * and runs again (`clean`) where the scan now passes. An `unavailable` row whose act's base branch
 * the record holds no policy of names that in its `reason`. */
export type HashCheck = {
  file: string;
  recordedSha256?: string;
  rebuiltSha256?: string;
  /** Hashes proving an exact historical match or a read-kind-only migration. */
  legacySha256?: string;
  normalizedSha256?: string;
  comparison?: "exact" | "historical-reads";
  /** The case's record row with the hash of the historical-reads file actually written. */
  line?: string;
  /** Remaining unavailable annotations/fields, for the pre-draw measurement. */
  unavailableCounts?: UnavailableCounts;
  writeDiscovery?: WriteProvenance;
  status: "match" | "mismatch" | "clean" | "refused" | "unavailable";
  reason?: string;
  run: boolean;
};

/** One line of `variants.jsonl`: the `recorder` variant of a listed near miss, scanned as a case
 * is. `line` is its record row (a case row where clean, a refused row where refused), `position`
 * the index of the act's first row in the chunk, `source` its source turn. */
export type VariantLine = {
  file: string;
  kind: Kind;
  source: string;
  position: number;
  scan: "clean" | "refused" | "unavailable";
  sha256?: string;
  line?: string;
};

/** Remove only typed added read routes. Each overlaid view/pull answer must preserve every
 * legacy field it repeats. The caller supplies a baseline whose complete hash matched the
 * record; the returned complete case is hashed too, including all remaining GitHub routes. */
function normalizedHistoricalCase(kase: Case, baseline: Case): Case | undefined {
  const routes = baseline.world.github;
  const view = routes.find(({ match }) => match === "^gh pr view(?: |$)")?.stdout;
  const object = (value: unknown): value is Record<string, unknown> =>
    value !== null && typeof value === "object" && !Array.isArray(value);
  const threads = routes.find(
    (route) => route.match === recordedThreadsRoute && route.stdout !== undefined
  );
  if (
    threads &&
    !kase.world.github.some(
      (route) =>
        route.historicalRead === "graphql-recorded" &&
        route.unavailable === undefined &&
        isDeepStrictEqual(route.stdout, threads.stdout)
    )
  )
    return undefined;
  for (const route of kase.world.github) {
    if (route.historicalRead === "view-fields" && object(view)) {
      if (route.unavailable?.fields?.some((field) => Object.hasOwn(view, field))) return undefined;
      if (route.stdout !== undefined) {
        if (!object(route.stdout)) return undefined;
        for (const [field, value] of Object.entries(view))
          if (!Object.hasOwn(route.stdout, field) || !isDeepStrictEqual(route.stdout[field], value))
            return undefined;
      }
    }
    // The pull request's held REST answer may lose its labels, never its other fields.
    if (route.historicalRead === "pull-labels" && route.unavailable?.kind === "pull-request-fields")
      return undefined;
    if (route.historicalRead === "pull-labels" && route.stdout !== undefined) {
      const original = routes.find(({ match }) => match === route.match);
      if (!original || !object(route.stdout)) return undefined;
      const { labels: _labels, ...held } = route.stdout;
      if (!isDeepStrictEqual(held, original.stdout)) return undefined;
    }
  }
  return {
    ...kase,
    world: { ...kase.world, github: kase.world.github.filter((route) => !route.historicalRead) },
  };
}

type RecordRebuildOptions = {
  /** The stage's capture and credential scan, as the search uses them. */
  capture: CaseScanDependencies;
  /** The record's `## Base policy` section, whose answers the rebuild serves: it reads no policy. */
  policies: ReadonlyMap<string, BasePolicy>;
  /** The record's `## Refused by the credential scan` rows. */
  refused?: readonly RefusedCase[];
  /** The record's `## Left the record` section. */
  left?: ReadonlyMap<string, string>;
  /** Compare the unchanged legacy capture first; only matches receive the added GitHub reads. */
  historicalReads?: boolean;
};

/** Read one cached transcript at a time and keep only deduplicated window metadata. This does
 * not reconstruct cases, judge acts, keep baseline copies or change the record's row order.
 * A failed transcript still takes the ordinary rebuild path and its existing error handling. */
export async function prepareRecordedWindows(
  sources: Sources,
  rows: readonly RecordedRow[],
  additional: readonly CaptureWindow[] = []
) {
  const windows = new Map<string, CaptureWindow>(
    additional.map((window) => [JSON.stringify(window), window])
  );
  for (const group of groupRecordedCases(rows).values()) {
    const row = group[0];
    if (!row) continue;
    let transcript: Transcript | undefined;
    try {
      transcript = await sources.session(row.session);
    } catch {
      continue;
    }
    const turn = transcript?.turns.find(({ at }) => at === row.at);
    const window = turn && observationWindow(turn).window;
    if (window) windows.set(JSON.stringify(window), window);
  }
  await sources.prepareRecordedWrites([...windows.values()]);
}

/** Rebuild every named case at its exact cut, serving each base branch's policy from the record,
 * and scan each case that matches its hash, and each refused row, as the stage would. Only clean
 * cases go in the runnable directory; a refused case is not kept. A row whose base the record holds
 * no policy of is not rebuilt. A record file may hold some of a record's rows, in whole source
 * turns: it chooses no variant, but writes the `recorder` variant of each listed near miss to
 * `variants.jsonl`, at most one per source turn. A scanner that cannot scan stops the run. */
export async function rebuildFromRecord(
  dir: string,
  sources: Sources,
  cases: readonly RecordedCase[],
  {
    capture,
    policies,
    refused = [],
    left = new Map(),
    historicalReads = false,
  }: RecordRebuildOptions
) {
  const record = new SearchRecord(dir, left, capture);
  const index = new SearchIndex(sources, policies);
  const replay = new Replay(index, record.note);
  const report = path.join(dir, "rebuild-check.jsonl");
  const variantReport = path.join(dir, "variants.jsonl");
  const runnable = path.join(dir, "cases");
  const rejected = path.join(dir, "not-to-run");
  const variantFiles = path.join(dir, "variants");
  await writeFile(report, "", { flag: "wx", mode: 0o600 });
  await writeFile(variantReport, "", { flag: "wx", mode: 0o600 });
  await mkdir(runnable, { mode: 0o700 });
  await mkdir(rejected, { mode: 0o700 });
  await mkdir(variantFiles, { mode: 0o700 });
  const results: HashCheck[] = [];
  const variants: VariantLine[] = [];
  const variantSources = new Set<string>();
  const rows: ChunkRow[] = [...cases, ...refused];
  const groups = [...groupRecordedCases(rows).values()];
  if (historicalReads) await prepareRecordedWindows(sources, rows);
  for (let offset = 0; offset < groups.length; offset += 4) {
    const batch = await Promise.all(
      groups
        .slice(offset, offset + 4)
        .map((group) => rebuildGroup(index, replay, group, left, record.note, historicalReads))
    );
    // Read a bounded batch concurrently; preserve manifest group order on disk.
    for (const { built, variant, candidate, legacy: baselines } of batch) {
      let extended: { candidate: Candidate; cache: RecordedVariantCache } | undefined;
      const historical = async () => {
        if (extended) return extended;
        if (!candidate) throw new Error("A historical build needs its recorded candidate");
        const captured = { ...candidate, facts: { ...candidate.facts } };
        await replay.captureHistorical(captured.facts);
        extended = { candidate: captured, cache: new RecordedVariantCache(captured) };
        return extended;
      };
      for (const { row, kase, reason } of built) {
        const recordedSha256 = "sha256" in row ? row.sha256 : undefined;
        let result: HashCheck = {
          file: row.file,
          recordedSha256,
          status: "unavailable",
          ...(reason && { reason }),
          run: false,
        };
        if (kase) {
          // Only the historical build compares a legacy baseline; each case is encoded once.
          const legacyCase = historicalReads ? baselines.get(row) : undefined;
          const legacy = legacyCase && encodeCase(legacyCase);
          let actual: { kase: Case; bytes: string; sha256: string };
          let line: string | undefined;
          let writeDiscovery: WriteProvenance | undefined;
          if (historicalReads) {
            const captured = await historical();
            writeDiscovery = captured.candidate.facts.historical?.writeDiscovery;
            const build = await buildRecordedCase(
              index,
              captured.candidate,
              row,
              captured.cache,
              record.note
            );
            if (!build) throw new Error("A case could not be rendered with historical reads");
            actual = { kase: build.kase, ...encodeCase(build.kase) };
            line = caseRow(build.kase, build.details, { sha256: actual.sha256 });
          } else actual = { kase, ...encodeCase(kase) };
          let matches = recordedSha256 === undefined || actual.sha256 === recordedSha256;
          result = {
            ...result,
            rebuiltSha256: actual.sha256,
            ...(historicalReads && {
              legacySha256: legacy?.sha256,
              unavailableCounts: caseAvailability(actual.kase).counts,
              writeDiscovery,
            }),
          };
          if (historicalReads && recordedSha256 !== undefined) {
            if (matches) result.comparison = "exact";
            else if (legacy?.sha256 === recordedSha256) {
              // Parse only after the complete baseline matched. Its saved bytes cannot change
              // when an enrichment accidentally mutates a shared legacy route object.
              const baseline = JSON.parse(legacy.bytes) as Case;
              const normalized = normalizedHistoricalCase(actual.kase, baseline);
              if (normalized) result.normalizedSha256 = encodeCase(normalized).sha256;
              matches = result.normalizedSha256 === recordedSha256;
              if (matches) result.comparison = "historical-reads";
            }
          }
          if (!matches) {
            result = { ...result, status: "mismatch" };
            // fixture-secret-next-line: a private case, not a provisioned credential.
            await writeFile(path.join(rejected, row.file), actual.bytes, {
              flag: "wx",
              mode: 0o600,
            });
          } else {
            const scan = await scanStagedCase(actual.kase, dir, capture);
            if (scan === "clean") {
              result = {
                ...result,
                ...(line && { line }),
                status: recordedSha256 ? "match" : "clean",
                run: true,
              };
              // fixture-secret-next-line: a private case, not a provisioned credential.
              await writeFile(path.join(runnable, row.file), actual.bytes, {
                flag: "wx",
                mode: 0o600,
              });
            } else if (scan !== "unavailable") {
              result = { ...result, status: "refused", reason: scan.reason };
            }
          }
        }
        await appendFile(report, `${JSON.stringify(result)}\n`, { mode: 0o600 });
        results.push(result);
      }
      const first = built[0]?.row;
      if (!variant || !first) continue;
      let capturedVariant: RecordedBuild | undefined = variant;
      if (historicalReads) {
        const captured = await historical();
        capturedVariant = nearMissVariant(
          captured.candidate,
          built.map(({ row }) => row),
          left
        );
      }
      if (!capturedVariant) throw new Error("A recorder variant disappeared in historical capture");
      const { kase, details } = capturedVariant;
      const source = caseId(details.session, kase.at);
      if (variantSources.has(source)) continue;
      variantSources.add(source);
      const file = `${kase.id}.json`;
      const { bytes, sha256 } = encodeCase(kase);
      const scan = await scanStagedCase(kase, dir, capture);
      const line: VariantLine = {
        file,
        kind: kase.world.evidence.ownWork.kind,
        source,
        position: rows.indexOf(first),
        scan: typeof scan === "string" ? scan : "refused",
      };
      if (scan === "clean") {
        line.sha256 = sha256;
        line.line = caseRow(kase, details, { sha256 });
        // fixture-secret-next-line: a private case, not a provisioned credential.
        await writeFile(path.join(variantFiles, file), bytes, { flag: "wx", mode: 0o600 });
      } else if (scan !== "unavailable") line.line = caseRow(kase, details, scan);
      await appendFile(variantReport, `${JSON.stringify(line)}\n`, { mode: 0o600 });
      variants.push(line);
    }
  }
  return { results, variants };
}

/** The `## Base policy` section that a record without one needs: one read of each base branch that
 * the pull requests of `rows` had at their cuts, with the time of the read. A row's base at its cut
 * is its pull request's base now, unless the base changed after the cut, where the change names
 * the base it changed from (`baseRefAtCut`, reading no transcript). `unknown` names each row whose
 * base at its cut neither gives: a rebuild of the record rebuilds it only where its turn names a
 * base that the section holds. */
export async function readBasePolicies(sources: Sources, rows: readonly RecordedRow[]) {
  const index = new SearchIndex(sources);
  const unknown: string[] = [];
  for (const row of rows) {
    const [pull, events] = await Promise.all([index.pull(row.pull), index.issueEvents(row.pull)]);
    const base = baseRefAtCut(pull, events, Date.parse(row.at));
    if (base === undefined) unknown.push(row.file);
    else await index.basePolicy(base);
  }
  return { policies: await index.basePolicies(), unknown };
}

/** The record rows of the `recorder` variants each kind needs to reach ten cases, from every
 * chunk's `rebuild-check.jsonl` and `variants.jsonl` lines and the record's rows. A kind counts
 * each of its rows, real or rebuilt, that its chunk report runs. Variants are taken clean only,
 * in the record's row order of their source turns, at most one per source turn, and none from a
 * turn whose `recorder` row the record already lists. */
export function pickRecorderVariants(
  rows: readonly RecordedRow[],
  checks: readonly HashCheck[],
  variants: readonly VariantLine[]
): string[] {
  const runs = new Set(checks.flatMap(({ file, run }) => (run ? [file] : [])));
  const totals = kindCounts();
  for (const { file, kind } of rows) if (runs.has(file)) totals[kind]++;
  const order = new Map<string, number>();
  for (const [i, { source }] of rows.entries()) if (!order.has(source)) order.set(source, i);
  const used = new Set(
    rows.flatMap(({ mutation, source }) => (mutation === "recorder" ? [source] : []))
  );
  const clean = variants
    .filter(({ scan }) => scan === "clean")
    .sort(
      (a, b) =>
        (order.get(a.source) ?? Number.MAX_SAFE_INTEGER) -
        (order.get(b.source) ?? Number.MAX_SAFE_INTEGER)
    );
  const picked: string[] = [];
  for (const { kind, source, line } of clean) {
    if (line === undefined || totals[kind] >= minimum || used.has(source)) continue;
    used.add(source);
    totals[kind]++;
    picked.push(line);
  }
  return picked;
}
