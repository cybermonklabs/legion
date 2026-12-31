import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { z } from "zod";
import type { C7SourceReading } from "./c7-production";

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

function instant(value: string, label: string): number {
  const at = Date.parse(value.replace(/(\.\d{3})\d+Z$/, "$1Z"));
  if (Number.isNaN(at)) throw new Error(`${label} ${value} is not a time`);
  return at;
}

function row(value: unknown): Record<string, unknown> {
  return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {};
}

export function c7SourceReading(
  plantsValue: unknown,
  journal: readonly unknown[],
  until: string
): C7SourceResult {
  const plants = Plants.parse(plantsValue);
  const end = instant(until, "--until");
  const reached = journal.some((value) => {
    const line = row(value);
    return (
      line.type === "window" &&
      line.phase === "end" &&
      typeof line.observed_at === "string" &&
      instant(line.observed_at, "the window end") >= end
    );
  });
  if (!reached) throw new Error(`the journal's window does not reach ${until}`);
  const events = journal
    .filter((value) => row(value).type === "event")
    .map((value) => Event.parse(value));
  const unread: string[] = [];
  const items = plants.items.flatMap((plant) => {
    const seen = events.filter((event) => event.item === plant.sourceItem);
    if (seen.length === 0) {
      unread.push(plant.id);
      return [];
    }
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
