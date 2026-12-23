import { mkdir, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { fileURLToPath } from "node:url";
import { z } from "zod";
import type { OneModuleCopy, UnobservedLinkedPopulation } from "./one-module-copy";

export const COUNT_REPORT = "LEGION_TEST_COUNT_REPORT";

export const EvaluationLine = z.object({
  file: z.string(),
  pid: z.number(),
  frame: z.string(),
});
export type EvaluationLine = z.infer<typeof EvaluationLine>;

export type ContextKeyFamily = "mtime" | "omp-context";

export type RecordKey =
  | {
      readonly kind: "context";
      readonly family: ContextKeyFamily;
      readonly rank: number;
      readonly raw: string;
    }
  | {
      readonly kind: "native-asset";
      readonly raw: string;
    }
  | {
      readonly kind: "plain";
    }
  | {
      readonly kind: "unrecognized";
      readonly key: string;
    };

export type ParsedFrame =
  | {
      readonly ok: true;
      readonly frameLine: string;
      readonly location: string;
      readonly filePath: string;
      readonly key: RecordKey;
    }
  | {
      readonly ok: false;
      readonly reason: string;
      readonly raw: string;
    };

const ERROR_HEADER = /^Error(?::|\s|$)/;
const TRAILING_LINE_COL = /:\d+(?::\d+)?$/;
const DIGITS_ONLY = /^\d+$/;

function extractRawLocation(frameLine: string): string | undefined {
  let body = frameLine;
  if (body.startsWith("at ")) body = body.slice(3).trimStart();
  if (body.startsWith("async ")) body = body.slice(6).trimStart();
  if (body.startsWith("file://") || body.startsWith("/")) return body;
  if (!body.endsWith(")")) return undefined;
  let searchFrom = body.length - 1;
  while (searchFrom > 0) {
    const open = body.lastIndexOf(" (", searchFrom);
    if (open === -1) return undefined;
    const candidate = body.slice(open + 2, -1);
    if (candidate.startsWith("file://") || candidate.startsWith("/")) return candidate;
    searchFrom = open - 1;
  }
  return undefined;
}

function classifyQuery(rawQuery: string | null): RecordKey {
  if (rawQuery === null) return { kind: "plain" };
  if (rawQuery.length === 0) return { kind: "unrecognized", key: "?" };
  if (rawQuery.includes("&")) return { kind: "unrecognized", key: `?${rawQuery}` };
  const eq = rawQuery.indexOf("=");
  const name = eq === -1 ? rawQuery : rawQuery.slice(0, eq);
  const value = eq === -1 ? undefined : rawQuery.slice(eq + 1);
  if (name === "mtime" || name === "omp-context") {
    if (value !== undefined && DIGITS_ONLY.test(value)) {
      const rank = Number(value);
      if (Number.isSafeInteger(rank)) {
        return { kind: "context", family: name, rank, raw: `?${rawQuery}` };
      }
    }
    return { kind: "unrecognized", key: `?${rawQuery}` };
  }
  if (name === "omp-native-import") {
    return { kind: "native-asset", raw: `?${rawQuery}` };
  }
  return { kind: "unrecognized", key: `?${rawQuery}` };
}

export function parseEvaluationFrame(rawFrame: string): ParsedFrame {
  const lines = rawFrame
    .replace(/\r\n/g, "\n")
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line.length > 0);
  if (lines.length === 0) return { ok: false, reason: "empty frame", raw: rawFrame };
  const first = lines[0];
  let frameLine: string | undefined;
  if (first !== undefined && ERROR_HEADER.test(first)) {
    frameLine = lines[1];
    if (frameLine === undefined) {
      return { ok: false, reason: "missing stack frame line", raw: rawFrame };
    }
  } else {
    frameLine = first;
  }
  if (frameLine === undefined) return { ok: false, reason: "empty frame", raw: rawFrame };

  const rawLocation = extractRawLocation(frameLine);
  if (rawLocation === undefined) {
    return { ok: false, reason: "frame names no file location", raw: rawFrame };
  }
  const location = rawLocation.replace(TRAILING_LINE_COL, "");

  if (location.startsWith("file://")) {
    let url: URL;
    let filePath: string;
    try {
      url = new URL(location);
      if (url.protocol !== "file:") {
        return { ok: false, reason: "non-file URL in frame", raw: rawFrame };
      }
      filePath = fileURLToPath(url);
    } catch {
      return { ok: false, reason: "invalid file URL in frame", raw: rawFrame };
    }
    const hashIndex = location.indexOf("#");
    const queryIndex = location.indexOf("?");
    if (hashIndex !== -1) {
      const keyStart = queryIndex !== -1 && queryIndex < hashIndex ? queryIndex : hashIndex;
      return {
        ok: true,
        frameLine,
        location,
        filePath,
        key: { kind: "unrecognized", key: location.slice(keyStart) },
      };
    }
    const rawQuery = queryIndex === -1 ? null : location.slice(queryIndex + 1);
    return { ok: true, frameLine, location, filePath, key: classifyQuery(rawQuery) };
  }

  const hashIndex = location.indexOf("#");
  const queryIndex = location.indexOf("?");
  if (hashIndex !== -1) {
    const endOfPath = queryIndex !== -1 && queryIndex < hashIndex ? queryIndex : hashIndex;
    const filePath = location.slice(0, endOfPath);
    if (filePath.length <= 1) {
      return { ok: false, reason: "frame names root directory only", raw: rawFrame };
    }
    return {
      ok: true,
      frameLine,
      location,
      filePath,
      key: { kind: "unrecognized", key: location.slice(endOfPath) },
    };
  }
  const filePath = queryIndex === -1 ? location : location.slice(0, queryIndex);
  if (filePath.length <= 1) {
    return { ok: false, reason: "frame names root directory only", raw: rawFrame };
  }
  const rawQuery = queryIndex === -1 ? null : location.slice(queryIndex + 1);
  return { ok: true, frameLine, location, filePath, key: classifyQuery(rawQuery) };
}

