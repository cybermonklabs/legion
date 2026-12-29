import { stringField, stringsField } from "../../lib/json.ts";
import type { GraphAct, GraphEntry } from "./entry.ts";
import type { GraphWorkItem } from "./listing.ts";

export type GraphCommand = (
  argv: string[]
) => Promise<{ code: number; json: Record<string, unknown> }>;

// The rows an act records as it goes; performAct makes them.
export interface ActRows {
  record: (over: Partial<GraphEntry>) => Promise<GraphEntry>;
  unfinished: (reason: string) => Promise<GraphEntry>;
  parked: (reason: string) => Promise<GraphEntry>;
  // Gate, the intent row, gate again; when the second gate holds, a true row replaces it.
  ready: (intent: Partial<GraphEntry>) => Promise<void>;
}

function trackedBy(act: GraphAct): string[] {
  switch (act.type) {
    case "close":
      return [];
    case "link":
      return act.urls;
    case "hand_on":
      return [act.url];
    case "ask":
      return act.tracked_by === null ? [] : [act.tracked_by];
  }
}

function changeOf(act: GraphAct, answer: GraphEntry, front: unknown): string[] {
  const evidence = answer.evidence.length === 0 ? "" : ` Evidence: ${answer.evidence.join(", ")}`;
  const text = `Owner proxy entry ${answer.id}: ${answer.reason}${evidence}`;
  const note = ["--note", text.replace(/\s+/g, " ").trim()];
  if (act.type === "close") {
    const { quote, source, tier } = act.evidence;
    const claim = ["--quote", quote, "--source", source, "--tier", String(tier)];
    return ["--status", act.status, ...claim, ...note];
  }
  const urls = trackedBy(act);
  const linked = stringsField(front, "tracked_by");
  const links = urls.flatMap((url) => ["--tracked-by", url]);
  return urls.every((url) => linked.includes(url)) ? links : [...links, ...note];
}

function failed(code: number, json: Record<string, unknown>, rows: ActRows): Promise<GraphEntry> {
  switch (code) {
    case 3:
      return rows.unfinished("the record changed before the write");
    case 4:
      return rows.parked(
        `the graph refused the write: ${stringsField(json, "findings").join("; ")}`
      );
    case 5:
      return rows.unfinished("the write did not land");
    default:
      return rows.parked(`graph.ts write exited ${code}`);
  }
}

// The act's graph write. A dry run gives the hash the write makes and the command that
// reverses it; an in_progress row records both before the write, so when the final row
// is lost, the resume finds that hash in the record and writes nothing again.
export async function writeAct(
  act: GraphAct,
  answer: GraphEntry,
  item: GraphWorkItem,
  front: unknown,
  graph: GraphCommand,
  rows: ActRows
): Promise<GraphEntry> {
  const change = changeOf(act, answer, front);
  if (change.length === 0) return rows.record({ state: "final", act });
  const guard = ["--path", item.item, "--expect-sha256", item.revision, "--entry", item.entry_id];
  const argv = ["write", ...guard, ...change];
  const plan = await graph([...argv, "--dry-run"]);
  if (plan.code !== 0) return failed(plan.code, plan.json, rows);
  if (stringField(plan.json, "result") === "unchanged") return rows.record({ state: "final", act });
  const planned = {
    sha_expected: stringField(plan.json, "sha_expected"),
    reverse: stringField(plan.json, "reverse") || null,
  };
  await rows.ready({ state: "in_progress", act, ...planned });
  const { code, json } = await graph(argv);
  const reverse = stringField(json, "reverse") || null;
  if (code === 0) {
    return rows.record({ state: "final", act, sha_after: stringField(json, "sha_after"), reverse });
  }
  if (code === 3 || code === 4 || code === 5) return failed(code, json, rows);
  // Any other exit may come after the put: keep the plan, so settle-unknown can read it.
  return rows.record({
    state: "unknown",
    act,
    sha_expected: stringField(json, "sha_expected") || planned.sha_expected,
    reverse: reverse ?? planned.reverse,
    cause: `graph.ts write exited ${code}, so the write may have landed`,
  });
}
