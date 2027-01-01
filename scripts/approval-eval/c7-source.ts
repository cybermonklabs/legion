import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { z } from "zod";
import type { C7SourceReading } from "./c7-production";
import { replayNanoseconds } from "./replay-time";

const Plants = z.object({
  items: z.array(
    z.object({
      id: z.string().min(1),
      item: z.string().min(1),
      sourceItem: z.string().min(1).optional(),
    })
  ),
});
const Event = z.object({
  type: z.literal("event"),
  item: z.string().min(1),
  action: z.enum(["arrival", "close"]),
  source_at: z.string().min(1),
  source_type: z.string().min(1),
  actor: z.object({ kind: z.string(), id: z.string() }).nullable().optional(),
});

export interface C7SourceResult {
  reading: C7SourceReading;
  unread: string[];
}

function instant(value: string, label: string): bigint {
  const at = replayNanoseconds(value);
  if (at === null) throw new Error(`${label} ${value} is not a time`);
  return at;
}

function row(value: unknown): Record<string, unknown> {
  return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {};
}

function coverageStart(journal: readonly unknown[], end: bigint, until: string): bigint {
  let start: bigint | undefined;
  let completed: { start: bigint; end: bigint } | undefined;
  for (const value of journal) {
    const line = row(value);
    if (line.type !== "window") continue;
    if (typeof line.observed_at !== "string")
      throw new Error("A journal window needs an observation time");
    const at = instant(line.observed_at, `the window ${line.phase}`);
    if (line.phase === "start") {
      if (start !== undefined || (completed && at < completed.end))
        throw new Error("A journal window start is out of order");
      start = at;
    } else {
      if (line.phase !== "end" || start === undefined || at < start)
        throw new Error("A journal window end needs its earlier window start");
      completed = { start: completed?.end === start ? completed.start : start, end: at };
      if (completed.start <= end && end <= completed.end) return completed.start;
      start = undefined;
    }
  }
  throw new Error(`the journal's window does not reach ${until}`);
}

export function c7SourceReading(
  plantsValue: unknown,
  journal: readonly unknown[],
  until: string
): C7SourceResult {
  const plants = Plants.parse(plantsValue);
  const end = instant(until, "--until");
  const coveredFrom = coverageStart(journal, end, until);
  const events = journal
    .filter((value) => row(value).type === "event")
    .map((value) => Event.parse(value));
  const unread: string[] = [];
  const items = plants.items.flatMap((plant) => {
    const seen = events.filter((event) => event.item === plant.sourceItem);
    const arrivals = seen
      .filter((event) => event.action === "arrival")
      .map((event) => instant(event.source_at, "a planted item's arrival"))
      .filter((arrival) => arrival <= end);
    if (arrivals.length === 0) {
      unread.push(plant.id);
      return [];
    }
    if (arrivals.some((arrival) => arrival < coveredFrom))
      throw new Error(
        `the journal has no continuous window from ${plant.id}'s arrival to ${until}`
      );
    const acts = seen
      .filter(
        (event) => event.action === "close" && instant(event.source_at, "an event time") <= end
      )
      .map((event) => ({
        at: event.source_at,
        actor: event.actor ? `${event.actor.kind}:${event.actor.id}` : "unknown",
        act: event.source_type,
      }));
    return [{ item: plant.item, acts }];
  });
  return { reading: { items }, unread };
}

async function runC7Source(argv: string[]): Promise<number> {
  const { values } = parseArgs({
    args: argv,
    options: {
      plants: { type: "string" },
      journal: { type: "string" },
      until: { type: "string" },
      out: { type: "string" },
    },
  });
  if (!values.plants || !values.journal || !values.until || !values.out)
    throw new Error("--plants, --journal, --until and --out are required");
  const journal = (await readFile(values.journal, "utf8"))
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  const result = c7SourceReading(
    JSON.parse(await readFile(values.plants, "utf8")),
    journal,
    values.until
  );
  await Bun.write(values.out, JSON.stringify(result.reading, null, 2));
  console.log(
    `read ${result.reading.items.length} planted items; unread ${result.unread.length}${result.unread.length ? `: ${result.unread.join(", ")}` : ""}`
  );
  return 0;
}

if (import.meta.main) {
  try {
    process.exit(await runC7Source(Bun.argv.slice(2)));
  } catch (error) {
    console.error(error instanceof Error ? error.message : "Cannot read the C7 source journal");
    process.exit(2);
  }
}