export interface ContextEvaluationRecord {
  readonly family: ContextKeyFamily;
  readonly rank: number;
  readonly location: string;
  readonly frameLine: string;
}

export interface KeyedLocationRecord {
  readonly file: string;
  readonly location: string;
  readonly query?: string;
  readonly frameLine: string;
}

export interface IncompleteEvaluationRecord {
  readonly file: string;
  readonly reason: string;
  readonly key?: string;
  readonly rawFrame: string;
}

export interface ObservedFileReport {
  readonly total: number;
  readonly complete: boolean;
  readonly byContextRank: Readonly<Record<string, readonly ContextEvaluationRecord[]>>;
  readonly plain: readonly KeyedLocationRecord[];
  readonly nativeAsset: readonly KeyedLocationRecord[];
  readonly incomplete: readonly IncompleteEvaluationRecord[];
}

export interface CountReport {
  readonly pid: number;
  readonly totalLinesInProcess: number;
  readonly foreignPidLines: number;
  readonly complete: boolean;
  readonly observedFiles: Readonly<Record<string, ObservedFileReport>>;
  readonly plainRecords: readonly KeyedLocationRecord[];
  readonly nativeAssetRecords: readonly KeyedLocationRecord[];
  readonly incompleteRecords: readonly IncompleteEvaluationRecord[];
  readonly observedPopulation: {
    readonly count: number;
    readonly files: readonly string[];
  };
  readonly otherPopulations: {
    readonly declaration: {
      readonly count: number;
      readonly files: readonly string[];
    };
    readonly other: {
      readonly count: number;
    };
  };
  readonly unobservedLinkedPopulation: UnobservedLinkedPopulation;
}

export interface BuildCountReportInput {
  readonly copy: OneModuleCopy;
  readonly pid: number;
  readonly evaluations: readonly EvaluationLine[];
  readonly unobservedLinked: UnobservedLinkedPopulation;
}

