// External-only artifact check, after all six cells. Reads actual per-compaction evidence;
// it does not open a manager, manufacture a missing row or replace a runtime observation.
import { createHash } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { z } from "zod";
import checks from "./resume-host-checks.json";
import { type HostHistoryCounts, RESUME_PROOF_ROOT } from "./resume-host-contract";

const output = process.env.LEGION_RESUME_PROOF_OUTPUT;
if (!output || !path.resolve(output).startsWith(`${RESUME_PROOF_ROOT}/`)) {
  throw new Error(
    "LEGION_RESUME_PROOF_OUTPUT must name the owned root containing all six cell directories"
  );
}
const Count = z.number().int().nonnegative();
const Digest = z.string().regex(/^[a-f0-9]{64}$/);
// The host's exact counters: a missing recovery count, or one this schema does not name, fails.
const Loads: z.ZodType<HostHistoryCounts> = z.strictObject({
  partial: Count,
  full: Count,
  history: Count,
  recovery: Count,
});
const Observation = z.object({
  phase: z.string(),
  loaded: z.boolean(),
  fences: Count,
  loads: Loads,
  fenceOperations: z.record(z.string(), Count),
  fallbacks: z.record(z.string(), Count),
  recordDigest: z.string().optional(),
});
const Event = Observation.omit({ phase: true }).extend({
  event: z.string(),
  hook: z.string().optional(),
  extension: z.string().optional(),
});
const Row = z.object({
  fixture: Digest,
  hour: Count,
  compaction: z.string().min(1),
  admitted: z.literal(true),
  bytes: Count,
  compressedStateBytes: Count,
  idSet: z.literal(true),
  encodedRecord: z.string().min(1),
  carryDigest: Digest,
  reducerDigest: Digest,
  firstKeptId: z.string().min(1),
  witnesses: z.record(z.string(), z.array(z.string()).nonempty()),
  cards: Count,
  hourlyTurns: Count,
  gatePosts: z.array(z.object({ question: z.string().min(1) })).length(4),
  gateReviews: z.object({
    charter: z.array(z.unknown()).length(4),
    rules: z.array(z.unknown()).length(4),
  }),
  host: z.object({
    observations: z.array(Observation).nonempty(),
    trace: z.array(Event).nonempty(),
  }),
});
const EncodedRecord = z.object({
  ids: z.object({
    filters: z.array(z.object({ bits: z.string(), count: Count, capacity: Count })),
  }),
  reducers: z.object({ digest: Digest, states: z.record(z.string(), z.string()) }),
  carried: z.array(
    z.object({ entry: z.object({ id: z.string() }).passthrough(), onPath: z.boolean() })
  ),
});
const summaries: {
  cell: string;
  records: number;
  cards: number;
  hourlyTurns: number;
  maxEncodedUtf8Bytes: number;
}[] = [];
for (const cell of checks.recordAccounting.cells) {
  const name = `${cell.days}d-${cell.cardsPerHour}cards`;
  const directory = path.join(output, name);
  const text = await readFile(path.join(directory, "compactions.jsonl"), "utf8");
  if (!text.endsWith("\n")) throw new Error(`${name}: a compaction row is unfinished`);
  const rows = text
    .split("\n")
    .filter(Boolean)
    .map((line) => Row.parse(JSON.parse(line)));
  if (rows.length !== cell.records)
    throw new Error(`${name}: got ${rows.length}, require ${cell.records} actual records`);
  const ids = new Set<string>();
  const inputs = z
    .object({
      envoy: z.string(),
      legion: z.string(),
      answerWordsSha256: Digest,
      gateQuestionSha256: Digest,
    })
    .parse(JSON.parse(await readFile(path.join(directory, "inputs.json"), "utf8")));
  for (const [index, row] of rows.entries()) {
    const hour = (index + 1) * 4;
    if (
      row.hour !== hour ||
      row.cards !== hour * cell.cardsPerHour ||
      row.hourlyTurns !== hour * 4
    ) {
      throw new Error(`${name} cut ${index + 1}: the actual cadence is incomplete`);
    }
    if (ids.has(row.compaction))
      throw new Error(`${name}: compaction ${row.compaction} was counted twice`);
    ids.add(row.compaction);
    const stored = JSON.parse(row.encodedRecord);
    const record = EncodedRecord.parse(stored);
    const encodedBytes = Buffer.byteLength(row.encodedRecord, "utf8");
    const compressedBytes = Object.values(record.reducers.states).reduce(
      (sum, state) => sum + Buffer.from(state, "base64").byteLength,
      0
    );
    // Validate first, but hash the original JSON member order, not the schema's projected object.
    const carriedDigest = createHash("sha256").update(JSON.stringify(stored.carried)).digest("hex");
    if (
      encodedBytes !== row.bytes ||
      compressedBytes !== row.compressedStateBytes ||
      record.reducers.digest !== row.reducerDigest ||
      carriedDigest !== row.carryDigest
    ) {
      throw new Error(
        `${name} hour ${hour}: the logged measurements differ from the actual encoded record`
      );
    }
    const carriedIds = new Set(record.carried.map((item) => item.entry.id));
    for (const [family, witnesses] of Object.entries(row.witnesses)) {
      if (witnesses.some((id) => carriedIds.has(id))) {
        throw new Error(`${name} hour ${hour}: a raw ${family} producer body was carried`);
      }
    }
    if (row.bytes >= checks.recordAccounting.maxEncodedUtf8BytesExclusive) {
      throw new Error(`${name} hour ${hour}: encoded UTF-8 record is ${row.bytes} bytes`);
    }
    if (
      row.compressedStateBytes === 0 ||
      row.compressedStateBytes >= row.bytes ||
      Object.keys(row.witnesses).length === 0
    ) {
      throw new Error(
        `${name} hour ${hour}: missing actual compressed states or producer witnesses`
      );
    }
    const admission = row.host.trace.find((event) => event.event === "admission");
    const boundary = row.host.trace.findIndex((event) => event.event === "provider.request");
    if (!admission || admission.loaded || boundary < 0)
      throw new Error(`${name} hour ${hour}: no partial admission/provider boundary`);
    const throughBoundary = row.host.trace.slice(0, boundary + 1);
    for (const event of throughBoundary) {
      if (
        event.loaded ||
        event.fences !== 0 ||
        event.loads.partial !== 1 ||
        event.loads.full !== 0 ||
        event.loads.history !== 0 ||
        event.loads.recovery !== 0 ||
        Object.keys(event.fallbacks).length !== 0
      ) {
        throw new Error(
          `${name} hour ${hour}: an actual host event did not remain partial through its first request`
        );
      }
    }
    for (const entry of [inputs.envoy, inputs.legion]) {
      for (const event of ["hook.begin", "hook.end"]) {
        if (
          throughBoundary.filter(
            (item) =>
              item.event === event && item.hook === "session_start" && item.extension === entry
          ).length !== 1
        ) {
          throw new Error(`${name} hour ${hour}: ${entry} has no single real ${event}`);
        }
      }
    }
    if (
      !row.host.observations.some(
        (item) => item.phase === "session_start" && item.recordDigest === row.reducerDigest
      )
    ) {
      throw new Error(`${name} hour ${hour}: the actual host did not admit this measured record`);
    }
  }
  for (const cut of [1, Math.ceil(cell.days * 3), cell.records]) {
    const comparison = z
      .object({
        partial: z.object({ trace: z.array(Event).nonempty() }),
        full: z.object({ trace: z.array(Event).nonempty() }),
        requests: z.array(z.unknown()).nonempty(),
        fullCoverage: z.object({ storedBytes: Count, coveredBeforeAdmission: Count }),
        partialBuiltRecord: EncodedRecord,
        fullBuiltRecord: EncodedRecord,
      })
      .parse(
        JSON.parse(await readFile(path.join(directory, `cut-${cut}-comparison.json`), "utf8"))
      );
    if (
      !comparison.full.trace.some((event) => event.event === "admission" && event.loaded) ||
      comparison.fullCoverage.storedBytes !== comparison.fullCoverage.coveredBeforeAdmission
    ) {
      throw new Error(`${name} cut ${cut}: no independent complete-history request comparison`);
    }
    if (
      JSON.stringify(comparison.partialBuiltRecord) !== JSON.stringify(comparison.fullBuiltRecord)
    ) {
      throw new Error(`${name} cut ${cut}: composed and independently rebuilt host records differ`);
    }
  }
  const final = rows.at(-1)!;
  if (final.cards !== cell.cards)
    throw new Error(`${name}: final card accounting differs from the required cell`);
  summaries.push({
    cell: name,
    records: rows.length,
    cards: final.cards,
    hourlyTurns: final.hourlyTurns,
    maxEncodedUtf8Bytes: Math.max(...rows.map((row) => row.bytes)),
  });
}
const total = summaries.reduce((sum, row) => sum + row.records, 0);
if (total !== checks.recordAccounting.totalRequiredRecords || total !== 270) {
  throw new Error(`require all 270 actual records, got ${total}`);
}
const result = {
  cells: summaries,
  totalRequiredRecords: checks.recordAccounting.totalRequiredRecords,
  actualRecords: total,
};
await writeFile(path.join(output, "270-record-accounting.json"), JSON.stringify(result, null, 2));
console.log(JSON.stringify(result));