export function buildCountReport(input: BuildCountReportInput): CountReport {
  const own = input.evaluations.filter((line) => line.pid === input.pid);
  const foreignPidLines = input.evaluations.length - own.length;

  interface MutableFileBucket {
    total: number;
    byContextRank: Map<string, ContextEvaluationRecord[]>;
    plain: KeyedLocationRecord[];
    nativeAsset: KeyedLocationRecord[];
    incomplete: IncompleteEvaluationRecord[];
  }

  const buckets = new Map<string, MutableFileBucket>();
  const getBucket = (file: string): MutableFileBucket => {
    let bucket = buckets.get(file);
    if (bucket === undefined) {
      bucket = {
        total: 0,
        byContextRank: new Map(),
        plain: [],
        nativeAsset: [],
        incomplete: [],
      };
      buckets.set(file, bucket);
    }
    return bucket;
  };

  const plainRecords: KeyedLocationRecord[] = [];
  const nativeAssetRecords: KeyedLocationRecord[] = [];
  const incompleteRecords: IncompleteEvaluationRecord[] = [];

  for (const line of own) {
    const bucket = getBucket(line.file);
    bucket.total += 1;
    const parsed = parseEvaluationFrame(line.frame);
    if (!parsed.ok) {
      const record: IncompleteEvaluationRecord = {
        file: line.file,
        reason: parsed.reason,
        rawFrame: parsed.raw,
      };
      bucket.incomplete.push(record);
      incompleteRecords.push(record);
      continue;
    }
    switch (parsed.key.kind) {
      case "context": {
        const rankKey = String(parsed.key.rank);
        const list = bucket.byContextRank.get(rankKey) ?? [];
        list.push({
          family: parsed.key.family,
          rank: parsed.key.rank,
          location: parsed.location,
          frameLine: parsed.frameLine,
        });
        bucket.byContextRank.set(rankKey, list);
        break;
      }
      case "plain": {
        const record: KeyedLocationRecord = {
          file: line.file,
          location: parsed.location,
          frameLine: parsed.frameLine,
        };
        bucket.plain.push(record);
        plainRecords.push(record);
        break;
      }
      case "native-asset": {
        const record: KeyedLocationRecord = {
          file: line.file,
          location: parsed.location,
          query: parsed.key.raw,
          frameLine: parsed.frameLine,
        };
        bucket.nativeAsset.push(record);
        nativeAssetRecords.push(record);
        break;
      }
      case "unrecognized": {
        const record: IncompleteEvaluationRecord = {
          file: line.file,
          reason: "unrecognized record key",
          key: parsed.key.key,
          rawFrame: parsed.frameLine,
        };
        bucket.incomplete.push(record);
        incompleteRecords.push(record);
        break;
      }
    }
  }

  const observedFiles: Record<string, ObservedFileReport> = {};
  for (const file of [...buckets.keys()].sort()) {
    const bucket = buckets.get(file);
    if (bucket === undefined) continue;
    const byContextRank: Record<string, readonly ContextEvaluationRecord[]> = {};
    for (const rankKey of [...bucket.byContextRank.keys()].sort((a, b) => Number(a) - Number(b))) {
      const records = bucket.byContextRank.get(rankKey);
      if (records !== undefined) byContextRank[rankKey] = records;
    }
    observedFiles[file] = {
      total: bucket.total,
      complete: bucket.incomplete.length === 0,
      byContextRank,
      plain: bucket.plain,
      nativeAsset: bucket.nativeAsset,
      incomplete: bucket.incomplete,
    };
  }

  return {
    pid: input.pid,
    totalLinesInProcess: own.length,
    foreignPidLines,
    complete: incompleteRecords.length === 0,
    observedFiles,
    plainRecords,
    nativeAssetRecords,
    incompleteRecords,
    observedPopulation: {
      count: input.copy.populations.executable.length,
      files: input.copy.populations.executable,
    },
    otherPopulations: {
      declaration: {
        count: input.copy.populations.declaration.length,
        files: input.copy.populations.declaration,
      },
      other: {
        count: input.copy.populations.other.length,
      },
    },
    unobservedLinkedPopulation: input.unobservedLinked,
  };
}

export async function writeCountReport(reportPath: string, report: CountReport): Promise<void> {
  await mkdir(path.dirname(reportPath), { recursive: true });
  await writeFile(reportPath, `${JSON.stringify(report, null, 2)}\n`, "utf8");
}
